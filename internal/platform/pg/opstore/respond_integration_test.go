//go:build integration

package opstore_test

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/config"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/respond"
	"sautihealth.com/sauti/internal/responder"
)

// Scenario 10: a decline with reason 3 (bike or fuel problem) is stored,
// linked to the responder, and shown in the responder's history.
func TestScenario10DeclineReasonStoredAndShown(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	tr := r.responder(t, responder.RoleTransporter)
	a := r.issue(t, r.incident, tr, responder.RoleTransporter)
	if out, err := r.intake.DeclineAlert(ctx, a.AlertID, tr, "bike_or_fuel"); err != nil || out != dispatch.OutcomeDeclined {
		t.Fatalf("decline: %s %v", out, err)
	}
	// The history reads as op_readonly and as op_console (CodeRabbit PR #11
	// 4560453650: a column grant, so the console sees the history and no more).
	for role, s := range map[string]*opstore.Store{"op_readonly": r.ro, "op_console": r.console} {
		hist, err := s.AlertHistoryFor(ctx, tr, 10)
		if err != nil || len(hist) != 1 || hist[0].Outcome != dispatch.OutcomeDeclined || hist[0].DeclineReason != "bike_or_fuel" ||
			hist[0].IncidentID != r.incident {
			t.Fatalf("history as %s: %+v %v", role, hist, err)
		}
	}
	if _, err := beginAs(t, r.c, "op_console").Exec(ctx, "SELECT logic_version FROM op.alerts"); err == nil {
		t.Fatal("op_console reads alert columns beyond the history")
	}
	var reason string
	if err := r.c.Owner(t, pg.StoreOperational).QueryRow(ctx, `SELECT payload ->> 'reason' FROM op.incident_events
		WHERE incident_id = $1 AND type = 'alert.declined'`, r.incident).Scan(&reason); err != nil || reason != "bike_or_fuel" {
		t.Fatalf("event reason %q %v", reason, err)
	}
	// Free text is refused from the alert's own responder (only codes are
	// stored), and another responder cannot decline the alert at all.
	owner := r.responder(t, responder.RoleTransporter)
	second := r.issue(t, r.incident, owner, responder.RoleTransporter)
	if _, err := r.intake.DeclineAlert(ctx, second.AlertID, owner, "My bike broke"); err == nil {
		t.Fatal("free text accepted as a reason")
	}
	if _, err := r.intake.DeclineAlert(ctx, second.AlertID, tr, "bike_or_fuel"); err == nil {
		t.Fatal("a responder declined another responder's alert")
	}
}

