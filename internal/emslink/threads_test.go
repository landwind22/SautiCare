package emslink

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
)

func threadsOf(j *Journal) []Thread {
	threads, _ := j.Threads()
	return threads
}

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
	if got := threadsOf(j); got == nil || len(got) != 0 {
		t.Errorf("an empty journal has %v, want an empty list", got)
	}
	thread := func(events []incident.Event) Thread {
		t.Helper()
		if err := j.Publish(build(t, redOnly(t), events)...); err != nil {
			t.Fatal(err)
		}
		got := threadsOf(j)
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
	got := threadsOf(j)[0].Answers
	if kinds := []Type{got[0].Type, got[1].Type}; len(got) != 2 || !slices.Equal(kinds, []Type{IncidentAcknowledged, AmbulanceReported}) {
		t.Errorf("answers %v", kinds)
	}

	// Of several answers about the same thing the newest counts, by 912's own time.
	sayAt := func(after time.Duration, a Ambulance) {
		t.Helper()
		m := Message{ID: uuid.NewV7(), SchemaVersion: SchemaVersion, Type: AmbulanceReported, Reference: first.Reference, OccurredAt: begin.Add(after), Ambulance: &a}
		if _, err := j.Record(context.Background(), "912", EMS912().Reads, m); err != nil {
			t.Fatal(err)
		}
	}
	sayAt(40*time.Minute, Ambulance{RequestID: second.RequestID, Status: "declined"})
	sayAt(35*time.Minute, Ambulance{RequestID: second.RequestID, Status: "accepted"}) // it arrives late
	sayAt(45*time.Minute, Ambulance{RequestID: first.RequestID, Status: "accepted"})  // newer, but about the request taken back
	sayAt(41*time.Minute, Ambulance{RequestID: second.RequestID, Status: "standby", Unit: "u2"})
	for i := range 200 {
		sayAt(42*time.Minute+time.Duration(i)*time.Second, Ambulance{RequestID: second.RequestID, Status: "dispatched", Unit: "u1"})
	}
	sayAt(50*time.Minute, Ambulance{RequestID: second.RequestID, Status: "on_scene", Unit: "u1"})
	var counts []string
	for _, m := range threadsOf(j)[0].Answers {
		if a := m.Ambulance; a != nil {
			counts = append(counts, strings.TrimSpace(a.Unit+" "+a.Status))
		}
	}
	if want := []string{"declined", "u2 standby", "u1 on_scene"}; !slices.Equal(counts, want) {
		t.Errorf("what counts is %q, want %q", counts, want)
	}

	erase := Message{ID: uuid.NewV7(), SchemaVersion: SchemaVersion, Type: ErasureRequested, Reference: first.Reference, OccurredAt: begin.Add(time.Hour), Erasure: &Erasure{Reason: ErasureReasons[0]}}
	if err := j.Publish(erase); err != nil {
		t.Fatal(err)
	}
	if got := threadsOf(j); len(got) != 0 {
		t.Errorf("an erased incident still shows: %+v", got)
	}
}

// An incident that is over leaves the list, so that it cannot grow for ever. A
// merged call that is split off again is open, and comes back.
func TestThreadsHoldOnlyIncidentsThatAreOpen(t *testing.T) {
	j := &Journal{Now: func() time.Time { return begin.Add(time.Hour) }}
	record := upTo(sampleOf(t, incident.SevRed), incident.EvArrived)
	open := build(t, redOnly(t), record)
	if err := j.Publish(open...); err != nil {
		t.Fatal(err)
	}
	last := open[len(open)-1]
	for _, m := range slices.Backward(open) {
		if m.Incident != nil {
			last = m
			break
		}
	}
	for i, x := range []struct {
		status incident.State
		want   int
	}{{incident.StateClosed, 0}, {last.Incident.Status, 1}} {
		m, in := last, *last.Incident
		in.Status, in.Revision = x.status, in.Revision+int64(i)+1
		m.ID, m.Type, m.Incident = uuid.NewV7(), IncidentUpdated, &in
		if err := j.Publish(m); err != nil {
			t.Fatal(err)
		}
		if got := threadsOf(j); len(got) != x.want {
			t.Errorf("%s: %d threads, want %d", x.status, len(got), x.want)
		}
	}
}

