package emslink

import (
	"encoding/json/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
)

var begin = time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)

func testPlaces(t *testing.T) location.File {
	t.Helper()
	raw, err := os.ReadFile("../../config/gated/gazetteer.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f, err := location.ParseFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func sampleOf(t *testing.T, sev incident.Severity) []incident.Event {
	t.Helper()
	events, err := SampleEvents(testPlaces(t), sev, begin)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func redOnly(t *testing.T) Builder {
	t.Helper()
	return Builder{Share: []incident.Severity{incident.SevRed}, Places: testPlaces(t)}
}

func build(t *testing.T, b Builder, events []incident.Event) []Message {
	t.Helper()
	ms, err := b.Messages(events)
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// add appends an event to a history.
func add(t *testing.T, events []incident.Event, typ incident.EventType, actor string, body map[string]any) []incident.Event {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	return append(slices.Clone(events), incident.Event{ID: uuid.NewV7(), IncidentID: last.IncidentID, Seq: last.Seq + 1, Type: typ,
		RecordedAt: last.RecordedAt.Add(time.Second), ActorKind: actor, Payload: payload})
}

func upTo(events []incident.Event, typ incident.EventType) []incident.Event {
	i := slices.IndexFunc(events, func(e incident.Event) bool { return e.Type == typ })
	return events[:i+1]
}

func TestAnIncidentIsSharedFromT2(t *testing.T) {
	events := sampleOf(t, incident.SevRed)
	if ms := build(t, redOnly(t), upTo(events, incident.EvClassified)); len(ms) != 0 {
		t.Fatalf("shared before T2: %v", ms)
	}
	ms := build(t, redOnly(t), events)
	var status []string
	for i, m := range ms {
		if want := map[bool]Type{true: IncidentCreated, false: IncidentUpdated}[i == 0]; m.Type != want {
			t.Errorf("message %d is %s, want %s", i, m.Type, want)
		}
		status = append(status, string(m.Incident.Status))
	}
	if got, want := strings.Join(status, " "), "dispatching dispatching assigned on_scene transporting at_facility closed"; got != want {
		t.Errorf("statuses %q, want %q", got, want)
	}
	last := ms[len(ms)-1].Incident
	if last.Times.T7 == nil || !last.Times.T7.Equal(begin.Add(27*time.Minute)) || !slices.Equal(last.RespondersArrived, []string{"transporter"}) {
		t.Errorf("last record = %+v", last)
	}
	if first := ms[0].Incident; first.Times.T3 != nil || len(first.RespondersArrived) != 0 {
		t.Errorf("a later fact changed the first record: %+v", first)
	}
}

// Sending again after an outage must repeat the same messages, not make new ones.
func TestTheSameEventsGiveTheSameMessages(t *testing.T) {
	events, b := sampleOf(t, incident.SevRed), redOnly(t)
	all := build(t, b, events)
	part := build(t, b, upTo(events, incident.EvArrived))
	for i, m := range part {
		a, errA := Encode(m)
		z, errZ := Encode(all[i])
		if errA != nil || errZ != nil || string(a) != string(z) {
			t.Errorf("message %d differs:\n%s\n%s", i, a, z)
		}
	}
}

func TestAnEventThatChangesNothingFor912SendsNothing(t *testing.T) {
	events := upTo(sampleOf(t, incident.SevRed), incident.EvDispatchReady)
	before := len(build(t, redOnly(t), events))
	events = add(t, events, incident.EvFlagged, incident.ActorSystem, map[string]any{"flag": "location_callback"})
	if after := len(build(t, redOnly(t), events)); after != before {
		t.Fatalf("%d messages after a flag, want %d", after, before)
	}
}

func TestAYellowIncidentIsSharedOnlyOnceItTurnsRed(t *testing.T) {
	b := redOnly(t)
	events := upTo(sampleOf(t, incident.SevYellow), incident.EvAlertIssued)
	if ms := build(t, b, events); len(ms) != 0 {
		t.Fatalf("a yellow incident was shared: %v", ms)
	}
	from := uuid.NewV7().String()
	events = add(t, events, incident.EvMergeAbsorbed, incident.ActorSystem, map[string]any{"from": from, "t1": begin.Add(-time.Minute).Format(time.RFC3339Nano)})
	events = add(t, events, incident.EvSeverityRaised, incident.ActorSystem, map[string]any{"severity": "red", "from": from})
	ms := build(t, b, events)
	if len(ms) != 1 || ms[0].Type != IncidentCreated || ms[0].Incident.Severity != incident.SevRed {
		t.Fatalf("messages = %+v, want one incident.created in red", ms)
	}
}

func TestAMergedCallPointsToTheIncidentThatContinues(t *testing.T) {
	survivor := uuid.NewV7()
	events := add(t, upTo(sampleOf(t, incident.SevRed), incident.EvDispatchReady), incident.EvMerged, incident.ActorSystem, map[string]any{"into": survivor.String()})
	b := redOnly(t)
	b.Reference = func(id uuid.UUID) (incident.Reference, bool) { return exampleRef, id == survivor }
	ms := build(t, b, events)
	last := ms[len(ms)-1].Incident
	if last.Status != incident.StateMerged || last.MergedInto == nil || *last.MergedInto != exampleRef {
		t.Fatalf("last record = %+v", last)
	}
	b.Reference = func(uuid.UUID) (incident.Reference, bool) { return "", false }
	if _, err := b.Messages(events); err == nil {
		t.Fatal("a merge into an unknown incident must fail, not send half a record")
	}
	b.Reference = nil
	if _, err := b.Messages(events); err == nil {
		t.Fatal("a builder that cannot look up a merge must fail")
	}
}

// Every identifier that Sauti keeps to itself is put into the history, and none may come out.
func TestNoInternalIdentifierLeavesInAMessage(t *testing.T) {
	events := sampleOf(t, incident.SevRed)
	secrets := []string{events[0].IncidentID.String()}
	for _, e := range events {
		var body map[string]any
		if err := json.Unmarshal(e.Payload, &body); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"alert", "responder"} {
			if v, ok := body[k].(string); ok {
				secrets = append(secrets, v)
			}
		}
	}
	places := testPlaces(t)
	for _, f := range places.Facilities {
		secrets = append(secrets, f.Phone)
	}
	secrets = append(secrets, places.DispatchHubs[0].Phone, string(incident.ChannelIVR), "synthetic")
	for _, m := range build(t, redOnly(t), events) {
		data, err := Encode(m)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secrets {
			if s != "" && strings.Contains(string(data), `"`+s) {
				t.Errorf("%s carries %q: %s", m.Type, s, data)
			}
		}
	}
}

func TestATypedLandmarkIsLeftOut(t *testing.T) {
	events := upTo(sampleOf(t, incident.SevRed), incident.EvDispatchReady)
	i := slices.IndexFunc(events, func(e incident.Event) bool {
		return strings.Contains(string(e.Payload), `"landmark"`) && e.Type == incident.EvScreenAnswered
	})
	events[i].Payload = []byte(`{"screen":7,"field":"landmark","value":"other"}`)
	loc := build(t, redOnly(t), events)[0].Incident.Location
	if loc.Landmark != nil || loc.Zone == nil || loc.Ward.Name == "" {
		t.Fatalf("location = %+v, want the ward and zone and no landmark", loc)
	}
}
