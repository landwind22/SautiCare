//go:build integration

package wiring_test

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/field"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/emsfeed"
	"sautihealth.com/sauti/internal/platform/ivr"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/sim"
	"sautihealth.com/sauti/internal/respond"
	"sautihealth.com/sauti/internal/responder"
)

// The link with 912 on a real database, with the login roles that the services
// use (ADR-0063).

func (r *engineRig) as(t *testing.T, role string) *opstore.Store {
	t.Helper()
	p, err := pg.Connect(r.ctx, r.c.DSN(pg.StoreOperational, role), "test", 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return opstore.New(p)
}

// board checks what a coordinator sees about 912, on the board and in the
// incident itself, with the console's own login role.
func (r *engineRig) board(t *testing.T, id uuid.UUID, counts opstore.ConsoleTaskCounts, ok func(*opstore.ConsoleEMS) bool) {
	t.Helper()
	snap, err := r.console.ConsoleBoardSnapshot(r.ctx, true, 100)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Counts.DeskWaiting != counts.DeskWaiting || snap.Counts.DeskUnanswered != counts.DeskUnanswered {
		t.Errorf("the board counts %d waiting and %d unanswered, want %d and %d", snap.Counts.DeskWaiting, snap.Counts.DeskUnanswered, counts.DeskWaiting, counts.DeskUnanswered)
	}
	i := slices.IndexFunc(snap.Incidents, func(x opstore.ConsoleIncident) bool { return x.ID == id })
	if i < 0 {
		t.Fatalf("incident %s is not on the board", id)
	}
	d, err := r.console.ConsoleIncidentDetail(r.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !ok(snap.Incidents[i].EMS) || !ok(d.Incident.EMS) {
		t.Errorf("the board has %+v and the incident %+v", snap.Incidents[i].EMS, d.Incident.EMS)
	}
}

// answered is an incident in the order in which intake writes it: the answers,
// the classification, and then the place with the gazetteer version.
func (r *engineRig) answered(t *testing.T, sev incident.Severity) uuid.UUID {
	t.Helper()
	ref, err := incident.NewReference(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	o, err := r.intake.OpenIncident(r.ctx, incident.OpenParams{Reference: ref, Channel: incident.ChannelUSSDAT, SessionID: uuid.NewV7(),
		ProviderSessionID: "ATUid_" + uuid.NewV4().String(), NetworkCode: "64110", IdemKey: "ussd:at:start",
		Phone: crypto.Sealed{KeyID: "dev:k:2", Ciphertext: []byte{1}}, PhoneMAC: crypto.MAC{KeyID: "dev:k:2", Sum: make([]byte, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	mark, _ := r.gaz.Landmark("w01_market")
	const answer = `{"screen":%d,"field":%q,"value":%q}`
	for i, e := range []incident.AppendParams{
		{Type: incident.EvScreenAnswered, Payload: fmt.Appendf(nil, answer, 3, incident.FieldCategory, "obstetric")},
		{Type: incident.EvScreenAnswered, Payload: fmt.Appendf(nil, answer, 4, incident.FieldAgeBand, "age_18_59")},
		{Type: incident.EvScreenAnswered, Payload: fmt.Appendf(nil, answer, 6, incident.FieldWard, mark.WardID)},
		{Type: incident.EvScreenAnswered, Payload: fmt.Appendf(nil, answer, 7, incident.FieldLandmark, mark.ID)},
		{Type: incident.EvClassified, Payload: fmt.Appendf(nil, `{"severity":%q}`, sev), LogicVersion: "tool1-test+sha256:000000000000"},
		{Type: incident.EvDispatchReady, Payload: fmt.Appendf(nil, `{"zone":{"col":%d,"row":%d},"location_quality":"landmark","gazetteer_version":%q}`,
			mark.Cell.Col, mark.Cell.Row, r.gaz.Version)},
	} {
		e.IncidentID, e.ActorKind, e.IdemKey = o.IncidentID, incident.ActorSystem, fmt.Sprintf("t:%d", i)
		if _, err := r.intake.Append(r.ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	return o.IncidentID
}

func feedOf(r *engineRig, store emsfeed.Store) (*emsfeed.Publisher, *emslink.Journal) {
	j := &emslink.Journal{}
	p := &emsfeed.Publisher{Store: store, Journal: j, Share: []incident.Severity{incident.SevRed}, Log: slog.New(slog.DiscardHandler)}
	j.ReadAt = p.ReadAt
	return p, j
}

func messages(t *testing.T, j *emslink.Journal, who emslink.Partner) []emslink.Message {
	t.Helper()
	page, err := j.After(t.Context(), who.Reads, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	return page.Messages
}

func typesOf(ms []emslink.Message) string {
	var out []string
	for _, m := range ms {
		if m.Incident != nil {
			out = append(out, string(m.Incident.Status))
			continue
		}
		out = append(out, string(m.Type))
	}
	return strings.Join(slices.Compact(out), " ")
}

// Option B, end to end: a responder accepts, arrives and asks for an ambulance
// on the USSD menu. 912 reads each step from the event log, and the facility
// hears of the patient. The feed's own login cannot change anything.
func TestAResponderOnTheMenuReaches912(t *testing.T) {
	r := newEngineRig(t, nil)
	r.responder(t, responder.RoleTransporter)
	phone := phoneOf(t, r.phones)
	id := r.answered(t, incident.SevRed)
	hidden := r.answered(t, incident.SevYellow)
	r.mustProcess(t, id)

	readonly := r.as(t, "op_readonly")
	feed, j := feedOf(r, readonly)
	sync := func() []emslink.Message {
		t.Helper()
		if err := feed.Sync(r.ctx); err != nil {
			t.Fatal(err)
		}
		return messages(t, j, emslink.EMS912())
	}
	first := sync()
	if typesOf(first) != "dispatching" || first[0].Incident.Category != "obstetric" || first[0].Incident.Location.Landmark == nil {
		t.Fatalf("912 reads %q, %+v", typesOf(first), first[0].Incident)
	}
	if feed.ReadAt().Before(time.Now().Add(-time.Minute)) {
		t.Errorf("read at %v", feed.ReadAt())
	}

	menu, err := respond.New(respond.Config{Store: r.intake, Keys: r.ids, Copy: r.cfg.Responder, Tool1: r.cfg.Tool1, Gazetteer: r.gaz,
		ScreenLimit: r.cfg.Intake.DefaultScreenCharLimit, MinPerZone: r.cfg.Field.MinPerZone(), Tool2: r.cfg.Tool2, AskAmbulance: true})
	if err != nil {
		t.Fatal(err)
	}
	dial := func(text string) string { t.Helper(); return dialMenu(t, menu, phone, text).Text }
	dial("1")   // accept
	dial("1*1") // arrived
	dial("1*5") // ask for an ambulance
	dial("1*5") // the network repeats it
	got := sync()
	if typesOf(got) != "dispatching assigned on_scene ambulance.requested" {
		t.Fatalf("912 reads %q after the request", typesOf(got))
	}
	request := got[len(got)-1].AmbulanceRequest
	// By these two times the console tells this request from an earlier one.
	r.board(t, id, opstore.ConsoleTaskCounts{}, func(e *opstore.ConsoleEMS) bool {
		return e != nil && e.AmbulanceAskedAt != nil && e.AmbulanceAskedAt.Equal(got[len(got)-1].OccurredAt)
	})
	if needed, err := r.intake.AmbulanceNeeded(r.ctx, id); err != nil || !needed {
		t.Errorf("needed = %v, %v", needed, err)
	}

	// 912 answers. Its answer is checked against the real incident.
	yes := emslink.Message{ID: uuid.NewV7(), SchemaVersion: emslink.SchemaVersion, Type: emslink.AmbulanceReported, Reference: got[0].Reference, OccurredAt: time.Now(),
		Ambulance: &emslink.Ambulance{Status: "accepted", RequestID: &request.RequestID}}
	if rec, err := j.Record(r.ctx, "ems-912", emslink.EMS912().Reads, yes); err != nil || rec.Request != emslink.RequestOpen {
		t.Errorf("912 accepts: %+v, %v", rec, err)
	}

	for _, st := range []string{"departed", "at_facility"} {
		var who uuid.UUID
		snap, err := r.store.DispatchSnapshot(r.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range snap.Alerts {
			if a.Role == responder.RoleTransporter {
				who = a.ResponderID
			}
		}
		if _, err := r.intake.RecordFieldStatus(r.ctx, id, who, field.Status(st), "hc_test_1", "t:"+st); err != nil {
			t.Fatal(err)
		}
	}
	// The patient has arrived: a responder who asks now must hear that it is too late.
	if ok, err := r.intake.SetAmbulanceNeeded(r.ctx, id, true, "late"); err != nil || ok {
		t.Errorf("asked after the arrival: taken %v, %v", ok, err)
	}
	if got := typesOf(sync()); got != "dispatching assigned on_scene ambulance.requested transporting at_facility ambulance.request_withdrawn" {
		t.Errorf("912 reads %q at the end", got)
	}
	clinic := messages(t, j, emslink.Facility("clinic", "hc_test_1"))
	if len(clinic) != 1 || clinic[0].Handover == nil || len(messages(t, j, emslink.Facility("other", "hc_test_2"))) != 0 {
		t.Errorf("the facility reads %+v", clinic)
	}

	// After a restart the same messages are there, with the same IDs.
	again, j2 := feedOf(r, readonly)
	if err := again.Sync(r.ctx); err != nil {
		t.Fatal(err)
	}
	before, after := messages(t, j, emslink.EMS912()), messages(t, j2, emslink.EMS912())
	if !slices.EqualFunc(before, after, func(a, b emslink.Message) bool { return a.ID == b.ID }) {
		t.Errorf("after a restart: %q, before: %q", typesOf(after), typesOf(before))
	}
	p, err := readonly.Projection(r.ctx, hidden)
	if err != nil || slices.ContainsFunc(after, func(m emslink.Message) bool { return m.Reference == p.Reference }) {
		t.Errorf("the yellow incident was shared (%v)", err)
	}
	if _, err := readonly.FlagIncident(r.ctx, id, 0, "x", "x"); err == nil {
		t.Error("the feed's login can write to an incident")
	}
	r.noDrift(t)
}

// The last word of the responders counts, and an incident that is over takes none.
func TestTheLastWordAboutAnAmbulanceCounts(t *testing.T) {
	r := newEngineRig(t, nil)
	id := r.answered(t, incident.SevRed)
	var asked []time.Time // when the request that stands was made
	for i, want := range []bool{true, false, true, false} {
		ok, err := r.intake.SetAmbulanceNeeded(r.ctx, id, want, fmt.Sprintf("k%d", i))
		if err != nil || !ok {
			t.Fatalf("word %d: %v, %v", i, ok, err)
		}
		if got, err := r.intake.AmbulanceNeeded(r.ctx, id); err != nil || got != want {
			t.Errorf("after word %d: needed %v, want %v (%v)", i, got, want, err)
		}
		r.board(t, id, opstore.ConsoleTaskCounts{}, func(e *opstore.ConsoleEMS) bool {
			if e != nil && e.AmbulanceAskedAt != nil {
				asked = append(asked, *e.AmbulanceAskedAt)
			}
			return e != nil && (e.AmbulanceAskedAt != nil) == want
		})
	}
	if len(asked) < 2 || !asked[len(asked)-1].After(asked[0]) {
		t.Errorf("the second request has the time of the first: %v", asked)
	}
	if ok, err := r.intake.SetAmbulanceNeeded(r.ctx, id, true, "again"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := r.intake.Append(r.ctx, incident.AppendParams{IncidentID: id, Type: incident.EvClosed, ActorKind: incident.ActorSystem, IdemKey: "end"}); err != nil {
		t.Fatal(err)
	}
	r.board(t, id, opstore.ConsoleTaskCounts{}, func(e *opstore.ConsoleEMS) bool { return e != nil && e.AmbulanceAskedAt == nil })
	if ok, err := r.intake.SetAmbulanceNeeded(r.ctx, id, true, "late"); err != nil || ok {
		t.Errorf("an incident that is over: %v, %v", ok, err)
	}
	r.noDrift(t)
}

// Option A on the database: who is due, when again, and when no more. The voice
// service's own login can record it.
func TestDeskCallsAreDueUntilSomebodyConfirms(t *testing.T) {
	r := newEngineRig(t, nil)
	red, yellow := r.answered(t, incident.SevRed), r.answered(t, incident.SevYellow)
	due := func(retry time.Duration) []opstore.DeskCall {
		t.Helper()
		d, err := r.ivr.DueDeskCalls(r.ctx, retry, time.Hour, 10)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	flag := func(id uuid.UUID, f, key string) bool {
		t.Helper()
		fresh, err := r.ivr.FlagIncident(r.ctx, id, 0, f, key)
		if err != nil {
			t.Fatal(err)
		}
		return fresh
	}
	if d := due(time.Minute); len(d) != 1 || d[0].IncidentID != red || d[0].Calls != 0 {
		t.Fatalf("due %+v, want the red incident %s and not %s", d, red, yellow)
	}
	r.board(t, red, opstore.ConsoleTaskCounts{}, func(e *opstore.ConsoleEMS) bool { return e == nil })
	if !flag(red, incident.FlagDeskCalled, "ems-desk:call:1") || flag(red, incident.FlagDeskCalled, "ems-desk:call:1") {
		t.Error("the same call was claimed twice, or not at all")
	}
	if d := due(time.Minute); len(d) != 0 {
		t.Errorf("due again at once: %+v", d)
	}
	r.board(t, red, opstore.ConsoleTaskCounts{DeskWaiting: 1}, func(e *opstore.ConsoleEMS) bool {
		return e != nil && e.DeskCalls == 1 && e.DeskLastCallAt != nil && e.DeskConfirmedAt == nil && e.DeskUnansweredAt == nil && e.AmbulanceAskedAt == nil
	})
	if d := due(0); len(d) != 1 || d[0].Calls != 1 {
		t.Errorf("after the retry time: %+v", d)
	}
	// The next call is late, but may still come. Then nobody is ringing any more.
	r.age(t, red, 4*time.Minute)
	r.board(t, red, opstore.ConsoleTaskCounts{DeskWaiting: 1}, func(e *opstore.ConsoleEMS) bool { return e != nil && !e.DeskCallsStopped })
	r.age(t, red, 90*time.Second)
	r.board(t, red, opstore.ConsoleTaskCounts{DeskUnanswered: 1}, func(e *opstore.ConsoleEMS) bool {
		return e != nil && e.DeskCallsStopped && e.DeskUnansweredAt == nil
	})
	stale := due(0)[0]
	flag(red, incident.FlagDeskSeen, "ems-desk:seen")
	if err := r.ivr.EscalateIf(r.ctx, red, stale.Version, incident.ReasonEMSDeskUnconfirmed, "ems-desk"); !errors.Is(err, incident.ErrVersionConflict) {
		t.Errorf("a coordinator is told that nobody confirmed, on what was read before the confirmation: %v", err)
	}
	if p, err := r.intake.Projection(r.ctx, red); err != nil || p.Escalated {
		t.Errorf("escalated %v, %v", p.Escalated, err)
	}
	if _, err := r.ivr.FlagIncident(r.ctx, red, stale.Version, incident.FlagDeskCalled, "ems-desk:call:2"); !errors.Is(err, incident.ErrVersionConflict) {
		t.Errorf("a call claimed on what was read before the confirmation: err = %v", err)
	}
	if d := due(0); len(d) != 0 {
		t.Errorf("due after a person confirmed: %+v", d)
	}
	for f, want := range map[string]bool{incident.FlagDeskSeen: true, incident.FlagDeskUnanswered: false} {
		if got, err := r.ivr.IncidentFlagged(r.ctx, red, f); err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", f, got, err, want)
		}
	}
	r.board(t, red, opstore.ConsoleTaskCounts{}, func(e *opstore.ConsoleEMS) bool { return e != nil && e.DeskConfirmedAt != nil && !e.DeskCallsStopped })

	// Two calls that nobody confirmed, a ward without a number, and an incident that is over.
	other, unknown, over := r.answered(t, incident.SevRed), r.answered(t, incident.SevRed), r.answered(t, incident.SevRed)
	flag(other, incident.FlagDeskCalled, "ems-desk:call:1")
	flag(other, incident.FlagDeskCalled, "ems-desk:call:2")
	// The coordinator is told once, also when the round is repeated on what it read.
	p, err := r.intake.Projection(r.ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.ivr.EscalateIf(r.ctx, other, p.Version, incident.ReasonEMSDeskUnconfirmed, "ems-desk"); err != nil {
			t.Error(err)
		}
	}
	if q, err := r.intake.Projection(r.ctx, other); err != nil || !q.Escalated || q.Version != p.Version+1 {
		t.Errorf("escalated %v at version %d, %v, want version %d", q.Escalated, q.Version, err, p.Version+1)
	}
	for _, id := range []uuid.UUID{other, unknown, over} {
		flag(id, incident.FlagDeskUnanswered, "ems-desk:unanswered")
	}
	if _, err := r.intake.Append(r.ctx, incident.AppendParams{IncidentID: over, Type: incident.EvClosed, ActorKind: incident.ActorSystem, IdemKey: "end"}); err != nil {
		t.Fatal(err)
	}
	r.board(t, other, opstore.ConsoleTaskCounts{DeskUnanswered: 2}, func(e *opstore.ConsoleEMS) bool { return e != nil && e.DeskCalls == 2 && e.DeskUnansweredAt != nil })
	r.board(t, unknown, opstore.ConsoleTaskCounts{DeskUnanswered: 2}, func(e *opstore.ConsoleEMS) bool {
		return e != nil && e.DeskCalls == 0 && e.DeskLastCallAt == nil && e.DeskUnansweredAt != nil
	})
	// A confirmation that comes after all counts.
	flag(other, incident.FlagDeskSeen, "ems-desk:seen")
	r.board(t, other, opstore.ConsoleTaskCounts{DeskUnanswered: 1}, func(e *opstore.ConsoleEMS) bool { return e != nil && e.DeskConfirmedAt != nil })
	// Dispatch goes on beside all this: the responder is alerted.
	r.responder(t, responder.RoleVHT)
	snap := r.mustProcess(t, red)
	if as := alertsOf(snap, responder.RoleVHT); len(as) != 1 || r.deliveries.count(as[0].ID, dispatch.PurposeAlert) != 1 {
		t.Errorf("alerts %+v after the desk calls, want one that was delivered", as)
	}
	r.noDrift(t)
}

// Which cases a coordinator is told of, because nobody at the 912 desk confirmed
// in time (ADR-0073). It depends on no call: a case is on this list also if no line
// was free for one, if one was free only just now, and if ivr-controller was stopped
// until it was too old for one.
func TestACoordinatorIsToldOfEachSilentDeskOnce(t *testing.T) {
	r := newEngineRig(t, nil)
	told := func(retry time.Duration) map[uuid.UUID]opstore.DeskCall {
		t.Helper()
		l, err := r.ivr.DeskSilences(r.ctx, retry, 10)
		if err != nil {
			t.Fatal(err)
		}
		out := map[uuid.UUID]opstore.DeskCall{}
		for _, x := range l {
			out[x.IncidentID] = x
		}
		return out
	}
	flag := func(id uuid.UUID, f, key string) {
		t.Helper()
		if _, err := r.ivr.FlagIncident(r.ctx, id, 0, f, key); err != nil {
			t.Fatal(err)
		}
	}
	red := map[string]uuid.UUID{}
	for _, name := range []string{"new", "never called", "just called", "called", "no number", "confirmed", "phoned in", "stopped for hours", "yesterday", "closed"} {
		red[name] = r.answered(t, incident.SevRed)
	}
	yellow := r.answered(t, incident.SevYellow)
	for _, name := range []string{"never called", "just called", "called", "confirmed", "phoned in", "closed"} {
		if name == "called" || name == "confirmed" {
			flag(red[name], incident.FlagDeskCalled, "ems-desk:call:1")
		}
		r.age(t, red[name], 4*time.Minute)
	}
	r.age(t, yellow, 4*time.Minute)
	flag(red["just called"], incident.FlagDeskCalled, "ems-desk:call:1")
	flag(red["called"], incident.FlagDeskCalled, "ems-desk:call:2")
	flag(red["confirmed"], incident.FlagDeskSeen, "ems-desk:seen")
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(r.ctx, `UPDATE op.incidents SET channel = 'console' WHERE id = $1`, red["phoned in"]); err != nil {
		t.Fatal(err)
	}
	if err := r.console.ConsoleRecordPhonedIn(r.ctx, red["phoned in"], uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	flag(red["no number"], incident.FlagDeskUnanswered, "ems-desk:unanswered")
	r.age(t, red["stopped for hours"], 5*time.Hour)
	r.age(t, red["yesterday"], 25*time.Hour)
	if _, err := r.intake.Append(r.ctx, incident.AppendParams{IncidentID: red["closed"], Type: incident.EvClosed, ActorKind: incident.ActorSystem, IdemKey: "end"}); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"never called": 0, "just called": 1, "called": 2, "no number": 0, "stopped for hours": 0} // and the calls so far
	got := told(3 * time.Minute)
	if len(got) != len(want) {
		t.Errorf("%d cases, want %d: %v of %v", len(got), len(want), got, red)
	}
	for name, calls := range want {
		x, ok := got[red[name]]
		if !ok || x.Calls != calls {
			t.Errorf("%s: listed %v with %d calls, want %d", name, ok, x.Calls, calls)
			continue
		}
		if err := r.ivr.EscalateIf(r.ctx, x.IncidentID, x.Version, incident.ReasonEMSDeskUnconfirmed, "ems-desk"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := told(3 * time.Minute); len(got) != 0 {
		t.Errorf("after a coordinator was told: %v", got)
	}
	// The desk is still called about those that are new enough.
	due, err := r.ivr.DueDeskCalls(r.ctx, 3*time.Minute, time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(due, func(x opstore.DeskCall) bool { return x.IncidentID == red["never called"] }) ||
		slices.ContainsFunc(due, func(x opstore.DeskCall) bool { return x.IncidentID == red["stopped for hours"] }) {
		t.Errorf("912 is to be rung about %+v", due)
	}
}

// Option A, end to end: the red incident rings the ward's own centre through the
// real telephone client, a person there presses 1, and the event log says so.
func TestTheDeskConfirmsByTelephone(t *testing.T) {
	r := newEngineRig(t, nil)
	id := r.answered(t, incident.SevRed)
	secret := uuid.NewV4().String()
	fake := sim.NewFakeARI("sauti", secret)
	defer fake.Close()
	client, err := ari.New(ari.Config{BaseURL: fake.URL(), User: "sauti", Password: secret, App: "sauti-alerts", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	desk, err := ivr.NewDeskCalls(ivr.DeskCallsConfig{ARI: client, Store: r.ivr, Dial: "PJSIP/{number}@sauti-trunk", Gazetteer: r.gaz})
	if err != nil {
		t.Fatal(err)
	}
	out := ivr.Outbound{ARI: client, Desk: desk}
	go func() { _ = client.Events(r.ctx, func(e ari.Event) { out.Handle(r.ctx, e) }) }()
	select {
	case <-fake.Connected():
	case <-time.After(5 * time.Second):
		t.Fatal("the telephone client did not connect")
	}
	if n, err := desk.RunOnce(r.ctx); err != nil || n != 1 {
		t.Fatalf("%d calls, %v", n, err)
	}
	o := fake.Originated()
	if o[0].Get("endpoint") != "PJSIP/"+r.gaz.DispatchHubs[0].Phone+"@sauti-trunk" || o[0].Get("appArgs") != "ems-desk,"+id.String() {
		t.Fatalf("dialled %v", o)
	}
	wait := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("waited in vain for %s", what)
			}
		}
	}
	ch := "ems-desk-" + id.String() + "-1"
	if o[0].Get("channelId") != ch {
		t.Errorf("the call is %q", o[0].Get("channelId"))
	}
	fake.Answered(ch, "ems-desk", id.String())
	wait("the message", func() bool { return len(fake.Plays(ch)) > 0 })
	if p := fake.Plays(ch)[0]; !slices.Contains(p, "sauti/en/landmark-w01_market") {
		t.Errorf("the desk hears %v", p)
	}
	fake.Press(ch, "1")
	flags := func() []string {
		p, err := r.ivr.Projection(r.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return p.Flags
	}
	wait("the confirmation", func() bool { return slices.Contains(flags(), incident.FlagDeskSeen) })
	wait("the end of the call", func() bool { return fake.HungUp(ch) })
	if n, err := desk.RunOnce(r.ctx); err != nil || n != 0 {
		t.Errorf("rung again: %d, %v", n, err)
	}
	r.noDrift(t)
}
