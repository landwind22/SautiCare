//go:build integration

package opstore_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// ADR-0068: a second emergency near a first one, whose patient has already
// left for care, is dispatched. While the first patient still waits (somebody
// has accepted, or is on the scene), the call is a repeat and joins it.
func TestACallNeverJoinsACaseAlreadyOnItsWayToCare(t *testing.T) {
	for state, joins := range map[incident.State]bool{
		incident.StateDispatching: true, incident.StateAssigned: true, incident.StateOnScene: true,
		incident.StateTransporting: false, incident.StateAtFacility: false,
	} {
		t.Run(string(state), func(t *testing.T) {
			r := newDispatchRig(t)
			first, second := triaged(t, r.intake, "trauma"), triaged(t, r.intake, "trauma")
			if out, err := dispatchOrMerge(r.intake, first, "trauma", 950); err != nil || out.Merged {
				t.Fatalf("first dispatch: %+v %v", out, err)
			}
			if _, err := r.c.Owner(t, pg.StoreOperational).Exec(context.Background(),
				"UPDATE op.incidents SET state = $2 WHERE id = $1", first.IncidentID, string(state)); err != nil {
				t.Fatal(err)
			}
			out, err := dispatchOrMerge(r.intake, second, "trauma", 950)
			if err != nil || out.Merged != joins {
				t.Fatalf("second call: %+v %v, want merged %v", out, err, joins)
			}
			p, err := r.intake.Projection(context.Background(), second.IncidentID)
			if want := map[bool]incident.State{true: incident.StateMerged, false: incident.StateDispatching}[joins]; err != nil || p.State != want {
				t.Fatalf("second call is %s, want %s (%v)", p.State, want, err)
			}
		})
	}
}

// ADR-0068: the worker still owes work after one role has accepted, so an
// overdue wake is a stall then too. Once the patient has left, or the case is
// over, it is not.
func TestTheWatchdogStillWatchesAfterOneAcceptance(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	owner := r.c.Owner(t, pg.StoreOperational)
	if _, err := owner.Exec(ctx, `INSERT INTO op.dispatch_timers (incident_id, due_at) VALUES ($1, clock_timestamp() - interval '3 minutes')
		ON CONFLICT (incident_id) DO UPDATE SET due_at = excluded.due_at, lease_until = NULL`, r.incident); err != nil {
		t.Fatal(err)
	}
	for state, stalled := range map[incident.State]bool{
		incident.StateDispatching: true, incident.StateAssigned: true, incident.StateOnScene: true,
		incident.StateTransporting: false, incident.StateAtFacility: false, incident.StateClosed: false,
	} {
		if _, err := owner.Exec(ctx, "UPDATE op.incidents SET state = $2 WHERE id = $1", r.incident, string(state)); err != nil {
			t.Fatal(err)
		}
		got, err := r.intake.ListOverdueDispatch(ctx, intake.DispatchWatchdogAfter, intake.Overdue{}, 500)
		if err != nil || (len(got) == 1) != stalled {
			t.Errorf("%s: overdue %+v %v, want listed %v", state, got, err, stalled)
		}
	}
}

