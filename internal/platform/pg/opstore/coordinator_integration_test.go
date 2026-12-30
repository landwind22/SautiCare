//go:build integration

package opstore_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// rewind makes every coordinator call due again (the retry interval passed).
func rewind(t *testing.T, r *dispatchRig) {
	t.Helper()
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(context.Background(),
		"UPDATE op.coordinator_calls SET last_call_at = last_call_at - interval '3 minutes'"); err != nil {
		t.Fatal(err)
	}
}

// F-06: one claim announces every reason not yet acknowledged, with its
// role, so an acknowledgement never covers a reason nobody heard; the
// claim's seq is the newest of them.
func TestClaimAnnouncesEveryUnacknowledgedReason(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"triage_rule_error"}`, "")
	b := appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"no_eligible_responder","role":"vht"}`, "")
	calls, err := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	if err != nil || len(calls) != 1 {
		t.Fatalf("calls %+v %v", calls, err)
	}
	c := calls[0]
	if !slices.Equal(c.Reasons, []string{"triage_rule_error", "no_eligible_responder"}) || !slices.Equal(c.Roles, []string{"", "vht"}) ||
		c.Seq != b.Event.Seq || c.Severity == "" || c.Reference == "" {
		t.Fatalf("claim %+v, want both reasons and seq %d", c, b.Event.Seq)
	}
	if err := r.ivr.AcknowledgeCoordinatorCall(ctx, r.incident, c.Seq); err != nil {
		t.Fatal(err)
	}
	rewind(t, r)
	if after, _ := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10); len(after) != 0 {
		t.Fatalf("rung after the acknowledgement: %+v", after)
	}
}

// A reason recorded after the claim was not heard in that call: the call's
// acknowledgement does not cover it, and it rings again.
func TestAReasonAfterTheClaimRingsAgain(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"triage_rule_error"}`, "")
	calls, err := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	if err != nil || len(calls) != 1 {
		t.Fatalf("calls %+v %v", calls, err)
	}
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"dispatch_stalled"}`, "")
	if err := r.ivr.AcknowledgeCoordinatorCall(ctx, r.incident, calls[0].Seq); err != nil {
		t.Fatal(err)
	}
	again, err := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	if err != nil || len(again) != 1 || !slices.Equal(again[0].Reasons, []string{"dispatch_stalled"}) {
		t.Fatalf("the later reason: %+v %v", again, err)
	}
}

// The dead-man signal (F-01; ADR-0029 rule 8, tier 3): intake-gw, as
// op_intake, reads how many open incidents hold an unacknowledged
// escalation and the age of the oldest, on the database's clock.
func TestOldestUnacknowledgedEscalationGauge(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	owner := r.c.Owner(t, pg.StoreOperational)
	if secs, n, err := r.intake.OldestUnacknowledgedEscalation(ctx); err != nil || n != 0 || secs != 0 {
		t.Fatalf("none: %v %d %v", secs, n, err)
	}
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"triage_rule_error"}`, "")
	if _, err := pgtest.Rewrite(ctx, owner, `UPDATE op.incident_events SET recorded_at = recorded_at - interval '5 minutes'
		WHERE incident_id = $1 AND type = 'incident.escalated'`, r.incident); err != nil {
		t.Fatal(err)
	}
	secs, n, err := r.intake.OldestUnacknowledgedEscalation(ctx)
	if err != nil || n != 1 || secs < 300 || secs > 400 {
		t.Fatalf("one five minutes old: %v %d %v", secs, n, err)
	}
	calls, _ := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	if len(calls) != 1 {
		t.Fatalf("calls %+v", calls)
	}
	if err := r.ivr.AcknowledgeCoordinatorCall(ctx, r.incident, calls[0].Seq); err != nil {
		t.Fatal(err)
	}
	if secs, n, err := r.intake.OldestUnacknowledgedEscalation(ctx); err != nil || n != 0 || secs != 0 {
		t.Fatalf("acknowledged: %v %d %v", secs, n, err)
	}
}

// ADR-0073: how long the coordinator line has owed a ring, on the database's
// clock, so that a new leader knows it too.
func TestHowLongTheCoordinatorLineOwesARing(t *testing.T) {
	r := newDispatchRig(t)
	ctx := t.Context()
	owner := r.c.Owner(t, pg.StoreOperational)
	waits := func(when string, least, most time.Duration) {
		t.Helper()
		if d, err := r.ivr.CoordinatorCallWaits(ctx, 2*time.Minute); err != nil || d < least || d > most {
			t.Errorf("%s: %v, %v, want %v to %v", when, d, err, least, most)
		}
	}
	waits("nothing is due", 0, 0)
	fiveMinutesAgo := func(reason string) {
		t.Helper()
		appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"`+reason+`"}`, "")
		if _, err := pgtest.Rewrite(ctx, owner, `UPDATE op.incident_events SET recorded_at = recorded_at - interval '5 minutes'
			WHERE incident_id = $1 AND type = 'incident.escalated' AND payload ->> 'reason' = $2`, r.incident, reason); err != nil {
			t.Fatal(err)
		}
	}
	fiveMinutesAgo("red_report")
	waits("never rung", 5*time.Minute, 6*time.Minute)
	other := dispatchedIncident(t, r.intake).IncidentID
	appendEv(t, r.intake, other, incident.EvEscalated, `{"reason":"red_report"}`, "")
	waits("another case waits, but not as long", 5*time.Minute, 6*time.Minute)
	appendEv(t, r.intake, other, incident.EvClosed, `{}`, "")
	calls, err := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	if err != nil || len(calls) != 1 {
		t.Fatalf("calls %+v %v", calls, err)
	}
	waits("just rung", 0, 0)
	rewind(t, r) // three minutes
	waits("a minute after the next ring was due", time.Minute, 2*time.Minute)
	if err := r.ivr.AcknowledgeCoordinatorCall(ctx, r.incident, calls[0].Seq); err != nil {
		t.Fatal(err)
	}
	waits("acknowledged", 0, 0)
	fiveMinutesAgo("dispatch_stalled")
	waits("another escalation", time.Minute, 6*time.Minute)
	appendEv(t, r.intake, r.incident, incident.EvClosed, `{}`, "")
	waits("closed", 0, 0)
}

