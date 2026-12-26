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
	events, err := Sample{Places: testPlaces(t), Severity: sev, Start: begin}.Events()
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func redOnly(t *testing.T) Builder {
	t.Helper()
	places := testPlaces(t)
	return Builder{Share: []incident.Severity{incident.SevRed}, Places: func(string) (location.File, bool) { return places, true }}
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

// incidents are the messages that carry the incident record.
func incidents(ms []Message) []Message {
	return slices.DeleteFunc(slices.Clone(ms), func(m Message) bool { return m.Incident == nil })
}

func kinds(ms []Message) string {
	var out []string
	for _, m := range ms {
		if m.Incident == nil {
			out = append(out, string(m.Type))
		}
	}
	return strings.Join(out, " ")
}

// The responder asks and may take it back. Sauti takes it back when the patient
// has arrived or the incident ends. Asking twice is one request.
func TestTheRespondersWordBecomesARequest(t *testing.T) {
	flag := func(events []incident.Event, f string) []incident.Event {
		return add(t, events, incident.EvFlagged, incident.ActorSystem, map[string]any{"flag": f})
	}
	const asked, back, handover = "ambulance.requested", "ambulance.request_withdrawn", "handover.record"
	scene := upTo(sampleOf(t, incident.SevRed), incident.EvArrived)
	need, no := incident.FlagAmbulanceNeeded, incident.FlagAmbulanceNotNeeded
	closed := func(events []incident.Event) []incident.Event {
		return add(t, events, incident.EvClosed, incident.ActorSystem, map[string]any{})
	}
	for name, c := range map[string]struct {
		events []incident.Event
		want   string
	}{
		"nobody asks":             {closed(scene), ""},
		"asked":                   {flag(scene, need), asked},
		"asked twice":             {flag(flag(scene, need), need), asked},
		"taken back":              {flag(flag(scene, need), no), asked + " " + back},
		"taken back, never asked": {flag(scene, no), ""},
		"asked again":             {flag(flag(flag(scene, need), no), need), asked + " " + back + " " + asked},
		"the incident ends":       {closed(flag(scene, need)), asked + " " + back},
		"the patient arrives":     {sampleOf(t, incident.SevRed), asked + " " + back + " " + handover},
	} {
		ms := build(t, redOnly(t), c.events)
		if got := kinds(ms); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		seen := map[uuid.UUID]bool{}
		for _, m := range ms {
			if seen[m.ID] {
				t.Errorf("%s: two messages have the ID %s", name, m.ID)
			}
			seen[m.ID] = true
		}
	}
	ms := build(t, redOnly(t), flag(flag(scene, need), no))
	if q, w := ms[len(ms)-2].AmbulanceRequest, ms[len(ms)-1].Withdrawal; q.RequestID != w.RequestID {
		t.Errorf("the withdrawal names %s, the request is %s", w.RequestID, q.RequestID)
	}
}

// One state that cannot be sent must not hide the emergency for good.
func TestAStateThatCannotBeSentIsPassedOver(t *testing.T) {
	events := upTo(sampleOf(t, incident.SevRed), incident.EvAlertIssued)
	i := slices.IndexFunc(events, func(e incident.Event) bool { return strings.Contains(string(e.Payload), `"category"`) })
	events = slices.Delete(events, i, i+1)
	for k := range events {
		events[k].Seq = int64(k + 1)
	}
	ms, err := redOnly(t).Messages(events)
	if err == nil || len(ms) != 0 {
		t.Fatalf("%d messages, err = %v", len(ms), err)
	}
	later := add(t, events, incident.EvScreenAnswered, incident.ActorCaller, map[string]any{"screen": 3, "field": "category", "value": "obstetric"})
	ms, err = redOnly(t).Messages(later)
	if err != nil || len(ms) != 1 || ms[0].Type != IncidentCreated || ms[0].Incident.Category != "obstetric" {
		t.Errorf("after a good answer: %+v, err = %v", ms, err)
	}
}

func TestAFacilityThatNobodyKnowsGetsNoRecord(t *testing.T) {
	b := redOnly(t)
	b.Places = func(string) (location.File, bool) { p := testPlaces(t); p.Facilities = nil; return p, true }
	if got := kinds(build(t, b, sampleOf(t, incident.SevRed))); strings.Contains(got, "handover") {
		t.Errorf("messages: %s", got)
	}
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
	for i, m := range incidents(ms) {
		if want := map[bool]Type{true: IncidentCreated, false: IncidentUpdated}[i == 0]; m.Type != want {
			t.Errorf("message %d is %s, want %s", i, m.Type, want)
		}
		status = append(status, string(m.Incident.Status))
	}
	if got, want := strings.Join(status, " "), "dispatching dispatching assigned on_scene transporting at_facility closed"; got != want {
		t.Errorf("statuses %q, want %q", got, want)
	}
	last := incidents(ms)[6].Incident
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

// A partner sees the merge and then the split, and goes on with the incident.
func TestASampleCanMergeAndSplitAgain(t *testing.T) {
	survivor := uuid.NewV7()
	events, err := Sample{Places: testPlaces(t), Severity: incident.SevRed, Start: begin, MergeInto: survivor}.Events()
	if err != nil {
		t.Fatal(err)
	}
	b := redOnly(t)
	b.Reference = func(id uuid.UUID) (incident.Reference, bool) { return exampleRef, id == survivor }
	var got []string
	for _, m := range incidents(build(t, b, events)) {
		got = append(got, string(m.Incident.Status))
	}
	if want := "dispatching merged dispatching dispatching assigned on_scene transporting at_facility closed"; strings.Join(got, " ") != want {
		t.Errorf("statuses %q, want %q", strings.Join(got, " "), want)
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
	// What came before must still reach 912.
	for _, unknown := range []func(uuid.UUID) (incident.Reference, bool){nil, func(uuid.UUID) (incident.Reference, bool) { return "", false }} {
		b.Reference = unknown
		if ms, err := b.Messages(events); err == nil || len(ms) != 1 || ms[0].Type != IncidentCreated {
			t.Errorf("a merge into an unknown incident: %d messages, err = %v; want the first message and an error", len(ms), err)
		}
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

// The middle of a ward is not where the patient is.
func TestAWardAloneCarriesNoSquare(t *testing.T) {
	events := upTo(sampleOf(t, incident.SevRed), incident.EvDispatchReady)
	last := &events[len(events)-1]
	last.Payload = []byte(strings.Replace(string(last.Payload), `"landmark"`, `"ward"`, 1))
	if loc := build(t, redOnly(t), events)[0].Incident.Location; loc.Quality != "ward" || loc.Zone != nil {
		t.Fatalf("location = %+v, want the ward without a zone", loc)
	}
}

// The place is looked up in the version that the incident was located with. If
// that is missing, 912 gets the zone and is told to ask.
func TestAnUnknownPlaceIsNeverSentAsALandmark(t *testing.T) {
	events := upTo(sampleOf(t, incident.SevRed), incident.EvDispatchReady)
	last := &events[len(events)-1]
	last.Payload = []byte(strings.Replace(string(last.Payload), "{", `{"gazetteer_version":"v7",`, 1))
	b, places, asked := redOnly(t), testPlaces(t), ""
	b.Places = func(v string) (location.File, bool) { asked = v; return location.File{}, false }
	loc := build(t, b, events)[0].Incident.Location
	if asked != "v7" || loc.Quality != "fuzzy" || loc.Landmark != nil || loc.Zone == nil || loc.Ward.Name == "" {
		t.Errorf("asked for %q, location = %+v", asked, loc)
	}
	places.Landmarks[0].Name.EN = "Home of a caller 0772 123 456"
	b.Places = func(string) (location.File, bool) { return places, true }
	if loc := build(t, b, events)[0].Incident.Location; loc.Landmark == nil || loc.Landmark.Name != places.Landmarks[0].ID {
		t.Errorf("a landmark name with a phone number: %+v", loc.Landmark)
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
