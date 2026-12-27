//go:build integration

package opstore_test

import (
	"cmp"
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
	"sautihealth.com/sauti/internal/responder"
)

// Scenario 9's ladder at the store: an alert still pending 20 s after it
// was sent is due a voice call — once (the voice attempt is claimed by
// ivr-controller through the same function), never while dispatch is
// suspended; the answered call finds its alert by the attempt.
func TestDueVoiceAlerts(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	vht := r.responder(t, responder.RoleVHT)
	a := r.issue(t, r.incident, vht, responder.RoleVHT)
	if due, err := r.ivr.DueVoiceAlerts(ctx, 20*time.Second, 10); err != nil || len(due) != 0 {
		t.Fatalf("due before 20 s: %v %v", due, err)
	}
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(ctx, "UPDATE op.alerts SET sent_at = sent_at - interval '25 seconds' WHERE id = $1", a.AlertID); err != nil {
		t.Fatal(err)
	}
	due, err := r.ivr.DueVoiceAlerts(ctx, 20*time.Second, 10)
	if err != nil || len(due) != 1 || due[0].AlertID != a.AlertID || due[0].ResponderID != vht {
		t.Fatalf("due %v %v", due, err)
	}
	if _, err := r.console.SuspendDispatch(ctx, "coordinator_decision", uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	if due, _ := r.ivr.DueVoiceAlerts(ctx, 20*time.Second, 10); len(due) != 0 {
		t.Fatalf("due while suspended: %v", due)
	}
	if _, err := r.console.ResumeDispatch(ctx, "reviewed", uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	att, fresh, err := r.ivr.BeginAttempt(ctx, a.AlertID, dispatch.PurposeAlert, dispatch.ChannelVoice)
	if err != nil || !fresh {
		t.Fatalf("voice attempt: %v %v", fresh, err)
	}
	if due, _ := r.ivr.DueVoiceAlerts(ctx, 20*time.Second, 10); len(due) != 0 {
		t.Fatalf("due after the voice attempt: %v", due)
	}
	got, err := r.ivr.VoiceAttemptAnswered(ctx, att)
	if err != nil || got.AlertID != a.AlertID || got.ResponderID != vht || got.Facts.Reference == "" || got.Settled != "" {
		t.Fatalf("answered attempt %+v %v", got, err)
	}
	if c, err := r.ivr.ResponderPhone(ctx, vht); err != nil || len(c.Sealed.Ciphertext) == 0 || c.AAD.RowID != vht.String() {
		t.Fatalf("responder phone for the call: %+v %v", c, err)
	}
	if ok, err := r.ivr.FinishAttempt(ctx, att, "sent", "out-1"); err != nil || !ok {
		t.Fatalf("finish %v %v", ok, err)
	}
}

// Review I1 (review focus 4): a responder who switches off, or whose gate
// lapses, after the SMS went out is not rung at 20 s — the alert is not due
// and no attempt can be claimed for it — while a stand-down still goes out.
func TestNoVoiceAlertOnceTheResponderIsNoLongerEligible(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	owner := r.c.Owner(t, pg.StoreOperational)
	age := func(id uuid.UUID) {
		t.Helper()
		if _, err := owner.Exec(ctx, "UPDATE op.alerts SET sent_at = sent_at - interval '25 seconds' WHERE id = $1", id); err != nil {
			t.Fatal(err)
		}
	}
	off := r.responder(t, responder.RoleVHT)
	a := r.issue(t, r.incident, off, responder.RoleVHT)
	age(a.AlertID)
	if _, err := r.intake.SetAvailability(ctx, off, false, "ussd"); err != nil {
		t.Fatal(err)
	}
	if due, _ := r.ivr.DueVoiceAlerts(ctx, 20*time.Second, 10); len(due) != 0 {
		t.Fatalf("due after switching off: %v", due)
	}
	if _, fresh, err := r.ivr.BeginAttempt(ctx, a.AlertID, dispatch.PurposeAlert, dispatch.ChannelVoice); err != nil || fresh {
		t.Fatalf("voice attempt claimed for a responder off duty: %v %v", fresh, err)
	}
	if _, fresh, err := r.dispatcher.BeginAttempt(ctx, a.AlertID, dispatch.PurposeStandDown, dispatch.ChannelSMS); err != nil || !fresh {
		t.Fatalf("stand-down refused: %v %v", fresh, err)
	}

	lapsed := r.responder(t, responder.RoleTransporter)
	b := r.issue(t, r.incident, lapsed, responder.RoleTransporter)
	age(b.AlertID)
	if _, err := owner.Exec(ctx, "UPDATE op.responders SET insured_until = now() - interval '1 minute' WHERE id = $1", lapsed); err != nil {
		t.Fatal(err)
	}
	if due, _ := r.ivr.DueVoiceAlerts(ctx, 20*time.Second, 10); len(due) != 0 {
		t.Fatalf("due after the insurance lapsed: %v", due)
	}
	if _, fresh, err := r.ivr.BeginAttempt(ctx, b.AlertID, dispatch.PurposeAlert, dispatch.ChannelVoice); err != nil || fresh {
		t.Fatalf("voice attempt claimed after a gate lapsed: %v %v", fresh, err)
	}
}

// voiceAttempt alerts a new responder about a new incident and claims the
// voice call.
func (r *dispatchRig) voiceAttempt(t *testing.T, role responder.Role) (dispatch.Issued, uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
	inc, who := dispatchedIncident(t, r.intake).IncidentID, r.responder(t, role)
	a := r.issue(t, inc, who, role)
	att, fresh, err := r.ivr.BeginAttempt(t.Context(), a.AlertID, dispatch.PurposeAlert, dispatch.ChannelVoice)
	if err != nil || !fresh {
		t.Fatalf("voice attempt: %v %v", fresh, err)
	}
	return a, inc, who, att
}

// F-24 (0053): an answered voice call knows the answer its alert already has.
// Only an alert that an acceptance would still count for is live: a pending
// one, or a lapsed one whose role is open (F-26).
func TestAnAnsweredVoiceCallKnowsTheAnswerItsAlertHas(t *testing.T) {
	r := newDispatchRig(t)
	ctx := t.Context()
	owner := r.c.Owner(t, pg.StoreOperational)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	accept := func(alert, who uuid.UUID) {
		t.Helper()
		out, err := r.intake.AcceptAlert(ctx, alert, who)
		if err != nil || out.Result != dispatch.Accepted {
			t.Fatalf("accept %+v %v", out, err)
		}
	}
	settle := func(alert uuid.UUID, outcome string) {
		t.Helper()
		_, err := r.dispatcher.CloseAlert(ctx, alert, outcome)
		must(err)
	}
	another := func(inc uuid.UUID) { // another transporter takes the role
		t.Helper()
		who := r.responder(t, responder.RoleTransporter)
		accept(r.issue(t, inc, who, responder.RoleTransporter).AlertID, who)
	}
	for name, tc := range map[string]struct {
		before func(alert, inc, who uuid.UUID)
		want   dispatch.AcceptResult
	}{
		"pending":          {func(_, _, _ uuid.UUID) {}, ""},
		"lapsed":           {func(alert, _, _ uuid.UUID) { settle(alert, dispatch.OutcomeNoResponse) }, ""},
		"accepted by USSD": {func(alert, _, who uuid.UUID) { accept(alert, who) }, dispatch.Accepted},
		"declined by USSD": {func(alert, _, who uuid.UUID) {
			_, err := r.intake.DeclineAlert(ctx, alert, who, "")
			must(err)
		}, dispatch.AlreadyDeclined},
		"stood down":                {func(alert, _, _ uuid.UUID) { settle(alert, dispatch.OutcomeStoodDown) }, dispatch.NoLongerNeeded},
		"taken, not yet stood down": {func(_, inc, _ uuid.UUID) { another(inc) }, dispatch.AlreadyTaken},
		"taken and stood down": {func(alert, inc, _ uuid.UUID) {
			another(inc)
			settle(alert, dispatch.OutcomeStoodDown)
		}, dispatch.AlreadyTaken},
		"lapsed, then taken": {func(alert, inc, _ uuid.UUID) {
			settle(alert, dispatch.OutcomeNoResponse)
			another(inc)
		}, dispatch.AlreadyTaken},
		"accepted, then released": {func(alert, _, who uuid.UUID) {
			accept(alert, who)
			_, err := owner.Exec(ctx, "UPDATE op.assignments SET released_at = now() WHERE alert_id = $1", alert)
			must(err)
		}, dispatch.NoLongerNeeded},
		"incident closed": {func(_, inc, _ uuid.UUID) {
			_, err := owner.Exec(ctx, "UPDATE op.incidents SET state = 'closed' WHERE id = $1", inc)
			must(err)
		}, dispatch.NoLongerNeeded},
	} {
		a, inc, who, att := r.voiceAttempt(t, responder.RoleTransporter)
		tc.before(a.AlertID, inc, who)
		got, err := r.ivr.VoiceAttemptAnswered(ctx, att)
		if err != nil || got.Settled != tc.want || got.AlertID != a.AlertID || got.IncidentID != inc || got.ResponderID != who {
			t.Errorf("%s: settled %q %v, want %q", name, got.Settled, err, tc.want)
		}
		// Key 1 gets the same answer as the call began with.
		if out, err := r.ivr.AcceptAlert(ctx, a.AlertID, who); err != nil || out.Result != cmp.Or(tc.want, dispatch.Accepted) {
			t.Errorf("%s: key 1 gets %q %v, want %q", name, out.Result, err, cmp.Or(tc.want, dispatch.Accepted))
		}
	}
}

// The responder is on the line while something holds the attempt's row. They hear
// the alert all the same.
func TestAnAnsweredCallDoesNotWaitForItsRecord(t *testing.T) {
	r := newDispatchRig(t)
	ctx := t.Context()
	a, _, _, att := r.voiceAttempt(t, responder.RoleVHT)
	tx, err := r.c.Owner(t, pg.StoreOperational).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT 1 FROM op.alert_attempts WHERE id = $1 FOR UPDATE", att); err != nil {
		t.Fatal(err)
	}
	op, cancel := context.WithTimeout(ctx, 3*time.Second) // what the call allows (opTimeout)
	defer cancel()
	if got, err := r.ivr.VoiceAttemptAnswered(op, att); err != nil || got.AlertID != a.AlertID {
		t.Fatalf("%+v %v", got, err)
	}
}

// F-24 (0053): a decline stands. An acceptance of the same alert afterwards
// changes nothing: no assignment, no event, and the reason stays.
func TestADeclinedAlertCannotBeAccepted(t *testing.T) {
	r := newDispatchRig(t)
	ctx := t.Context()
	owner := r.c.Owner(t, pg.StoreOperational)
	who := r.responder(t, responder.RoleTransporter)
	a := r.issue(t, r.incident, who, responder.RoleTransporter)
	if out, err := r.intake.DeclineAlert(ctx, a.AlertID, who, "bike_or_fuel"); err != nil || out != dispatch.OutcomeDeclined {
		t.Fatalf("decline %q %v", out, err)
	}
	if out, err := r.ivr.AcceptAlert(ctx, a.AlertID, who); err != nil || out.Result != dispatch.AlreadyDeclined {
		t.Fatalf("accept after the decline: %+v %v", out, err)
	}
	var outcome, reason string
	var assigned, accepted int
	if err := owner.QueryRow(ctx, `SELECT outcome, decline_reason, (SELECT count(*) FROM op.assignments s WHERE s.incident_id = a.incident_id),
		(SELECT count(*) FROM op.incident_events e WHERE e.incident_id = a.incident_id AND e.type = $2) FROM op.alerts a WHERE a.id = $1`,
		a.AlertID, incident.EvAccepted).Scan(&outcome, &reason, &assigned, &accepted); err != nil {
		t.Fatal(err)
	}
	if outcome != dispatch.OutcomeDeclined || reason != "bike_or_fuel" || assigned != 0 || accepted != 0 {
		t.Fatalf("outcome %s reason %s assignments %d acceptances %d", outcome, reason, assigned, accepted)
	}
	r.noDrift(t)
}

// F-30 (0053): people can tell an answered voice alert from one that only
// rang. The first answer counts, and an SMS is never "answered".
func TestAnAnsweredVoiceAlertIsRecordedOnce(t *testing.T) {
	r := newDispatchRig(t)
	ctx := t.Context()
	a, _, _, att := r.voiceAttempt(t, responder.RoleVHT)
	people := pgtest.Connect(t, r.c.DSN(pg.StoreOperational, "op_readonly")) // the runbook's role
	answered := func(attempt uuid.UUID) *time.Time {
		t.Helper()
		var at *time.Time
		if err := people.QueryRow(ctx, "SELECT answered_at FROM op.alert_attempts WHERE id = $1", attempt).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	if at := answered(att); at != nil {
		t.Fatalf("a call only placed counts as answered at %v", at)
	}
	if _, err := r.ivr.VoiceAttemptAnswered(ctx, att); err != nil {
		t.Fatal(err)
	}
	first := answered(att)
	if _, err := r.ivr.VoiceAttemptAnswered(ctx, att); err != nil {
		t.Fatal(err)
	}
	if again := answered(att); first == nil || again == nil || !again.Equal(*first) {
		t.Fatalf("answered at %v, then %v", first, again)
	}
	sms, _, err := r.dispatcher.BeginAttempt(ctx, a.AlertID, dispatch.PurposeAlert, dispatch.ChannelSMS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ivr.VoiceAttemptAnswered(ctx, sms); !errors.Is(err, incident.ErrNotFound) || answered(sms) != nil {
		t.Fatalf("an SMS was answered: %v", err)
	}
}