// F-06: a merge reads, in its transaction, whether the absorbed call holds
// an escalation no coordinator has acknowledged (op_intake and op_ivr).
func TestUnacknowledgedEscalations(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	if pairs, err := r.intake.UnacknowledgedEscalations(ctx, r.incident); err != nil || len(pairs) != 0 {
		t.Fatalf("none: %v %v", pairs, err)
	}
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"triage_rule_error"}`, "")
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"no_eligible_responder","role":"vht"}`, "")
	for _, s := range []*opstore.Store{r.intake, r.ivr} {
		if pairs, err := s.UnacknowledgedEscalations(ctx, r.incident); err != nil ||
			!slices.Equal(pairs, []intake.EscalationPair{{Reason: "triage_rule_error"}, {Reason: "no_eligible_responder", Role: "vht"}}) {
			t.Fatalf("unacknowledged: %v %v", pairs, err)
		}
	}
	calls, _ := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	if len(calls) != 1 {
		t.Fatalf("calls %+v", calls)
	}
	if err := r.ivr.AcknowledgeCoordinatorCall(ctx, r.incident, calls[0].Seq); err != nil {
		t.Fatal(err)
	}
	if pairs, err := r.intake.UnacknowledgedEscalations(ctx, r.incident); err != nil || len(pairs) != 0 {
		t.Fatalf("acknowledged: %v %v", pairs, err)
	}
}

