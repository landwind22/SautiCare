package emslink

import (
	"context"
	"slices"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
)

// The console shows the request that 912 has, and not one that Sauti works out
// by itself: 912's answers name that request.
func TestAThreadHasTheRequestThatStandsAndTheAnswersOf912(t *testing.T) {
	flag := func(events []incident.Event, f string) []incident.Event {
		return add(t, events, incident.EvFlagged, incident.ActorSystem, map[string]any{"flag": f})
	}
	asked := flag(upTo(sampleOf(t, incident.SevRed), incident.EvArrived), incident.FlagAmbulanceNeeded)
	back := flag(asked, incident.FlagAmbulanceNotNeeded)
	again := flag(back, incident.FlagAmbulanceNeeded)
	j := &Journal{Now: func() time.Time { return begin.Add(time.Hour) }}
	if got := j.Threads(); got == nil || len(got) != 0 {
		t.Errorf("an empty journal has %v, want an empty list", got)
	}
	thread := func(events []incident.Event) Thread {
		t.Helper()
		if err := j.Publish(build(t, redOnly(t), events)...); err != nil {
			t.Fatal(err)
		}
		got := j.Threads()
		if len(got) != 1 {
			t.Fatalf("%d threads for one incident", len(got))
		}
		return got[0]
	}
	first := thread(asked)
	if first.RequestID == nil || first.RequestedAt == nil || first.Answers == nil || len(first.Answers) != 0 {
		t.Fatalf("after the request: %+v", first)
	}
	if x := thread(back); x.RequestID != nil || x.RequestedAt != nil {
		t.Errorf("after it was taken back: %+v", x)
	}
	second := thread(again)
	if second.RequestID == nil || *second.RequestID == *first.RequestID {
		t.Errorf("a new request has the ID of the old one: %+v", second)
	}

	say := func(m Message) {
		t.Helper()
		m.ID, m.SchemaVersion, m.Reference, m.OccurredAt = uuid.NewV7(), SchemaVersion, first.Reference, begin.Add(30*time.Minute)
		if _, err := j.Record(context.Background(), "912", EMS912().Reads, m); err != nil {
			t.Fatal(err)
		}
	}
	say(Message{Type: IncidentAcknowledged, Acknowledgement: &Acknowledgement{PartnerIncidentID: "TEST-7"}})
	say(Message{Type: AmbulanceReported, Ambulance: &Ambulance{RequestID: second.RequestID, Status: "accepted"}})
	got := j.Threads()[0].Answers
	if kinds := []Type{got[0].Type, got[1].Type}; len(got) != 2 || !slices.Equal(kinds, []Type{IncidentAcknowledged, AmbulanceReported}) {
		t.Errorf("answers %v", kinds)
	}

	erase := Message{ID: uuid.NewV7(), SchemaVersion: SchemaVersion, Type: ErasureRequested, Reference: first.Reference, OccurredAt: begin.Add(time.Hour), Erasure: &Erasure{Reason: ErasureReasons[0]}}
	if err := j.Publish(erase); err != nil {
		t.Fatal(err)
	}
	if got := j.Threads(); len(got) != 0 {
		t.Errorf("an erased incident still shows: %+v", got)
	}
}