// The responder menu reads the alert its session is about (op_intake): pinned
// at the session's first screen, so a newer alert cannot redirect an answer
// already under way (I3); at the first screen the responder's active
// assignment (C1: an accepted responder sees where to go again, even with an
// alert still pending that they could not take: CodeRabbit PR #11
// 4560453593), else the newest pending alert of the hour, else the newest
// lapsed one still open (0041), else the newest alert of the hour (a retried
// answer finds it). Nothing about other responders. A responder holds one
// pending alert at a time (0042), so each newer alert follows the lapse of
// the one before.
func TestResponderMenuReads(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	vht := r.responder(t, responder.RoleVHT)
	key := func(n byte) []byte { b := make([]byte, 32); b[0] = n; return b }
	if _, ok, err := r.intake.MenuAlert(ctx, key(1), vht); err != nil || ok {
		t.Fatalf("no alert yet: %v %v", ok, err)
	}
	x := r.issue(t, r.incident, vht, responder.RoleVHT)
	if _, ok, _ := r.intake.MenuAlert(ctx, key(1), vht); ok {
		t.Fatal("a session pinned to no alert must stay so")
	}
	got, ok, err := r.intake.MenuAlert(ctx, key(2), vht)
	if err != nil || !ok || got.AlertID != x.AlertID || got.IncidentID != r.incident || got.Outcome != dispatch.OutcomePending ||
		got.Facts.Reference == "" || got.Facts.Severity != "red" || got.Role != responder.RoleVHT || got.Assigned {
		t.Fatalf("pending alert %+v %v %v", got, ok, err)
	}
	// x lapses (its role still open), then a newer alert on another incident
	// is stood down: the lapsed one, still acceptable, is shown first.
	if ok, err := r.dispatcher.CloseAlert(ctx, x.AlertID, dispatch.OutcomeNoResponse); err != nil || !ok {
		t.Fatalf("lapse: %v %v", ok, err)
	}
	other := dispatchedIncident(t, r.intake).IncidentID
	y := r.issue(t, other, vht, responder.RoleVHT)
	if _, err := r.dispatcher.CloseAlert(ctx, y.AlertID, dispatch.OutcomeStoodDown); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := r.intake.MenuAlert(ctx, key(3), vht); got.AlertID != x.AlertID || !got.Actionable {
		t.Fatalf("newer stood-down alert shown instead of the lapsed one still open: %+v", got)
	}
	// A newer pending alert: a session under way keeps its alert, a new one sees the newer.
	third := dispatchedIncident(t, r.intake).IncidentID
	z := r.issue(t, third, vht, responder.RoleVHT)
	if got, _, _ := r.intake.MenuAlert(ctx, key(2), vht); got.AlertID != x.AlertID {
		t.Fatalf("pinned session redirected to %+v", got)
	}
	if got, _, _ := r.intake.MenuAlert(ctx, key(4), vht); got.AlertID != z.AlertID {
		t.Fatalf("new session %+v", got)
	}
	// x accepted late (its role still open) while z is pending: a new session
	// shows the active assignment, flagged — z could not be accepted (already
	// assigned).
	if _, err := r.intake.AcceptAlert(ctx, x.AlertID, vht); err != nil {
		t.Fatal(err)
	}
	if out, err := r.intake.AcceptAlert(ctx, z.AlertID, vht); err != nil || out.Result != dispatch.AlreadyAssigned {
		t.Fatalf("the pending alert beside the assignment: %+v %v", out, err)
	}
	if got, ok, _ := r.intake.MenuAlert(ctx, key(5), vht); !ok || got.AlertID != x.AlertID || !got.Assigned ||
		got.Outcome != dispatch.OutcomeAccepted {
		t.Fatalf("assignment with an alert pending: %+v %v", got, ok)
	}
	// A session pinned before the acceptance keeps its alert.
	if got, _, _ := r.intake.MenuAlert(ctx, key(4), vht); got.AlertID != z.AlertID {
		t.Fatalf("pinned session redirected to the assignment: %+v", got)
	}
	if _, err := r.dispatcher.CloseAlert(ctx, z.AlertID, dispatch.OutcomeStoodDown); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := r.intake.MenuAlert(ctx, key(6), vht); !ok || got.AlertID != x.AlertID || !got.Assigned {
		t.Fatalf("after accepting: %+v %v", got, ok)
	}
	// Another responder's session key never reads this responder's pin.
	other2 := r.responder(t, responder.RoleVHT)
	if _, ok, _ := r.intake.MenuAlert(ctx, key(5), other2); ok {
		t.Fatal("a pin read by another responder")
	}
	if d, err := r.intake.Duty(ctx, vht); err != nil || !d.On || d.Paused || time.Until(d.Until) < 7*time.Hour {
		t.Fatalf("on duty: %+v %v", d, err)
	}
	// Insurance lapsed: still on duty, but no alert reaches them (F-31).
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(ctx, "UPDATE op.responders SET insured_until = now() - interval '1 day' WHERE id = $1", vht); err != nil {
		t.Fatal(err)
	}
	if d, err := r.intake.Duty(ctx, vht); err != nil || !d.On || !d.Paused {
		t.Fatalf("on duty with lapsed insurance: %+v %v", d, err)
	}
	if _, err := r.intake.SetAvailability(ctx, vht, false, "ussd"); err != nil {
		t.Fatal(err)
	}
	if d, err := r.intake.Duty(ctx, vht); err != nil || d.On {
		t.Fatalf("off duty: %+v %v", d, err)
	}
}

