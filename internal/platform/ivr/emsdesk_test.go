package ivr

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// deskStore keeps one incident's flags as the database does.
type deskStore struct {
	id    uuid.UUID
	ward  string
	keys  map[string]string // idempotency key to flag
	over  bool
	broke error
}

func (s *deskStore) count(flag string) (n int) {
	for _, f := range s.keys {
		if f == flag {
			n++
		}
	}
	return n
}

func (s *deskStore) DueDeskCalls(context.Context, time.Duration, time.Duration, int) ([]opstore.DeskCall, error) {
	if s.over || s.count(incident.FlagDeskSeen)+s.count(incident.FlagDeskUnanswered) > 0 {
		return nil, nil
	}
	return []opstore.DeskCall{{IncidentID: s.id, Calls: s.count(incident.FlagDeskCalled)}}, nil
}

func (s *deskStore) FlagIncident(_ context.Context, _ uuid.UUID, flag, idem string) (bool, error) {
	if s.broke != nil {
		return false, s.broke
	}
	if s.over {
		return false, incident.ErrIllegalTransition
	}
	if _, dup := s.keys[idem]; dup {
		return false, nil
	}
	s.keys[idem] = flag
	return true, nil
}

func (s *deskStore) MessageFacts(context.Context, uuid.UUID) (dispatch.MessageFacts, error) {
	return dispatch.MessageFacts{Reference: "1234567894", Severity: incident.SevRed, Category: "trauma", Ward: s.ward, Landmark: "w01_market"}, nil
}

func desk(t *testing.T, g location.File) (*DeskCalls, *alertARI, *deskStore) {
	t.Helper()
	a, st := &alertARI{}, &deskStore{id: uuid.NewV7(), ward: "w01", keys: map[string]string{}}
	d, err := NewDeskCalls(DeskCallsConfig{ARI: a, Store: st, Dial: "PJSIP/{number}@sauti-trunk", Gazetteer: g})
	if err != nil {
		t.Fatal(err)
	}
	return d, a, st
}

// TP1 and TP2: the ward's own centre is rung, hears what it needs to find the
// place, and a person presses 1. Then it is not rung again.
func TestTheWardsCentreIsRungAndConfirms(t *testing.T) {
	g := gazetteer(t)
	d, a, st := desk(t, g)
	if n, err := d.RunOnce(t.Context()); err != nil || n != 1 {
		t.Fatalf("%d calls, %v", n, err)
	}
	if a.originated[0] != "PJSIP/"+g.DispatchHubs[0].Phone+"@sauti-trunk" || !slices.Equal(a.args[0], []string{"ems-desk", st.id.String()}) {
		t.Fatalf("rang %v with %v", a.originated, a.args)
	}
	out := Outbound{ARI: a, Desk: d}
	out.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "c", Args: a.args[0]})
	want := []string{"sauti/en/ems-desk-intro", "sauti/digits/1", "sauti/digits/4", "sauti/en/alert-colour-red", "sauti/en/alert-category-trauma",
		"sauti/en/ward-w01", "sauti/en/landmark-w01_market", "sauti/en/ems-desk-options"}
	for _, s := range want {
		if !slices.Contains(a.plays[0], s) {
			t.Errorf("the desk does not hear %s: %v", s, a.plays[0])
		}
	}
	out.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "c", Digit: "7"})
	out.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "c", Digit: "3"})
	if len(a.plays) != 2 || st.count(incident.FlagDeskSeen) != 0 {
		t.Fatalf("after 7 and 3: %d plays, flags %v", len(a.plays), st.keys)
	}
	out.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "c", Digit: "1"})
	a.finish(t, d, "c")
	if st.count(incident.FlagDeskSeen) != 1 || a.hangups("c") != 1 {
		t.Errorf("flags %v, %d hang-ups", st.keys, a.hangups("c"))
	}
	if n, err := d.RunOnce(t.Context()); err != nil || n != 0 {
		t.Errorf("rung again after the confirmation: %d, %v", n, err)
	}
}

func TestADeskThatDoesNotConfirmIsRecordedAfterThreeCalls(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	for range 6 {
		if _, err := d.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.originated) != DefaultDeskCalls || st.count(incident.FlagDeskUnanswered) != 1 {
		t.Errorf("%d calls, flags %v", len(a.originated), st.keys)
	}
}

func TestAWardWithoutACentreIsRecordedAndNobodyIsRung(t *testing.T) {
	for name, change := range map[string]func(*location.File){
		"no centre":       func(g *location.File) { g.Wards[0].DispatchHubID = "" },
		"not active":      func(g *location.File) { g.DispatchHubs[0].Active = false },
		"no usable phone": func(g *location.File) { g.DispatchHubs[0].Phone = "912" },
	} {
		g := gazetteer(t)
		change(&g)
		d, a, st := desk(t, g)
		if _, err := d.RunOnce(t.Context()); err != nil || len(a.originated) != 0 || st.count(incident.FlagDeskUnanswered) != 1 {
			t.Errorf("%s: rang %v, flags %v, err %v", name, a.originated, st.keys, err)
		}
	}
}

// The desk must not hear "confirmed" when nothing was recorded.
func TestAConfirmationThatIsNotRecordedIsNotAcknowledged(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	d.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "c", Args: []string{"ems-desk", st.id.String()}})
	st.broke = errors.New("database down")
	d.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "c", Digit: "1"})
	for _, p := range a.plays {
		if slices.ContainsFunc(p, func(s string) bool { return strings.HasSuffix(s, "ems-desk-confirmed") }) {
			t.Fatal("the desk heard a confirmation that was not recorded")
		}
	}
	st.broke = nil
	d.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "c", Digit: "1"})
	if st.count(incident.FlagDeskSeen) != 1 {
		t.Error("pressing again did not record it")
	}
	st.over = true // an incident that has ended meanwhile is not an error
	if _, err := d.flag(t.Context(), st.id, incident.FlagDeskSeen, "x"); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestADeskCallWithoutAKeyIsHungUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, a, st := desk(t, gazetteer(t))
		d.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "c", Args: []string{"ems-desk", st.id.String()}})
		time.Sleep(DefaultNoInput + time.Second)
		synctest.Wait()
		if a.hangups("c") != 1 {
			t.Errorf("%d hang-ups", a.hangups("c"))
		}
	})
}
