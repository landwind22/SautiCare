package ivr

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// deskARI is an exchange that also knows calls by the IDs that Sauti gave them.
type deskARI struct {
	alertARI
	named     []string
	exists    map[string]bool
	meanwhile func() // runs while the exchange is asked
	silent    error  // the exchange does not say
}

func (a *deskARI) OriginateAs(ctx context.Context, ch, endpoint, callerID string, args []string, ring time.Duration) error {
	a.named = append(a.named, ch)
	_, err := a.Originate(ctx, endpoint, callerID, args, ring)
	return err
}

func (a *deskARI) ChannelExists(_ context.Context, ch string) (bool, error) {
	if a.meanwhile != nil {
		a.meanwhile()
	}
	return a.exists[ch], a.silent
}

// What the store says of an incident that is not its own.
var errNoFlag, errNoRing = errors.New("no flag"), errors.New("no ring")

// deskStore keeps one incident's flags as the database does.
type deskStore struct {
	id    uuid.UUID
	ward  string
	keys  map[string]string // idempotency key to flag
	over  bool
	broke error
	ver   int64
	// rung are the escalations recorded, each once, and refused fails them.
	rung    []string
	refused error
	// between runs after the due list was read, and betweenTold after the list
	// for the coordinator was, as another process would.
	between, betweenTold func()
	// earlier is how many calls had been made when the last round began: by then,
	// the time in which 912 may confirm is over. overdue says so without a call.
	earlier int
	overdue bool
	late    bool // the case is too old for a call
	// others are incidents that come before this one in both lists, and that fail.
	others []opstore.DeskCall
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
	s.earlier = s.count(incident.FlagDeskCalled)
	if s.over || s.late || s.count(incident.FlagDeskSeen)+s.count(incident.FlagDeskUnanswered) > 0 {
		return nil, nil
	}
	due := []opstore.DeskCall{{IncidentID: s.id, Version: s.ver, Calls: s.earlier}}
	if s.between != nil {
		s.between()
	}
	return append(slices.Clone(s.others), due...), nil
}

func (s *deskStore) DeskSilences(context.Context, time.Duration, int) ([]opstore.DeskSilence, error) {
	if s.over || s.count(incident.FlagDeskSeen)+len(s.rung) > 0 || s.earlier == 0 && !s.overdue && s.count(incident.FlagDeskUnanswered) == 0 {
		return nil, nil
	}
	var silent []opstore.DeskSilence
	for _, x := range s.others {
		silent = append(silent, opstore.DeskSilence{IncidentID: x.IncidentID, Version: x.Version})
	}
	silent = append(silent, opstore.DeskSilence{IncidentID: s.id, Version: s.ver})
	if s.betweenTold != nil {
		s.betweenTold()
	}
	return silent, nil
}

func (s *deskStore) FlagIncident(ctx context.Context, id uuid.UUID, version int64, flag, idem string) (bool, error) {
	if err := cmp.Or(s.broke, ctx.Err()); err != nil {
		return false, err
	}
	if id != s.id {
		return false, errNoFlag
	}
	if s.over {
		return false, incident.ErrIllegalTransition
	}
	if _, dup := s.keys[idem]; dup {
		return false, nil
	}
	if version != 0 && version != s.ver {
		return false, incident.ErrVersionConflict
	}
	s.ver++
	s.keys[idem] = flag
	return true, nil
}

func (s *deskStore) EscalateIf(_ context.Context, id uuid.UUID, version int64, reason, scope string) error {
	switch {
	case s.refused != nil, id != s.id:
		return cmp.Or(s.refused, errNoRing)
	case slices.Contains(s.rung, reason+" "+scope):
	case version != 0 && version != s.ver:
		return incident.ErrVersionConflict
	case s.over:
		return incident.ErrIllegalTransition
	default:
		s.rung = append(s.rung, reason+" "+scope)
		s.ver++
	}
	return nil
}

func (s *deskStore) IncidentFlagged(_ context.Context, _ uuid.UUID, flag string) (bool, error) {
	return s.count(flag) > 0, s.broke
}