// F-26 (0041): an alert that lapsed while its incident still looks for help
// and its role is open is offered on the menu as actionable, and accepting it
// counts, for a VHT and a transporter alike. Once the role is taken, another
// lapsed alert of that role is no longer actionable, and a pending alert is
// still preferred over a lapsed one.
func TestLapsedAlertWithTheRoleOpenIsOfferedOnTheMenu(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	key := func(n byte) []byte { b := make([]byte, 32); b[0], b[1] = 0x41, n; return b }
	v1, v2, tr := r.responder(t, responder.RoleVHT), r.responder(t, responder.RoleVHT), r.responder(t, responder.RoleTransporter)
	a1, a2, at := r.issue(t, r.incident, v1, responder.RoleVHT), r.issue(t, r.incident, v2, responder.RoleVHT),
		r.issue(t, r.incident, tr, responder.RoleTransporter)
	for _, a := range []dispatch.Issued{a1, a2, at} {
		if ok, err := r.dispatcher.CloseAlert(ctx, a.AlertID, dispatch.OutcomeNoResponse); err != nil || !ok {
			t.Fatalf("lapse: %v %v", ok, err)
		}
	}
	for n, c := range []struct {
		who   uuid.UUID
		alert dispatch.Issued
	}{{v1, a1}, {tr, at}} {
		got, ok, err := r.intake.MenuAlert(ctx, key(byte(n)), c.who)
		if err != nil || !ok || got.AlertID != c.alert.AlertID || got.Outcome != dispatch.OutcomeNoResponse || !got.Actionable || got.Assigned {
			t.Fatalf("lapsed alert, role open: %+v %v %v", got, ok, err)
		}
		if res, err := r.intake.AcceptAlert(ctx, got.AlertID, c.who); err != nil || res.Result != dispatch.Accepted {
			t.Fatalf("late accept: %+v %v", res, err)
		}
	}
	// The VHT role is taken: VHT 2's lapsed alert is shown (newest of the
	// hour) but is not actionable, and accepting it is refused.
	got, ok, err := r.intake.MenuAlert(ctx, key(9), v2)
	if err != nil || !ok || got.AlertID != a2.AlertID || got.Actionable {
		t.Fatalf("lapsed alert, role taken: %+v %v %v", got, ok, err)
	}
	if res, err := r.intake.AcceptAlert(ctx, a2.AlertID, v2); err != nil || res.Result != dispatch.AlreadyTaken {
		t.Fatalf("accept with the role taken: %+v %v", res, err)
	}
	// A pending alert on another incident comes before a lapsed actionable one.
	v3 := r.responder(t, responder.RoleVHT)
	other := dispatchedIncident(t, r.intake).IncidentID
	lapsed := r.issue(t, other, v3, responder.RoleVHT)
	if ok, err := r.dispatcher.CloseAlert(ctx, lapsed.AlertID, dispatch.OutcomeNoResponse); err != nil || !ok {
		t.Fatalf("lapse: %v %v", ok, err)
	}
	third := dispatchedIncident(t, r.intake).IncidentID
	fresh := r.issue(t, third, v3, responder.RoleVHT)
	if got, _, _ := r.intake.MenuAlert(ctx, key(10), v3); got.AlertID != fresh.AlertID || got.Actionable {
		t.Fatalf("pending alert not preferred: %+v", got)
	}
	r.noDrift(t)
}

// menuRig is the responder menu on the real store, for a transporter who has been
// alerted to the rig's incident.
type menuRig struct {
	*dispatchRig
	menu        *respond.Service
	copy        config.Responder
	transporter uuid.UUID
}

