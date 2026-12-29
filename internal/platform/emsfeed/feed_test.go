package emsfeed

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// memory is a store in memory that can break.
type memory struct {
	order   []uuid.UUID
	events  map[uuid.UUID][]incident.Event
	places  location.File
	broken  error // every read
	noPlace error // reads of the gazetteer
	reads   int
	version int64 // added to every version
}

func (m *memory) EMSChanges(context.Context, []incident.Severity, time.Time) ([]opstore.EMSChange, error) {
	var out []opstore.EMSChange
	for _, id := range m.order {
		out = append(out, opstore.EMSChange{ID: id, Version: int64(len(m.events[id])) + m.version})
	}
	return out, m.broken
}

func (m *memory) Events(_ context.Context, id uuid.UUID) ([]incident.Event, error) {
	m.reads++
	return m.events[id], m.broken
}

func (m *memory) Projection(context.Context, uuid.UUID) (incident.Projection, error) {
	return incident.Projection{}, incident.ErrNotFound
}

func (m *memory) GazetteerVersion(context.Context, string) (location.File, error) {
	return m.places, m.noPlace
}

func (m *memory) add(t *testing.T, start time.Time) []incident.Event {
	t.Helper()
	events, err := emslink.Sample{Places: m.places, Severity: incident.SevRed, Start: start}.Events()
	if err != nil {
		t.Fatal(err)
	}
	id := events[0].IncidentID
	m.order, m.events[id] = append(m.order, id), events
	return events
}

func rig(t *testing.T) (*Publisher, *memory, *emslink.Journal) {
	t.Helper()
	raw, err := os.ReadFile("../../../config/gated/gazetteer.yaml")
	if err != nil {
		t.Fatal(err)
	}
	places, err := location.ParseFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	m, j := &memory{events: map[uuid.UUID][]incident.Event{}, places: places}, &emslink.Journal{}
	p := &Publisher{Store: m, Journal: j, Share: []incident.Severity{incident.SevRed}, Log: slog.New(slog.DiscardHandler)}
	j.ReadAt, j.Withheld = p.ReadAt, p.Withheld
	return p, m, j
}