func (s *deskStore) MessageFacts(context.Context, uuid.UUID) (dispatch.MessageFacts, error) {
	return dispatch.MessageFacts{Reference: "1234567894", Severity: incident.SevRed, Category: "trauma", Ward: s.ward, Landmark: "w01_market"}, nil
}

// told is a coordinator who has heard once that nobody at the desk confirmed.
var told = []string{"ems_desk_unconfirmed ems-desk"}

// round is what Run does at one moment: the calls, and what a coordinator hears.
func round(ctx context.Context, d *DeskCalls) (int, error) {
	n, err := d.RunOnce(ctx)
	return n, errors.Join(err, d.Tell(ctx))
}

func desk(t *testing.T, g location.File) (*DeskCalls, *deskARI, *deskStore) {
	t.Helper()
	a, st := &deskARI{}, &deskStore{id: uuid.NewV7(), ward: "w01", keys: map[string]string{}, ver: 8}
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
	if n, err := round(t.Context(), d); err != nil || n != 1 {
		t.Fatalf("%d calls, %v", n, err)
	}
	if want := "ems-desk-" + st.id.String() + "-1"; a.named[0] != want {
		t.Errorf("the call is %q, want %q", a.named[0], want)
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
	if n, err := round(t.Context(), d); err != nil || n != 0 {
		t.Errorf("rung again after the confirmation: %d, %v", n, err)
	}
}

func TestADeskThatDoesNotConfirmIsRecordedAfterThreeCalls(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	for range 7 { // one round goes to the coordinator, whose escalation makes the incident newer
		if _, err := round(t.Context(), d); err != nil {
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
		for range 2 {
			if _, err := round(t.Context(), d); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if len(a.originated) != 0 || st.count(incident.FlagDeskUnanswered) != 1 || !slices.Equal(st.rung, told) {
			t.Errorf("%s: rang %v, flags %v, coordinator %v", name, a.originated, st.keys, st.rung)
		}
	}
}

// The first call found a line late, and somebody at the desk has just answered it.
// They may confirm yet, but a coordinator hears of the case when it is time.
func TestALateDeskCallPostponesNoCoordinator(t *testing.T) {
	d, _, st := desk(t, gazetteer(t))
	st.keys["ems-desk:call:1"], st.overdue = incident.FlagDeskCalled, true
	d.looked([]ari.Channel{{ID: deskChannel(st.id, 1)}})
	if err := d.Tell(t.Context()); err != nil || !slices.Equal(st.rung, told) {
		t.Errorf("coordinator %v, %v, want %v", st.rung, err, told)
	}
}

// ADR-0073: a coordinator hears of it after the first call that nobody
// confirmed, once, and Sauti goes on calling the desk.
func TestACoordinatorIsRungAfterTheFirstUnconfirmedDeskCall(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	run := func() {
		t.Helper()
		if _, err := round(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if len(a.originated) != 1 || len(st.rung) != 0 {
		t.Fatalf("before the first call is over: %d calls, coordinator %v", len(a.originated), st.rung)
	}
	st.refused = errors.New("database down")
	if n, err := round(t.Context(), d); err == nil || n != 1 || len(a.originated) != 2 {
		t.Fatalf("the escalation is refused: %v, and the desk was called %d times, want twice", err, len(a.originated))
	}
	st.refused = nil
	for range 6 {
		run()
	}
	if !slices.Equal(st.rung, told) || len(a.originated) != DefaultDeskCalls {
		t.Errorf("coordinator %v, want %v; %d desk calls", st.rung, told, len(a.originated))
	}
}

// Every line for outgoing calls is in use, so nobody rings 912. After the time
// that the first call would have had, a coordinator hears of it all the same.
func TestACoordinatorIsRungAlsoIfNoLineWasFree(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	d.c.Lines = outgoing(t, &a.alertARI, 1)
	a.channels = []ari.Channel{{ID: OutgoingPrefix + "a"}}
	for _, overdue := range []bool{false, true, true} {
		st.overdue = overdue
		if n, err := round(t.Context(), d); n != 0 || err != nil || len(a.originated) != 0 || (len(st.rung) == 1) != overdue {
			t.Fatalf("overdue %v: %d calls, %v, coordinator %v", overdue, n, err, st.rung)
		}
	}
	a.channels = nil
	if n, err := round(t.Context(), d); n != 1 || err != nil || !slices.Equal(st.rung, told) {
		t.Errorf("once a line is free: %d calls, %v, coordinator %v", n, err, st.rung)
	}
}

// After a stop of more than an hour, 912 is not rung about an old case. That
// nobody there knows of it is told to a coordinator.
func TestACoordinatorHearsOfACaseThatIsTooOldForACall(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	st.overdue, st.late = true, true // the store no longer lists it for a call
	for range 2 {
		if n, err := round(t.Context(), d); n != 0 || err != nil || len(a.originated) != 0 || !slices.Equal(st.rung, told) || len(st.keys) != 0 {
			t.Fatalf("%d calls, %v, coordinator %v, flags %v", n, err, st.rung, st.keys)
		}
	}
}

// Asterisk does not answer the request for a call. A coordinator hears of the case
// all the same, without waiting for that call or any other.
func TestACoordinatorIsToldWhileADeskCallHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, a, st := desk(t, gazetteer(t))
		told := make(chan string, 10)
		d.c.Store = tellsWhom{deskStore: st, told: told}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		asked := make(chan struct{})
		a.onOriginate = func(string) { close(asked); <-ctx.Done() }
		go func() { _ = d.Run(ctx, time.Second, nil) }()
		<-asked
		for len(told) > 0 {
			<-told
		}
		select {
		case <-told:
		case <-time.After(2 * time.Second):
			t.Error("no coordinator is told while the call hangs")
		}
	})
}

// tellsWhom is a store with one case that is due for both lists, every time.
type tellsWhom struct {
	*deskStore
	told chan string
}

func (s tellsWhom) DueDeskCalls(context.Context, time.Duration, time.Duration, int) ([]opstore.DeskCall, error) {
	return []opstore.DeskCall{{IncidentID: s.id}}, nil
}

func (s tellsWhom) DeskSilences(context.Context, time.Duration, int) ([]opstore.DeskSilence, error) {
	return []opstore.DeskSilence{{IncidentID: s.id}}, nil
}

func (s tellsWhom) FlagIncident(context.Context, uuid.UUID, int64, string, string) (bool, error) {
	return true, nil
}

func (s tellsWhom) EscalateIf(_ context.Context, _ uuid.UUID, _ int64, reason, _ string) error {
	s.told <- reason
	return nil
}

// Somebody at 912 confirms after one of the lists was read. The coordinator does
// not hear that nobody did.
func TestNoCoordinatorIsRungWhoseIncidentIsConfirmedMeanwhile(t *testing.T) {
	for _, late := range []bool{false, true} {
		d, a, st := desk(t, gazetteer(t))
		if _, err := round(t.Context(), d); err != nil {
			t.Fatal(err)
		}
		confirm, calls := func() {
			if _, err := st.FlagIncident(t.Context(), st.id, 0, incident.FlagDeskSeen, "ems-desk:seen"); err != nil {
				t.Fatal(err)
			}
		}, 1
		if st.between = confirm; late {
			st.between, st.betweenTold, calls = nil, confirm, 2
		}
		if _, err := round(t.Context(), d); err != nil || len(st.rung) != 0 || len(a.originated) != calls {
			t.Errorf("late %v: %d calls, %v, coordinator %v", late, len(a.originated), err, st.rung)
		}
	}
}

// An incident that fails does not hold up the one after it, neither in the calls
// nor in what the coordinator hears.
func TestOneFailingIncidentDoesNotStopTheDeskCalls(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	st.others = []opstore.DeskCall{{IncidentID: uuid.NewV7(), Version: 1}}
	st.overdue = true
	if n, err := round(t.Context(), d); n != 1 || !errors.Is(err, errNoFlag) || !errors.Is(err, errNoRing) || len(a.originated) != 1 || !slices.Equal(st.rung, told) {
		t.Errorf("%d calls, %v, coordinator %v", n, err, st.rung)
	}
}

// An incident that ends after the list was read takes no escalation. That is no
// failure, so the round goes on to the incidents after it.
func TestAnIncidentThatEndsMeanwhileDoesNotStopTheRound(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	if _, err := round(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	st.betweenTold = func() { st.over = true }
	if _, err := round(t.Context(), d); err != nil || len(st.rung) != 0 {
		t.Errorf("%d calls, %v, coordinator %v", len(a.originated), err, st.rung)
	}
}

func TestAConfirmedDeskCallRingsNoCoordinator(t *testing.T) {
	d, _, st := desk(t, gazetteer(t))
	if _, err := round(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FlagIncident(t.Context(), st.id, 0, incident.FlagDeskSeen, "ems-desk:seen"); err != nil {
		t.Fatal(err)
	}
	if _, err := round(t.Context(), d); err != nil || len(st.rung) != 0 {
		t.Errorf("coordinator %v, %v", st.rung, err)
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
}

// The desk must not hear "confirmed" about an incident that Sauti has ended.
func TestAConfirmationOfAnIncidentThatIsOverEndsTheCall(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	d.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "c", Args: []string{"ems-desk", st.id.String()}})
	st.over = true
	d.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "c", Digit: "1"})
	if a.hangups("c") != 1 || slices.ContainsFunc(a.plays, func(p []string) bool { return slices.Contains(p, "sauti/en/ems-desk-confirmed") }) {
		t.Errorf("%d hang-ups, plays %v", a.hangups("c"), a.plays)
	}
}

// Somebody confirms between the reading of the list and the call.
func TestNobodyIsRungWhoHasConfirmedMeanwhile(t *testing.T) {
	for name, before := range map[string]int{"the second call": 1, "the word unanswered": DefaultDeskCalls} {
		d, a, st := desk(t, gazetteer(t))
		for range before {
			if _, err := round(t.Context(), d); err != nil {
				t.Fatal(err)
			}
		}
		st.between = func() {
			if _, err := st.FlagIncident(t.Context(), st.id, 0, incident.FlagDeskSeen, "ems-desk:seen"); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := round(t.Context(), d); err != nil || n != 0 || len(a.originated) != before || st.count(incident.FlagDeskUnanswered) != 0 {
			t.Errorf("%s: %d calls, flags %v, err %v", name, len(a.originated), st.keys, err)
		}
	}
}

// Two calls about one incident must never be open together, so a call has an end
// that no key moves, and the next one waits for it.
func TestACallEndsBeforeTheNextCanBegin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, a, st := desk(t, gazetteer(t))
		d.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "c", Args: []string{"ems-desk", st.id.String()}})
		for range 8 { // the desk hears it again and again
			time.Sleep(DefaultDeskTalk / 9)
			d.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "c", Digit: "3"})
		}
		time.Sleep(DefaultDeskTalk/9 + time.Second)
		synctest.Wait()
		if a.hangups("c") != 1 {
			t.Errorf("%d hang-ups after the time limit", a.hangups("c"))
		}
	})
	_, err := NewDeskCalls(DeskCallsConfig{ARI: &deskARI{}, Store: &deskStore{}, Dial: "{number}", Retry: 2 * time.Minute})
	if err == nil {
		t.Error("a second call was allowed while the first may still be open")
	}
}