func newMenuRig(t *testing.T) menuRig {
	t.Helper()
	r := newDispatchRig(t)
	b, err := config.Load(os.DirFS("../../../../config"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../../config/gated/gazetteer.yaml")
	if err != nil {
		t.Fatal(err)
	}
	g, err := location.ParseFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	menu, err := respond.New(respond.Config{Store: r.intake, Keys: r.ids, Copy: b.Responder, Tool1: b.Tool1, Gazetteer: g, ScreenLimit: 160,
		MinPerZone: b.Field.MinPerZone(), Tool2: b.Tool2})
	if err != nil {
		t.Fatal(err)
	}
	tr := r.responder(t, responder.RoleTransporter)
	r.issue(t, r.incident, tr, responder.RoleTransporter)
	return menuRig{r, menu, b.Responder, tr}
}

func (r menuRig) press(t *testing.T, session, text string) intake.Screen {
	t.Helper()
	sc, err := r.menu.Menu(t.Context(), r.transporter, intake.USSDRequest{Provider: "at", SessionID: session, Text: text})
	if err != nil {
		t.Fatalf("%s, %q: %v", session, text, err)
	}
	return sc
}

// events are the types of what responders did and what was escalated, in order.
func (r menuRig) events(t *testing.T) (out []string) {
	t.Helper()
	rows, err := r.c.Owner(t, pg.StoreOperational).Query(t.Context(), `SELECT type FROM op.incident_events WHERE incident_id = $1
		AND (type LIKE 'responder.%' OR type = 'incident.escalated') ORDER BY seq`, r.incident)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var typ string
		if err := rows.Scan(&typ); err != nil {
			t.Fatal(err)
		}
		out = append(out, typ)
	}
	return out
}

// A telephone network may send a callback more than once. On the real store,
// from the acceptance to the health centre: each key press is recorded once,
// each of its callbacks gets the same screen, and the responder is released
// only by their own last status (0057).
func TestARepeatedMenuCallbackChangesNothing(t *testing.T) {
	r := newMenuRig(t)
	want := r.events(t)
	for _, step := range []struct{ session, text, event string }{
		{"accept", "1", "responder.accepted"},
		{"arrived", "1*1", "responder.arrived"},
		{"unsafe", "1*3", "incident.escalated"},
		{"unsafe again", "1*3", "incident.escalated"},
		{"departed", "1*1", "responder.departed"},
		{"at the facility", "1*1", "responder.at_facility"},
	} {
		first := r.press(t, step.session, step.text)
		for i := range 2 {
			if sc := r.press(t, step.session, step.text); !sc.End || sc != first {
				t.Errorf("%s, callback %d answered %q, the first one %q", step.session, i+2, sc.Text, first.Text)
			}
		}
		want = append(want, step.event)
		if got := r.events(t); !slices.Equal(got, want) {
			t.Fatalf("after %s: events %v, want %v", step.session, got, want)
		}
		// Each report of a problem rings a coordinator, who has answered the one before.
		rewind(t, r.dispatchRig)
		calls, err := r.ivr.ClaimCoordinatorCalls(t.Context(), 2*time.Minute, 10)
		if err != nil || (len(calls) == 1) != (step.event == "incident.escalated") {
			t.Fatalf("after %s: calls to a coordinator %+v, %v", step.session, calls, err)
		}
		for _, c := range calls {
			if err := r.ivr.AcknowledgeCoordinatorCall(t.Context(), r.incident, c.Seq); err != nil {
				t.Fatal(err)
			}
		}
	}
	r.noDrift(t)
}

// The arrival is being stored while the second session draws its screen, which
// cannot show it yet. "Arrived" on that screen is the same arrival (0057).
func TestAScreenDoesNotCountWhatItCouldNotSee(t *testing.T) {
	r := newMenuRig(t)
	r.press(t, "accept", "1")
	want := append(r.events(t), "responder.arrived")
	before := r.press(t, "one", "1")
	tx, err := r.c.Owner(t, pg.StoreOperational).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "SELECT op.record_field_status($1, $2, 'arrived', '', 'ussd:one:status')", r.incident, r.transporter); err != nil {
		t.Fatal(err)
	}
	if during := r.press(t, "two", "1"); during != before {
		t.Fatalf("the screens are %q and %q", before.Text, during.Text)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if sc := r.press(t, "two", "1*1"); !sc.End {
			t.Errorf("answered %q", sc.Text)
		}
	}
	if got := r.events(t); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	if _, err := r.console.ConsoleCloseIncident(t.Context(), r.incident, "coordinator_closed", uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	if r.press(t, "two", "1*1"); !slices.Equal(r.events(t), want) {
		t.Fatalf("a callback that is repeated after the closure recorded %v", r.events(t))
	}
	r.noDrift(t)
}

// Two sessions of one responder show the same next step, and both send it. That
// is one step, also when the network repeats each of them (0057).
func TestAKeyMeansWhatTheScreenOfItsSessionSaid(t *testing.T) {
	r := newMenuRig(t)
	accepted := r.press(t, "accept", "1")
	want := r.events(t)
	for _, event := range []string{"responder.arrived", "responder.departed", "responder.at_facility"} {
		one, two := event+" one", event+" two"
		if a, b := r.press(t, one, "1"), r.press(t, two, "1"); a != b || a.End {
			t.Fatalf("%s: the screens are %q and %q", event, a.Text, b.Text)
		}
		first := r.press(t, one, "1*1")
		for _, session := range []string{two, two, one} {
			if sc := r.press(t, session, "1*1"); !sc.End || sc != first {
				t.Errorf("%s answered %q, the first one %q", session, sc.Text, first.Text)
			}
		}
		if again := r.press(t, "accept", "1"); again != accepted {
			t.Errorf("after %s, the acceptance is answered %q, and first %q", event, again.Text, accepted.Text)
		}
		want = append(want, event)
		if got := r.events(t); !slices.Equal(got, want) {
			t.Fatalf("events %v, want %v", got, want)
		}
	}
	// What a coordinator does is live, so the case is not offered again.
	if _, err := r.console.ConsoleCloseIncident(t.Context(), r.incident, "coordinator_closed", uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	noLonger := intake.Screen{Text: r.copy.Text("no_longer_needed", ""), End: true}
	if sc := r.press(t, "accept", "1"); sc != noLonger || !slices.Equal(r.events(t), want) {
		t.Errorf("after the closure, the acceptance is answered %q, with the events %v", sc.Text, r.events(t))
	}
	r.noDrift(t)
}