// ADR-0068: the coordinator line rings about the most dangerous case first. A
// call that stopped before it had a severity comes after every red case,
// unless its caller reported a danger sign. The three lists agree.
func TestTheMostDangerousCaseIsRungFirst(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	owner := r.c.Owner(t, pg.StoreOperational)
	if _, err := pgtest.Rewrite(ctx, owner, "DELETE FROM op.incident_events WHERE type = 'incident.escalated'"); err != nil {
		t.Fatal(err)
	}
	// Recorded oldest first, in the reverse of the order they must ring in.
	cases := []struct{ name, severity, danger string }{
		{"green", "green", "no"}, {"yellow", "yellow", "no"}, {"unknown", "", ""}, {"danger, not rated", "", "yes"}, {"red", "red", "yes"},
	}
	want := make([]uuid.UUID, len(cases))
	for i, c := range cases {
		o, err := r.intake.OpenIncident(ctx, openParams(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(ctx, "UPDATE op.incidents SET severity = nullif($2, ''), danger = nullif($3, '') WHERE id = $1",
			o.IncidentID, c.severity, c.danger); err != nil {
			t.Fatal(err)
		}
		appendEv(t, r.intake, o.IncidentID, incident.EvEscalated, `{"reason":"dispatch_error"}`, "")
		want[len(cases)-1-i] = o.IncidentID
	}
	// Red and a reported danger sign rank alike, so the older of the two is
	// first: the danger sign was recorded before the red case.
	want[0], want[1] = want[1], want[0]
	calls, err := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}
	got := []uuid.UUID{}
	refs := []string{}
	for _, c := range calls {
		got, refs = append(got, c.IncidentID), append(refs, string(c.Reference))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("rung in the order %v, want %v", got, want)
	}
	open, err := r.ro.OpenEscalations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	listed := []string{}
	for _, e := range open {
		listed = append(listed, string(e.Reference))
	}
	if !slices.Equal(listed, refs) {
		t.Errorf("sautictl lists %v, the line rings %v", listed, refs)
	}
	board, err := r.console.ConsoleBoardSnapshot(ctx, false, 50)
	if err != nil {
		t.Fatal(err)
	}
	shown := []string{}
	for _, e := range board.Escalations {
		shown = append(shown, string(e.Reference))
	}
	if !slices.Equal(shown, refs) {
		t.Errorf("the console shows %v, the line rings %v", shown, refs)
	}
}

// ADR-0068: a case still open when dispatch is suspended a second time is told
// to a coordinator again, once for each suspension.
func TestEverySuspensionIsToldToACoordinator(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	staff := uuid.NewV7()
	key := incident.EscalationKey(dispatch.ReasonSuspended, "")
	owed := func() bool {
		t.Helper()
		snap, err := r.dispatcher.DispatchSnapshot(ctx, r.incident)
		if err != nil {
			t.Fatal(err)
		}
		return !slices.Contains(snap.Escalations, key)
	}
	for n := range 3 {
		if changed, err := r.console.SuspendDispatch(ctx, "coordinator_decision", staff); err != nil || !changed {
			t.Fatalf("suspension %d: %v %v", n+1, changed, err)
		}
		if !owed() {
			t.Fatalf("suspension %d: the planner believes a coordinator already knows", n+1)
		}
		for i, want := range []bool{true, false} {
			if changed, err := r.dispatcher.DispatchEscalate(ctx, r.incident, dispatch.ReasonSuspended, "", dispatchLogic); err != nil || changed != want {
				t.Fatalf("suspension %d, attempt %d: recorded=%v %v, want %v", n+1, i+1, changed, err, want)
			}
		}
		if owed() {
			t.Fatalf("suspension %d: still owed after it was recorded", n+1)
		}
		if changed, err := r.console.ResumeDispatch(ctx, "reviewed", staff); err != nil || !changed {
			t.Fatalf("resume %d: %v %v", n+1, changed, err)
		}
	}
}

// ADR-0068: a number that keeps reporting is counted, by the emergencies it
// opened, not by how often it dialled, and withheld numbers are nobody's.
func TestTheBusiestNumberIsCounted(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	owner := r.c.Owner(t, pg.StoreOperational)
	if _, err := owner.Exec(ctx, "UPDATE op.sessions SET started_at = clock_timestamp() - interval '2 hours'"); err != nil {
		t.Fatal(err)
	}
	count := func(want int) {
		t.Helper()
		if n, err := r.intake.MostReportsFromOneNumber(ctx, time.Hour); err != nil || n != want {
			t.Fatalf("the busiest number opened %d (%v), want %d", n, err, want)
		}
	}
	count(0)
	number := func(seed byte) crypto.MAC { return crypto.MAC{KeyID: "dev:k:2", Sum: bytes.Repeat([]byte{seed}, 32)} }
	open := func(mac crypto.MAC) incident.Opened {
		t.Helper()
		p := openParams(t)
		p.PhoneMAC = mac
		if len(mac.Sum) == 0 {
			p.Phone = crypto.Sealed{}
		}
		o, err := r.intake.OpenIncident(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	first := open(number(1))
	open(number(1))
	open(number(2))
	for range 4 {
		open(crypto.MAC{})
	}
	for _, call := range []string{"redial-1", "redial-2", "redial-3"} {
		if _, err := r.intake.ResumeSession(ctx, incident.ResumeParams{IncidentID: first.IncidentID, Channel: incident.ChannelIVR, SessionID: uuid.NewV7(),
			ProviderSessionID: call, IdemKey: "ivr:" + call + ":start", Phone: crypto.Sealed{KeyID: "dev:k:2", Ciphertext: []byte{1}}, PhoneMAC: number(1)}); err != nil {
			t.Fatal(err)
		}
	}
	count(2)
	// A report opened long ago and taken up again now is not a new one.
	if _, err := owner.Exec(ctx, "UPDATE op.incidents SET created_at = created_at - interval '2 hours' WHERE id = $1", first.IncidentID); err != nil {
		t.Fatal(err)
	}
	count(1)
	if n, err := r.intake.SessionCount(ctx, first.IncidentID); err != nil || n != 4 {
		t.Fatalf("sessions of the report: %d %v", n, err)
	}
	if n, err := r.ivr.SessionCount(ctx, first.IncidentID); err != nil || n != 4 { // the voice line reads it with its own role
		t.Fatalf("sessions of the report, as the voice line: %d %v", n, err)
	}
}

// ADR-0068: while one decision takes long, only a call that one case could
// concern as well waits. A call further away, of another category, or located only to its ward
// is dispatched meanwhile.
func TestOnlyCallsNearEachOtherTakeTurns(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	first, second := triaged(t, r.intake, "trauma"), triaged(t, r.intake, "trauma")
	far, other, ward := triaged(t, r.intake, "trauma"), triaged(t, r.intake, "breathing"), triaged(t, r.intake, "trauma")
	if out, err := dispatchOrMerge(r.intake, first, "trauma", 700); err != nil || out.Merged {
		t.Fatalf("%+v %v", out, err)
	}
	tx, err := r.c.Owner(t, pg.StoreOperational).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The second call's decision waits for the first case's row, and holds its locks.
	if _, err := tx.Exec(ctx, "SELECT FROM op.incidents WHERE id = $1 FOR UPDATE", first.IncidentID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		out intake.DispatchOutcome
		err error
	}
	slow := make(chan result, 1)
	go func() { out, err := dispatchOrMerge(r.intake, second, "trauma", 700); slow <- result{out, err} }()
	select {
	case got := <-slow:
		t.Fatalf("the second call did not wait: %+v", got)
	case <-time.After(300 * time.Millisecond):
	}
	for name, dispatch := range map[string]func() (intake.DispatchOutcome, error){
		"three zones away": func() (intake.DispatchOutcome, error) {
			return dispatchOrMerge(r.intake, far, "trauma", 703)
		},
		"another category": func() (intake.DispatchOutcome, error) {
			return dispatchOrMerge(r.intake, other, "breathing", 700)
		},
		"only its ward": func() (intake.DispatchOutcome, error) {
			return r.intake.DispatchOrMerge(ctx, intake.DispatchRequest{IncidentID: ward.IncidentID, Payload: json.RawMessage(`{"zone":{"col":700,"row":84},"location_quality":"ward"}`),
				IdemKey: "dr:" + ward.IncidentID.String(), Category: "trauma", Severity: incident.SevRed, LocationQuality: incident.QualityWard,
				Zone: incident.Zone{Col: 700, Row: 84}, T1: ward.T1, Rule: dedupRule})
		},
	} {
		done := make(chan result, 1)
		go func() { out, err := dispatch(); done <- result{out, err} }()
		select {
		case got := <-done:
			if got.err != nil || got.out.Merged {
				t.Fatalf("%s: %+v %v", name, got.out, got.err)
			}
		case <-time.After(time.Second):
			t.Fatalf("a call %s waits for a decision that is not about it", name)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-slow; got.err != nil || got.out.Survivor != first.IncidentID {
		t.Fatalf("the second call: %+v %v", got.out, got.err)
	}
}

// While an upgrade runs, a process of the version before decides under one lock
// for all. The two versions take turns, or two calls would write to one case at
// the same moment and one of them fail.
func TestAnUpgradeKeepsMergeDecisionsInTurn(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	call := triaged(t, r.intake, "trauma")
	before, err := r.c.Owner(t, pg.StoreOperational).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = before.Rollback(ctx) }()
	if _, err := before.Exec(ctx, "SELECT pg_advisory_xact_lock(7347010)"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := dispatchOrMerge(r.intake, call, "trauma", 700); done <- err }()
	soon, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-done:
			t.Fatalf("decided while the version before was deciding: %v", err)
		default:
		}
		// One number of 64 bits is shown as two halves, with objsubid 1.
		if err := before.QueryRow(soon, `SELECT EXISTS (SELECT FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND classid = 0 AND objid = 7347010 AND objsubid = 1)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := before.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// ADR-0068: two calls on either side of one case are too far apart to join each
// other, but both join that case. Each reads it under a shared lock and then
// writes to it, so without a lock of their own they wait for each other until
// both are refused.
func TestTwoCallsThatJoinOneCaseTakeTurns(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	between := triaged(t, r.intake, "trauma")
	if out, err := dispatchOrMerge(r.intake, between, "trauma", 701); err != nil || out.Merged {
		t.Fatalf("%+v %v", out, err)
	}
	west, east := triaged(t, r.intake, "trauma"), triaged(t, r.intake, "trauma")
	tx, err := r.c.Owner(t, pg.StoreOperational).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Both stop after they have read the case, and before they write to it.
	if _, err := tx.Exec(ctx, "SELECT FROM op.incidents WHERE id IN ($1, $2) FOR UPDATE", west.IncidentID, east.IncidentID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		out intake.DispatchOutcome
		err error
	}
	done := make(chan result, 2)
	go func() { out, err := dispatchOrMerge(r.intake, west, "trauma", 700); done <- result{out, err} }()
	go func() { out, err := dispatchOrMerge(r.intake, east, "trauma", 702); done <- result{out, err} }()
	time.Sleep(500 * time.Millisecond)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := <-done; got.err != nil || got.out.Survivor != between.IncidentID {
			t.Errorf("%+v %v", got.out, got.err)
		}
	}
}