func read(t *testing.T, j *emslink.Journal) emslink.Page {
	t.Helper()
	page, err := j.After(t.Context(), emslink.EMS912().Reads, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// 912 must see from as_of that the feed has stopped, whatever has failed, and
// miss nothing when it goes on.
func TestAStoreThatFailsLeavesTheTimeOfTheLastRead(t *testing.T) {
	p, m, j := rig(t)
	if err := p.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := p.ReadAt()
	m.add(t, time.Now().Add(-time.Hour))
	for _, breakIt := range []func(error){func(e error) { m.broken = e }, func(e error) { m.noPlace = e }} {
		breakIt(errors.New("connection refused"))
		if err := p.Sync(t.Context()); err == nil || !p.ReadAt().Equal(before) || len(read(t, j).Messages) != 0 {
			t.Errorf("err = %v, read at %v, %d messages", err, p.ReadAt(), len(read(t, j).Messages))
		}
		breakIt(nil)
	}
	if err := p.Sync(t.Context()); err != nil || !p.ReadAt().After(before) || len(read(t, j).Messages) == 0 {
		t.Errorf("after the store is back: err = %v, %d messages", err, len(read(t, j).Messages))
	}
	n := m.reads
	if err := p.Sync(t.Context()); err != nil || m.reads != n {
		t.Errorf("an unchanged incident was read again (%v)", err)
	}
}

func TestOneIncidentThatCannotBeReadDoesNotStopTheOthers(t *testing.T) {
	p, m, j := rig(t)
	bad := m.add(t, time.Now().Add(-2*time.Hour))
	k := len(bad) - 3
	right := bad[k].Seq
	bad[k].Seq = 99
	m.add(t, time.Now().Add(-time.Hour))
	if err := p.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	refs := map[incident.Reference]int{}
	for _, x := range read(t, j).Messages {
		refs[x.Reference]++
	}
	if len(refs) != 2 {
		t.Errorf("912 hears of %d incidents, want both: the good one, and what can be read of the other", len(refs))
	}
	// 912 must be able to tell this from a quiet feed. A facility is not concerned.
	if n := read(t, j).Withheld; n != 1 {
		t.Errorf("withheld = %d, want 1", n)
	}
	if page, err := j.After(t.Context(), emslink.Facility("f", "hc_test_1").Reads, "", 10); err != nil || page.Withheld != 0 {
		t.Errorf("a facility hears of %d withheld incidents (%v)", page.Withheld, err)
	}
	bad[k].Seq = right
	id := bad[0].IncidentID
	m.events[id] = bad
	m.version = 1
	if err := p.Sync(t.Context()); err != nil || read(t, j).Withheld != 0 {
		t.Errorf("after it can be read: withheld = %d (%v)", read(t, j).Withheld, err)
	}
}

// An incident that has not changed for 48 hours is over. It must not count as
// withheld for as long as the process runs, or 912 telephones about nothing and
// no longer notices a new one. If it changes after all, it is shared again.
func TestAnIncidentOutsideTheWindowIsNotWithheld(t *testing.T) {
	p, m, j := rig(t)
	bad := m.add(t, time.Now().Add(-2*time.Hour))
	k := len(bad) - 3
	right := bad[k].Seq
	bad[k].Seq = 99
	withheld := func(when string, want int) {
		t.Helper()
		if err := p.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := read(t, j).Withheld; n != want {
			t.Errorf("%s: withheld = %d, want %d", when, n, want)
		}
	}
	withheld("it cannot be sent in full", 1)
	withheld("nothing has changed", 1)
	listed := m.order
	m.order = nil // as EMSChanges after 48 hours
	withheld("48 hours later", 0)
	m.order, m.version = listed, 1
	withheld("it changed and still cannot be sent", 1)
	m.order = nil
	withheld("another 48 hours later", 0)
	bad[k].Seq = right
	m.order = listed // the same version again
	withheld("it can be sent", 0)
	// 912 has now what it would have had if nothing had been wrong.
	q, whole, unbroken := rig(t)
	whole.order, whole.events = m.order, m.events
	if err := q.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	sent := func(j *emslink.Journal) (ids []string) {
		for _, x := range read(t, j).Messages {
			ids = append(ids, x.ID.String())
		}
		slices.Sort(ids)
		return ids
	}
	if got, want := sent(j), sent(unbroken); len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("912 has the messages %v, want %v", got, want)
	}
}

func TestARequestIsNotTakenBackOnceTheUnitHasBroughtThePatient(t *testing.T) {
	for name, served := range map[string]bool{"served": true, "not served": false} {
		p, m, j := rig(t)
		all := m.add(t, time.Now().Add(-time.Hour))
		id := all[0].IncidentID
		m.events[id] = all[:len(all)-3] // up to the request
		if err := p.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
		ms := read(t, j).Messages
		last := ms[len(ms)-1]
		if last.AmbulanceRequest == nil {
			t.Fatalf("the last message is %s", last.Type)
		}
		if served {
			at := emslink.Message{ID: uuid.NewV7(), SchemaVersion: emslink.SchemaVersion, Type: emslink.AmbulanceReported, Reference: last.Reference, OccurredAt: time.Now(),
				Ambulance: &emslink.Ambulance{Status: "at_facility", Unit: "A-1", RequestID: &last.AmbulanceRequest.RequestID}}
			if _, err := j.Record(t.Context(), "ems-912", emslink.EMS912().Reads, at); err != nil {
				t.Fatal(err)
			}
		}
		m.events[id] = all
		if err := p.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
		back := false
		for _, x := range read(t, j).Messages {
			back = back || x.Withdrawal != nil
		}
		if back == served {
			t.Errorf("%s: taken back %v", name, back)
		}
	}
}