// The next leader finds an answered call late, when the next ring is already
// due. It serves the call for its whole time, and rings again only then.
func TestAFoundDeskCallIsNotEndedByTheNextRing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, a, st := desk(t, gazetteer(t))
		st.keys["ems-desk:call:1"] = incident.FlagDeskCalled // by the last leader
		ch := deskChannel(st.id, 1)
		a.exists = map[string]bool{ch: true}
		a.channels = []ari.Channel{{ID: ch, App: "sauti-alerts", Args: []string{"ems-desk", st.id.String()}, Up: true}}
		round := func(when string, hangups, calls int) {
			t.Helper()
			if _, err := round(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			if a.hangups(ch) != hangups || len(a.originated) != calls {
				t.Fatalf("%s: %d hang-ups and %d calls, want %d and %d", when, a.hangups(ch), len(a.originated), hangups, calls)
			}
		}
		out := Outbound{ARI: a, App: "sauti-alerts", Desk: d, Log: slog.New(slog.DiscardHandler)}
		serve, err := out.Adopt(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		after(2 * DefaultDeskTalk) // others are served first, and the database is slow
		round("before it is served", 0, 0)
		a.failList = 1
		if _, err := out.Adopt(t.Context()); err == nil {
			t.Fatal("a look that failed is no error")
		}
		round("after a look that failed", 0, 0)
		serve(t.Context())
		for range 8 {
			after(DefaultDeskTalk / 9)
			d.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "3"})
			round("while it is served", 0, 0)
		}
		a.refuseHangup(ch, true) // and its end is never reported
		after(DefaultDeskTalk)
		a.refuseHangup(ch, false)
		round("past its time", 1, 0)
		a.exists[ch] = false
		round("after it", 1, 1)
	})
}