// A reason recorded for two roles is two things to hear about (UX-3 speaks
// the role): the claim keeps one pair per (reason, role), each with its
// newest event, ordered by that event's seq.
func TestClaimReturnsEachRoleOfAReason(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"no_eligible_responder","role":"vht"}`, "")
	b := appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"no_eligible_responder","role":"transporter"}`, "")
	calls, err := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	if err != nil || len(calls) != 1 || !slices.Equal(calls[0].Reasons, []string{"no_eligible_responder", "no_eligible_responder"}) ||
		!slices.Equal(calls[0].Roles, []string{"vht", "transporter"}) || calls[0].Seq != b.Event.Seq {
		t.Fatalf("claim %+v %v", calls, err)
	}
	// The vht pair again (another escalation for the role): still two pairs,
	// ordered by each pair's newest event.
	c := appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"role":"vht","reason":"no_eligible_responder"}`, "")
	rewind(t, r)
	calls, err = r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	if err != nil || len(calls) != 1 || !slices.Equal(calls[0].Roles, []string{"transporter", "vht"}) || calls[0].Seq != c.Event.Seq {
		t.Fatalf("claim %+v %v", calls, err)
	}
}

// The coordinator line, the console and sautictl put the same case first: the
// one that nobody has acknowledged for the longest, also when it was escalated
// again since.
func TestEveryQueueOfEscalationsHasTheSameOrder(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	second := dispatchedIncident(t, r.intake).IncidentID
	for i, id := range []uuid.UUID{r.incident, second, r.incident} {
		if e := appendEv(t, r.intake, id, incident.EvEscalated, `{"reason":"dispatch_suspended"`+strings.Repeat(" ", i)+`}`, ""); e.Duplicate {
			t.Fatal("the same event twice")
		}
	}
	first := func(line string, err error, refs ...incident.Reference) {
		t.Helper()
		var want incident.Reference
		if err := r.c.Owner(t, pg.StoreOperational).QueryRow(ctx, "SELECT reference FROM op.incidents WHERE id = $1", r.incident).Scan(&want); err != nil {
			t.Fatal(err)
		}
		if err != nil || len(refs) != 2 || refs[0] != want {
			t.Errorf("%s: %v (%v), want %s first of two", line, refs, err, want)
		}
	}
	listed, err := r.ro.OpenEscalations(ctx)
	var refs []incident.Reference
	for _, e := range listed {
		refs = append(refs, e.Reference)
	}
	first("sautictl", err, refs...)
	board, err := r.console.ConsoleBoardSnapshot(ctx, false, 10)
	refs = nil
	for _, e := range board.Escalations {
		refs = append(refs, e.Reference)
	}
	first("console", err, refs...)
	calls, err := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	refs = nil
	for _, c := range calls {
		refs = append(refs, c.Reference)
	}
	first("coordinator line", err, refs...)
}

// Task 1.2 amendment: the incident of a voice call, from its call ID (the
// IVR session's provider ID), as op_ivr; a USSD session with the same
// provider ID is not a voice call.
func TestIVRCallIncident(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	voice := openParams(t)
	voice.Channel, voice.ProviderSessionID = incident.ChannelIVR, "ch-ivr-1"
	o, err := r.intake.OpenIncident(ctx, voice)
	if err != nil {
		t.Fatal(err)
	}
	ussd := openParams(t)
	ussd.ProviderSessionID = "ch-ussd-1"
	if _, err := r.intake.OpenIncident(ctx, ussd); err != nil {
		t.Fatal(err)
	}
	if id, ok, err := r.ivr.IVRCallIncident(ctx, "ch-ivr-1"); err != nil || !ok || id != o.IncidentID {
		t.Fatalf("voice call: %v %v %v", id, ok, err)
	}
	if _, ok, err := r.ivr.IVRCallIncident(ctx, "ch-ussd-1"); err != nil || ok {
		t.Fatalf("a USSD session taken for a voice call: %v %v", ok, err)
	}
	// Merged into another incident, the call resolves to its survivor, the
	// incident that takes escalations (PR #14 review).
	appendEv(t, r.intake, o.IncidentID, incident.EvClassified, `{"severity":"red"}`, "tool1-test+sha256:000000000000")
	appendEv(t, r.intake, o.IncidentID, incident.EvDispatchReady, `{"zone":{"col":902,"row":84},"location_quality":"landmark"}`, "")
	absorb(t, r.intake, incident.Opened{IncidentID: r.incident}, o)
	if id, ok, err := r.ivr.IVRCallIncident(ctx, "ch-ivr-1"); err != nil || !ok || id != r.incident {
		t.Fatalf("merged voice call: %v %v %v, want the survivor %s", id, ok, err, r.incident)
	}
}

// Two calls about one incident overlap: a new leader found the older one. Its
// acknowledgement, the first or once more, ends the rings about what it
// announced. The newer escalation keeps its rings, so the backup line is rung
// when it should be, and the line is not rung again at once. The same holds when
// a coordinator acknowledges the older one on the console.
func TestALateAcknowledgementLeavesTheNewerRingsAlone(t *testing.T) {
	staff := uuid.NewV7()
	for how, acknowledge := range map[string]func(*dispatchRig, int64) error{
		"by telephone": func(r *dispatchRig, seq int64) error {
			return r.ivr.AcknowledgeCoordinatorCall(context.Background(), r.incident, seq)
		},
		"on the console": func(r *dispatchRig, seq int64) error {
			return r.console.ConsoleAcknowledgeEscalation(context.Background(), r.incident, seq, staff)
		},
	} {
		t.Run(how, func(t *testing.T) { lateAcknowledgement(t, acknowledge) })
	}
}

func lateAcknowledgement(t *testing.T, acknowledge func(*dispatchRig, int64) error) {
	t.Helper()
	r := newDispatchRig(t)
	ctx := context.Background()
	claim := func() opstoreCall {
		t.Helper()
		calls, err := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
		if err != nil || len(calls) > 1 {
			t.Fatalf("calls %+v %v", calls, err)
		}
		if len(calls) == 0 {
			return opstoreCall{}
		}
		return opstoreCall{calls[0].Seq, calls[0].Calls}
	}
	known := func(seq int64) bool {
		t.Helper()
		ok, err := r.ivr.EscalationAcknowledged(ctx, r.incident, seq)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"triage_rule_error"}`, "")
	if known(1) {
		t.Fatal("acknowledged before anybody was rung")
	}
	older := claim()
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"dispatch_stalled"}`, "")
	rewind(t, r)
	newer := claim()
	if older.calls != 1 || newer.calls != 2 || newer.seq <= older.seq {
		t.Fatalf("claimed %+v, then %+v", older, newer)
	}
	for range 2 {
		if err := acknowledge(r, older.seq); err != nil {
			t.Fatal(err)
		}
		if got := claim(); got != (opstoreCall{}) {
			t.Fatalf("rung again at once: %+v", got)
		}
	}
	if !known(older.seq) || known(newer.seq) {
		t.Fatalf("known: the older %v, the newer %v", known(older.seq), known(newer.seq))
	}
	rewind(t, r)
	if got := claim(); got != (opstoreCall{newer.seq, 3}) {
		t.Fatalf("the newer escalation rings as %+v, want its third call", got)
	}
	if err := acknowledge(r, newer.seq); err != nil {
		t.Fatal(err)
	}
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"no_eligible_responder","role":"vht"}`, "")
	if got := claim(); got.calls != 1 {
		t.Fatalf("after an acknowledgement of all, the next rings as %+v, want its first call at once", got)
	}
}

type opstoreCall struct {
	seq   int64
	calls int
}
