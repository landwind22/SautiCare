package emsfeed

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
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
}

func (m *memory) EMSChanges(context.Context, []incident.Severity, time.Time) ([]opstore.EMSChange, error) {
	var out []opstore.EMSChange
	for _, id := range m.order {
		out = append(out, opstore.EMSChange{ID: id, Version: int64(len(m.events[id]))})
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
	j.ReadAt = p.ReadAt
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
	bad[len(bad)-3].Seq = 99
	good := m.add(t, time.Now().Add(-time.Hour))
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
	if !strings.Contains(string(good[0].Payload), "reference") {
		t.Fatal("no reference")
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