// The console reads all incidents in one reply, so what 912 says about one must
// not crowd out the others: neither many units, nor many requests taken back.
func TestOneIncidentCannotFillTheReply(t *testing.T) {
	j := &Journal{Now: func() time.Time { return begin.Add(10 * time.Hour) }}
	events := upTo(sampleOf(t, incident.SevRed), incident.EvArrived)
	say := func(after time.Duration, a Ambulance) {
		t.Helper()
		m := Message{ID: uuid.NewV7(), SchemaVersion: SchemaVersion, Type: AmbulanceReported, Reference: threadsOf(j)[0].Reference, OccurredAt: begin.Add(after), Ambulance: &a}
		if _, err := j.Record(context.Background(), "912", EMS912().Reads, m); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 30 {
		for _, f := range []string{incident.FlagAmbulanceNeeded, incident.FlagAmbulanceNotNeeded} {
			events = add(t, events, incident.EvFlagged, incident.ActorSystem, map[string]any{"flag": f})
			if err := j.Publish(build(t, redOnly(t), events)...); err != nil {
				t.Fatal(err)
			}
			if id := threadsOf(j)[0].RequestID; id != nil {
				say(time.Duration(i)*time.Minute, Ambulance{RequestID: id, Status: "accepted"})
			}
		}
	}
	if got := threadsOf(j)[0]; got.RequestID != nil || len(got.Answers) != 0 {
		t.Errorf("after 30 requests taken back, %d answers still count", len(got.Answers))
	}
	const units = 500
	for i := range units { // the newest does not come last
		n := (i + 7) % units
		say(time.Hour+time.Duration(n)*time.Minute/2, Ambulance{Status: "dispatched", Unit: fmt.Sprintf("%064d", n)})
	}
	got := threadsOf(j)[0]
	if len(got.Answers) != maxUnits || got.MoreUnits != units-maxUnits {
		t.Fatalf("%d units and %d more, want %d and %d", len(got.Answers), got.MoreUnits, maxUnits, units-maxUnits)
	}
	for _, m := range got.Answers {
		if m.Ambulance.Unit < fmt.Sprintf("%064d", units-maxUnits) {
			t.Errorf("unit %s is older than one that was left out", m.Ambulance.Unit)
		}
	}
	if data, err := json.Marshal(got); err != nil || len(data) > 12<<10 {
		t.Errorf("one incident takes %d bytes (%v)", len(data), err)
	}
}

// "No answer yet" must be true. What 912 said about the request that stands
// counts, whatever it says later about its units or about an earlier request.
func TestAnAnswerToTheRequestThatStandsIsNeverLost(t *testing.T) {
	type report struct {
		minute  int
		unit    string
		status  string
		request int // 1 was taken back, 2 stands, 0 is none
	}
	crowd := []report{{30, "u0", "dispatched", 2}}
	for i := range maxUnits + 5 {
		crowd = append(crowd, report{31, fmt.Sprintf("old%02d", i), "cancelled", 1})
	}
	for _, x := range []struct {
		name     string
		say      []report
		answered bool
		shown    []string // units, in the order in which they came
		more     int
	}{
		{"nothing", nil, false, nil, 0},
		{"news of the earlier request only", []report{{30, "u1", "cancelled", 1}}, false, []string{"u1 cancelled"}, 0},
		{"a unit that answers no request", []report{{30, "u1", "standby", 0}}, false, []string{"u1 standby"}, 0},
		{"the answer is older than many others", crowd, true, append([]string{"u0 dispatched"}, slices.Repeat([]string{"old"}, maxUnits-1)...), 6},
		{"the unit is freed from the earlier request later", []report{{30, "u1", "dispatched", 2}, {31, "u1", "cancelled", 1}}, true, []string{"u1 dispatched", "u1 cancelled"}, 0},
		{"the same, but it arrives in the other order", []report{{31, "u1", "cancelled", 1}, {30, "u1", "dispatched", 2}}, true, []string{"u1 cancelled", "u1 dispatched"}, 0},
		{"the unit has newer news without a request", []report{{30, "u1", "dispatched", 2}, {31, "u1", "standby", 0}}, true, []string{"u1 standby"}, 0},
	} {
		j := &Journal{Now: func() time.Time { return begin.Add(time.Hour) }}
		events := upTo(sampleOf(t, incident.SevRed), incident.EvArrived)
		ids := []*uuid.UUID{nil}
		for _, f := range []string{incident.FlagAmbulanceNeeded, incident.FlagAmbulanceNotNeeded, incident.FlagAmbulanceNeeded} {
			events = add(t, events, incident.EvFlagged, incident.ActorSystem, map[string]any{"flag": f})
			if err := j.Publish(build(t, redOnly(t), events)...); err != nil {
				t.Fatal(err)
			}
			if id := threadsOf(j)[0].RequestID; id != nil {
				ids = append(ids, id)
			}
		}
		for _, r := range x.say {
			m := Message{ID: uuid.NewV7(), SchemaVersion: SchemaVersion, Type: AmbulanceReported, Reference: threadsOf(j)[0].Reference,
				OccurredAt: begin.Add(time.Duration(r.minute) * time.Minute), Ambulance: &Ambulance{RequestID: ids[r.request], Status: r.status, Unit: r.unit}}
			if _, err := j.Record(context.Background(), "912", EMS912().Reads, m); err != nil {
				t.Fatal(err)
			}
		}
		got := threadsOf(j)[0]
		var shown []string
		for _, m := range got.Answers {
			if s := m.Ambulance.Unit + " " + m.Ambulance.Status; strings.HasPrefix(s, "old") {
				shown = append(shown, "old")
			} else {
				shown = append(shown, s)
			}
		}
		if got.Answered != x.answered || got.MoreUnits != x.more || !slices.Equal(shown, x.shown) {
			t.Errorf("%s: answered %v, %d more, %q; want %v, %d, %q", x.name, got.Answered, got.MoreUnits, shown, x.answered, x.more, x.shown)
		}
		// Once the request is taken back, no answer to it counts for the next one.
		for _, f := range []string{incident.FlagAmbulanceNotNeeded, incident.FlagAmbulanceNeeded} {
			events = add(t, events, incident.EvFlagged, incident.ActorSystem, map[string]any{"flag": f})
			if err := j.Publish(build(t, redOnly(t), events)...); err != nil {
				t.Fatal(err)
			}
			if threadsOf(j)[0].Answered {
				t.Errorf("%s: after %s an old answer still counts", x.name, f)
			}
		}
	}
}

// "No answer yet" means that 912 has the request and decides. That Sauti has
// published it is not enough: 912 may not have read it, or may have refused it.
func TestARequestIsReceivedOnlyWithProof(t *testing.T) {
	ctx, reads := context.Background(), EMS912().Reads
	for _, x := range []struct {
		name string
		do   func(j *Journal, ask Message)
		want string
	}{
		{"published only", func(*Journal, Message) {}, "no"},
		{"given out, and no sign that it arrived", func(j *Journal, _ Message) {
			page, _ := j.After(ctx, reads, "", 100)
			j.ReadBy912("", page.Next)
		}, "maybe"},
		{"the page before it given out", func(j *Journal, _ Message) {
			all, _ := j.After(ctx, reads, "", 100)
			page, _ := j.After(ctx, reads, "", len(all.Messages)-1)
			j.ReadBy912("", page.Next)
		}, "no"},
		{"read up to the message before it, and given it", func(j *Journal, _ Message) {
			all, _ := j.After(ctx, reads, "", 100)
			page, _ := j.After(ctx, reads, "", len(all.Messages)-1)
			j.ReadBy912(page.Next, all.Next)
		}, "maybe"},
		{"read past it", func(j *Journal, _ Message) {
			page, _ := j.After(ctx, reads, "", 100)
			j.ReadBy912(page.Next, page.Next)
			first, _ := j.After(ctx, reads, "", 1)
			j.ReadBy912(first.Next, first.Next) // 912 reads again from the beginning, and still has it
		}, "yes"},
		{"a cursor that is none", func(j *Journal, _ Message) { j.ReadBy912("nonsense", "nonsense") }, "no"},
		{"taken at its own address", func(j *Journal, ask Message) { j.PushedTo912(ask.ID, nil) }, "yes"},
		{"another message taken", func(j *Journal, _ Message) { j.PushedTo912(uuid.NewV7(), nil) }, "no"},
		{"its own address is down", func(j *Journal, ask Message) { j.PushedTo912(ask.ID, errors.New("down")) }, "no"},
		{"its own address did not answer", func(j *Journal, ask Message) {
			j.PushedTo912(ask.ID, fmt.Errorf("%w: gone", ErrUncertain))
			j.PushedTo912(ask.ID, errors.New("down")) // which does not take back the first try
		}, "maybe"},
		{"no answer, and taken at the next try", func(j *Journal, ask Message) {
			j.PushedTo912(ask.ID, ErrUncertain)
			j.PushedTo912(ask.ID, nil)
		}, "yes"},
		{"no answer, and refused at the next try", func(j *Journal, ask Message) {
			j.PushedTo912(ask.ID, ErrUncertain)
			j.PushedTo912(ask.ID, fmt.Errorf("%w: status 422", ErrRefused)) // the second copy, not the first
		}, "maybe"},
		{"refused at once", func(j *Journal, ask Message) {
			j.PushingTo912(ask.ID)
			j.PushedTo912(ask.ID, fmt.Errorf("%w: status 422", ErrRefused))
		}, "no"},
		{"going out now", func(j *Journal, ask Message) { j.PushingTo912(ask.ID) }, "maybe"},
		{"it went out to an address that turned Sauti away", func(j *Journal, ask Message) {
			j.PushingTo912(ask.ID)
			j.PushedTo912(ask.ID, errors.New("denied"))
		}, "no"},
		{"no answer, and turned away at the next try", func(j *Journal, ask Message) {
			j.PushingTo912(ask.ID)
			j.PushedTo912(ask.ID, ErrUncertain)
			j.PushingTo912(ask.ID)
			j.PushedTo912(ask.ID, errors.New("denied"))
		}, "maybe"},
		{"taken, and going out again", func(j *Journal, ask Message) {
			j.PushedTo912(ask.ID, nil)
			j.PushingTo912(ask.ID)
		}, "yes"},
		{"taken, and no answer when it goes out again", func(j *Journal, ask Message) {
			j.PushedTo912(ask.ID, nil)
			j.PushedTo912(ask.ID, ErrUncertain)
		}, "yes"},
		{"answered", func(j *Journal, ask Message) {
			m := Message{ID: uuid.NewV7(), SchemaVersion: SchemaVersion, Type: AmbulanceReported, Reference: ask.Reference, OccurredAt: begin.Add(30 * time.Minute),
				Ambulance: &Ambulance{RequestID: &ask.AmbulanceRequest.RequestID, Status: "accepted"}}
			if _, err := j.Record(ctx, "912", reads, m); err != nil {
				t.Error(err)
			}
		}, "yes"},
	} {
		j := &Journal{Now: func() time.Time { return begin.Add(time.Hour) }}
		events := upTo(sampleOf(t, incident.SevRed), incident.EvArrived)
		publish := func(flag string) (last Message) {
			t.Helper()
			events = add(t, events, incident.EvFlagged, incident.ActorSystem, map[string]any{"flag": flag})
			ms := build(t, redOnly(t), events)
			if err := j.Publish(ms...); err != nil {
				t.Fatal(err)
			}
			return ms[len(ms)-1]
		}
		ask := publish(incident.FlagAmbulanceNeeded)
		if ask.AmbulanceRequest == nil {
			t.Fatalf("the last message is %s, want the request", ask.Type)
		}
		has := func() string {
			switch got := threadsOf(j)[0]; {
			case got.Received && got.NotGiven:
				return "both yes and no"
			case got.Received:
				return "yes"
			case got.NotGiven:
				return "no"
			}
			return "maybe"
		}
		if x.do(j, ask); has() != x.want {
			t.Errorf("%s: 912 has it: %s, want %s", x.name, has(), x.want)
		}
		// Neither the withdrawal nor a new request has the proof of the old one.
		for _, y := range []struct{ flag, want string }{{incident.FlagAmbulanceNotNeeded, "maybe"}, {incident.FlagAmbulanceNeeded, "no"}} {
			if publish(y.flag); has() != y.want {
				t.Errorf("%s: after %s 912 has it: %s, want %s", x.name, y.flag, has(), y.want)
			}
		}
	}
}

// A request can come into the feed long after the responder asked. 912 gets its
// time from then on. What 912 was given before the journal began is not known.
func TestARequestIsTimedFromWhenItCanBeRead(t *testing.T) {
	now := begin.Add(time.Hour)
	j := &Journal{Now: func() time.Time { return now }}
	events := add(t, upTo(sampleOf(t, incident.SevRed), incident.EvArrived), incident.EvFlagged, incident.ActorSystem, map[string]any{"flag": incident.FlagAmbulanceNeeded})
	ms := build(t, redOnly(t), events)
	for range 2 { // to publish it again changes nothing
		if err := j.Publish(ms...); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	asked := ms[len(ms)-1].OccurredAt
	got := threadsOf(j)[0]
	if got.RequestedAt == nil || !got.RequestedAt.Equal(asked) || got.PublishedAt == nil || !got.PublishedAt.Equal(begin.Add(time.Hour)) {
		t.Fatalf("asked %v and published %v, want %v and %v", got.RequestedAt, got.PublishedAt, asked, begin.Add(time.Hour))
	}
	for since, want := range map[time.Time]bool{asked: true, asked.Add(time.Second): false} {
		if j.Since = since; threadsOf(j)[0].NotGiven != want {
			t.Errorf("a request from %v, noted since %v: not given is %v, want %v", asked, since, !want, want)
		}
	}
	events = add(t, events, incident.EvFlagged, incident.ActorSystem, map[string]any{"flag": incident.FlagAmbulanceNotNeeded})
	if err := j.Publish(build(t, redOnly(t), events)...); err != nil || threadsOf(j)[0].PublishedAt != nil {
		t.Errorf("a request that was taken back keeps its time: %v", err)
	}
}