// While the ring asks the exchange about the earlier call, a look for calls finds
// that call and records it.
func TestADeskCallFoundWhileTheRingLooksIsNotEnded(t *testing.T) {
	d, a, st := desk(t, gazetteer(t))
	st.keys["ems-desk:call:1"] = incident.FlagDeskCalled
	ch := deskChannel(st.id, 1)
	a.exists = map[string]bool{ch: true}
	a.meanwhile = func() { d.looked([]ari.Channel{{ID: ch}}) }
	if n, err := round(t.Context(), d); n != 0 || err != nil || a.hangups(ch) != 0 {
		t.Fatalf("rang %d, %v, hung up %d times", n, err, a.hangups(ch))
	}
}

// A found call that is over at once, or before it is served, does not hold up
// the next ring.
func TestAFoundDeskCallThatEndsAtOnceHoldsUpNothing(t *testing.T) {
	for _, served := range []bool{true, false} {
		d, a, st := desk(t, gazetteer(t))
		st.keys["ems-desk:call:1"] = incident.FlagDeskCalled
		ch := deskChannel(st.id, 1)
		d.looked([]ari.Channel{{ID: ch}})
		if served {
			d.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: ch, Args: []string{"ems-desk", st.id.String()}, Found: true})
		}
		d.Handle(t.Context(), Event{Type: EventStasisEnd, ChannelID: ch})
		if n, err := round(t.Context(), d); n != 1 || err != nil || len(a.originated) != 1 {
			t.Fatalf("served %v: rang %d %v", served, n, err)
		}
	}
}

// A crash loses the timer, and a hang-up can fail. The next process finds the
// earlier call at the exchange and ends it before it rings again or says that
// nobody answered.
func TestACallThatIsStillOpenIsEndedBeforeAnything(t *testing.T) {
	for name, before := range map[string]int{"the second call": 1, "the word unanswered": DefaultDeskCalls} {
		_, a, st := desk(t, gazetteer(t))
		for n := range before {
			st.keys[fmt.Sprintf("ems-desk:call:%d", n+1)] = incident.FlagDeskCalled // by a process that is gone
		}
		ch := fmt.Sprintf("ems-desk-%s-%d", st.id, before)
		a.exists = map[string]bool{ch: true}
		again, err := NewDeskCalls(DeskCallsConfig{ARI: a, Store: st, Dial: "{number}", Gazetteer: gazetteer(t)})
		if err != nil {
			t.Fatal(err)
		}
		round := func() {
			t.Helper()
			if _, err := round(t.Context(), again); err != nil {
				t.Fatal(err)
			}
		}
		a.refuseHangup(ch, true)
		round()
		a.refuseHangup(ch, false)
		round()
		if len(a.originated) != 0 || st.count(incident.FlagDeskUnanswered) != 0 || a.hangups(ch) == 0 {
			t.Errorf("%s: %d calls and flags %v while the earlier call is open", name, len(a.originated), st.keys)
		}
		a.exists[ch], a.silent = false, errors.New("503")
		round()
		if len(a.originated) != 0 || st.count(incident.FlagDeskUnanswered) != 0 {
			t.Errorf("%s: %d calls and flags %v although the exchange did not say", name, len(a.originated), st.keys)
		}
		a.silent = nil
		round()
		if len(a.originated)+st.count(incident.FlagDeskUnanswered) != 1 {
			t.Errorf("%s: %d calls, flags %v after it ended", name, len(a.originated), st.keys)
		}
	}
}
