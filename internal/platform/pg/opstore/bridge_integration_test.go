//go:build integration

package opstore_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
	"sautihealth.com/sauti/internal/responder"
)

// The masked bridge at the store (Build Prompt §10.5): a responder reaches
// the callers of the incidents they hold an open assignment on; a caller,
// recognised by their number's MAC, reaches the responders assigned to their
// open incident. Every bridge call is logged with its times and result —
// identifiers only, never a number (hard constraints 5, 8).
func TestBridgeTargetsAndLog(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	vht := r.responder(t, responder.RoleVHT)
	if got, err := r.ivr.BridgeTargetsForResponder(ctx, vht); err != nil || len(got) != 0 {
		t.Fatalf("no assignment yet: %+v %v", got, err)
	}
	a := r.issue(t, r.incident, vht, responder.RoleVHT)
	if _, err := r.intake.AcceptAlert(ctx, a.AlertID, vht); err != nil {
		t.Fatal(err)
	}
	got, err := r.ivr.BridgeTargetsForResponder(ctx, vht)
	if err != nil || len(got) != 1 || got[0].IncidentID != r.incident || got[0].Role != responder.RoleVHT || got[0].Reference == "" ||
		got[0].ResponderID != vht {
		t.Fatalf("responder's targets %+v %v", got, err)
	}
	caller := []crypto.MAC{{KeyID: "dev:k:2", Sum: make([]byte, 32)}}
	byCaller, err := r.ivr.BridgeTargetsForCaller(ctx, caller)
	if err != nil || len(byCaller) != 1 || byCaller[0].ResponderID != vht || byCaller[0].IncidentID != r.incident {
		t.Fatalf("caller's targets %+v %v", byCaller, err)
	}
	other := []crypto.MAC{{KeyID: "dev:k:2", Sum: append(make([]byte, 31), 1)}}
	if none, _ := r.ivr.BridgeTargetsForCaller(ctx, other); len(none) != 0 {
		t.Fatalf("another number reached the incident: %+v", none)
	}
	if c, ok, err := r.ivr.CallerContact(ctx, r.incident); err != nil || !ok || len(c.Sealed.Ciphertext) == 0 {
		t.Fatalf("the caller's sealed number for the bridge leg: %+v %v", c, err)
	}

	id, err := r.ivr.BeginBridgeCall(ctx, r.incident, dispatch.BridgeByVHT)
	if err != nil {
		t.Fatal(err)
	}
	if left, err := r.ivr.BridgeCallLeft(ctx, id); err != nil || left.Incident != r.incident || !left.Waiting || left.Answered { // for a new leader (ADR-0068)
		t.Fatalf("the bridge call left behind: %+v %v", left, err)
	}
	if left, err := r.ivr.BridgeCallLeft(ctx, uuid.NewV7()); err != nil || left != (dispatch.BridgeCallLeft{}) {
		t.Fatalf("an unknown bridge call has an incident: %v", err)
	}
	if err := r.ivr.FinishBridgeCall(ctx, id, dispatch.BridgeConnected); err == nil {
		t.Fatal("connected without being answered")
	}
	if err := r.ivr.BridgeCallAnswered(ctx, id); err != nil {
		t.Fatal(err)
	}
	if left, err := r.ivr.BridgeCallLeft(ctx, id); err != nil || left.Incident != r.incident || left.Waiting || !left.Answered {
		t.Fatalf("an answered bridge call left behind: %+v %v", left, err)
	}
	if err := r.ivr.FinishBridgeCall(ctx, id, dispatch.BridgeConnected); err != nil {
		t.Fatal(err)
	}
	if err := r.ivr.FinishBridgeCall(ctx, id, dispatch.BridgeFailed); err != nil {
		t.Fatal(err) // a second end is a no-op
	}
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(ctx, "UPDATE op.incidents SET state = 'closed' WHERE id = $1", r.incident); err != nil {
		t.Fatal(err)
	}
	if left, err := r.ivr.BridgeCallLeft(ctx, id); err != nil || left != (dispatch.BridgeCallLeft{Answered: true}) {
		t.Fatalf("a bridge call of a closed incident: %+v %v", left, err)
	}
	var result string
	var secs float64
	if err := r.c.Owner(t, pg.StoreOperational).QueryRow(ctx, `SELECT result, extract(epoch FROM ended_at - answered_at) FROM op.bridge_calls
		WHERE id = $1`, id).Scan(&result, &secs); err != nil || result != "connected" || secs < 0 {
		t.Fatalf("logged %q %v %v", result, secs, err)
	}
	// Only an incident someone is assigned to can be bridged.
	if _, err := r.ivr.BeginBridgeCall(ctx, dispatchedIncident(t, r.intake).IncidentID, dispatch.BridgeByCaller); err == nil {
		t.Fatal("bridge call begun on an incident with no assignment")
	}
	// Released: the responder no longer reaches the caller.
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(ctx, "UPDATE op.assignments SET released_at = now() WHERE alert_id = $1", a.AlertID); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.ivr.BridgeTargetsForResponder(ctx, vht); len(got) != 0 {
		t.Fatalf("released assignment still bridged: %+v", got)
	}
}

// CodeRabbit PR #12: a second caller's report merged into a survivor keeps
// its session on the member, yet the responders come to the survivor. That
// caller reaches the survivor's responders; once a coordinator splits the
// merge, they no longer do.
func TestBridgeCallerOfAMergedReport(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	vht := r.responder(t, responder.RoleVHT)
	a := r.issue(t, r.incident, vht, responder.RoleVHT)
	if _, err := r.intake.AcceptAlert(ctx, a.AlertID, vht); err != nil {
		t.Fatal(err)
	}
	neighbour := crypto.MAC{KeyID: "dev:k:2", Sum: append(make([]byte, 31), 7)}
	p := openParams(t)
	p.PhoneMAC = neighbour
	member, err := r.intake.OpenIncident(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	appendEv(t, r.intake, member.IncidentID, incident.EvClassified, `{"severity":"red"}`, "tool1-test+sha256:000000000000")
	appendEv(t, r.intake, member.IncidentID, incident.EvDispatchReady, `{"zone":{"col":902,"row":84},"location_quality":"landmark"}`, "")
	if got, err := r.ivr.BridgeTargetsForCaller(ctx, []crypto.MAC{neighbour}); err != nil || len(got) != 0 {
		t.Fatalf("before the merge, their own report has nobody assigned: %+v %v", got, err)
	}
	// Each caller chose a language in their own report (F-35).
	for id, lang := range map[uuid.UUID]string{r.incident: "en", member.IncidentID: "lg"} {
		if _, err := r.c.Owner(t, pg.StoreOperational).Exec(ctx, "UPDATE op.incidents SET language = $2 WHERE id = $1", id, lang); err != nil {
			t.Fatal(err)
		}
	}
	absorb(t, r.intake, incident.Opened{IncidentID: r.incident}, member)
	// The other caller may go on with the survivor. This one cannot: for them it
	// is finished, and if it still waited, their call would ring the coordinator.
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(ctx, "UPDATE op.incidents SET last_screen = 7 WHERE id = $1", r.incident); err != nil {
		t.Fatal(err)
	}
	for mac, finished := range map[*crypto.MAC]bool{&neighbour: true, {KeyID: "dev:k:2", Sum: make([]byte, 32)}: false} {
		if o, err := r.ivr.OpenReportsForCaller(ctx, []crypto.MAC{*mac}); err != nil || len(o) != 1 || o[0].IncidentID != r.incident || o[0].Finished != finished {
			t.Errorf("the survivor's report: %+v %v, want finished %v", o, err, finished)
		}
		if _, resumes, err := r.ivr.FindResumable(ctx, []crypto.MAC{*mac}, 10*time.Minute); err != nil || resumes == finished {
			t.Errorf("can be gone on with: %v %v, want %v", resumes, err, !finished)
		}
	}
	got, err := r.ivr.BridgeTargetsForCaller(ctx, []crypto.MAC{neighbour})
	if err != nil || len(got) != 1 || got[0].IncidentID != r.incident || got[0].ResponderID != vht {
		t.Fatalf("the merged report's caller reaches the survivor's responder: %+v %v", got, err)
	}
	if got[0].Language != "lg" {
		t.Fatalf("language %q, want the one of the caller's own report", got[0].Language)
	}
	first := []crypto.MAC{{KeyID: "dev:k:2", Sum: make([]byte, 32)}}
	if got, err := r.ivr.BridgeTargetsForCaller(ctx, first); err != nil || len(got) != 1 || got[0].Language != "en" {
		t.Fatalf("the first caller's targets %+v %v, want English", got, err)
	}
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(ctx, "UPDATE op.incidents SET language = NULL WHERE id = $1", member.IncidentID); err != nil {
		t.Fatal(err)
	}
	if got, err := r.ivr.BridgeTargetsForCaller(ctx, []crypto.MAC{neighbour}); err != nil || len(got) != 1 || got[0].Language != "en" {
		t.Fatalf("a caller who chose no language: %+v %v, want the incident's", got, err)
	}
	// A bridge call of the report leads a new leader to the survivor, until that
	// has closed as well (ADR-0068).
	owner := r.c.Owner(t, pg.StoreOperational)
	call := uuid.NewV7()
	if _, err := owner.Exec(ctx, "INSERT INTO op.bridge_calls (id, incident_id, initiated_by) VALUES ($1, $2, 'caller')", call, member.IncidentID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		state string
		want  uuid.UUID
	}{{"closed", uuid.UUID{}}, {"dispatching", r.incident}} {
		if _, err := owner.Exec(ctx, "UPDATE op.incidents SET state = $2 WHERE id = $1", r.incident, tc.state); err != nil {
			t.Fatal(err)
		}
		if left, err := r.ivr.BridgeCallLeft(ctx, call); err != nil || left.Incident != tc.want {
			t.Errorf("survivor %s: %+v %v, want incident %v", tc.state, left, err, tc.want)
		}
	}
	if err := r.console.SplitIncident(ctx, r.incident, member.IncidentID, uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	if got, err := r.ivr.BridgeTargetsForCaller(ctx, []crypto.MAC{neighbour}); err != nil || len(got) != 0 {
		t.Fatalf("split off, their report has nobody assigned again: %+v %v", got, err)
	}
}

// ADR-0073: the responder rings the number that 912 gave for a case, so whoever
// rings back from it reaches them. Once the case has joined a caller's report,
// the responder rings that caller, and the number that 912 gave reaches nobody.
func TestBridgeNumberThat912Gave(t *testing.T) {
	r := newDispatchRig(t)
	ctx := pgtest.Context(t)
	owner := r.c.Owner(t, pg.StoreOperational)
	vht := r.responder(t, responder.RoleVHT)
	given := crypto.MAC{KeyID: "dev:k:2", Sum: append(make([]byte, 31), 7)}
	p := openParams(t)
	p.PhoneMAC = given
	entry, err := r.intake.OpenIncident(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	appendEv(t, r.intake, entry.IncidentID, incident.EvClassified, `{"severity":"red"}`, "tool1-test+sha256:000000000000")
	appendEv(t, r.intake, entry.IncidentID, incident.EvDispatchReady, `{"zone":{"col":902,"row":84},"location_quality":"landmark"}`, "")
	if _, err := owner.Exec(ctx, "UPDATE op.sessions SET channel = 'console' WHERE incident_id = $1", entry.IncidentID); err != nil {
		t.Fatal(err)
	}
	reaches := func(when string, reports, helpers int) {
		t.Helper()
		if o, err := r.ivr.OpenReportsForCaller(ctx, []crypto.MAC{given}); err != nil || len(o) != reports {
			t.Errorf("%s: open reports %+v %v, want %d", when, o, err, reports)
		}
		if got, err := r.ivr.BridgeTargetsForCaller(ctx, []crypto.MAC{given}); err != nil || len(got) != helpers {
			t.Errorf("%s: responders %+v %v, want %d", when, got, err, helpers)
		}
	}
	reaches("nobody has accepted the case", 1, 0)
	absorb(t, r.intake, incident.Opened{IncidentID: r.incident}, entry)
	reaches("the case has joined a caller's report", 0, 0)
	if _, err := r.intake.AcceptAlert(ctx, r.issue(t, r.incident, vht, responder.RoleVHT).AlertID, vht); err != nil {
		t.Fatal(err)
	}
	reaches("a responder comes to the caller", 0, 0)
	// The other way round: the case that 912 phoned in is the one that goes on.
	if _, err := owner.Exec(ctx, "UPDATE op.sessions SET incident_id = $1 WHERE incident_id = $2", r.incident, entry.IncidentID); err != nil {
		t.Fatal(err)
	}
	reaches("a responder comes to the case", 1, 1)
}

// UX-1 (ADR-0029 rule 3): a caller of the bridge whose report has nobody
// assigned is found by their number (op_ivr). The bridge records one
// bridge_unanswered escalation per bridge call (a responder who did not
// answer), and a quiet one at most once per window on the database's clock
// (an open report with nobody assigned, ADR-0028).
func TestBridgeOpenIncidentForCallerAndEscalate(t *testing.T) {
	r := newDispatchRig(t)
	ctx := pgtest.Context(t)
	caller := []crypto.MAC{{KeyID: "dev:k:2", Sum: make([]byte, 32)}}
	if o, err := r.ivr.OpenReportsForCaller(ctx, caller); err != nil || len(o) != 1 || o[0].IncidentID != r.incident {
		t.Fatalf("open incident for the caller: %+v %v", o, err)
	}
	// Only a report that nobody has accepted waits, and only if its caller
	// cannot go on with it: a finished one, or one cut off at the last question
	// that the caller did nothing in for the whole window. One with a helper has
	// its connection (ADR-0067). What Sauti records is no news from the caller:
	// after an escalation an old report still waits, and is not gone on with.
	owner, escalations := r.c.Owner(t, pg.StoreOperational), 0
	for _, tc := range []struct {
		state               string
		screen              int
		heard               time.Duration // how long ago the caller did something
		unaccepted, resumes bool
	}{{"dispatching", 8, 0, true, false}, {"dispatching", 7, 0, true, true}, {"dispatching", 7, 9 * time.Minute, true, true},
		{"dispatching", 7, 11 * time.Minute, true, false}, {"dispatching", 8, 11 * time.Minute, true, false},
		{"assigned", 8, 0, false, false}, {"assigned", 7, 11 * time.Minute, false, false}, {"transporting", 8, 0, false, false}} {
		if _, err := owner.Exec(ctx, "UPDATE op.incidents SET state = $2, last_screen = $3 WHERE id = $1", r.incident, tc.state, tc.screen); err != nil {
			t.Fatal(err)
		}
		if _, err := pgtest.Rewrite(ctx, owner, `UPDATE op.incident_events SET recorded_at = clock_timestamp() - $2 * interval '1 second'
			WHERE incident_id = $1 AND actor_kind = 'caller'`, r.incident, tc.heard.Seconds()); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			want := dispatch.OpenReport{IncidentID: r.incident, Unaccepted: tc.unaccepted, Finished: tc.screen == 8}
			if o, err := r.ivr.OpenReportsForCaller(ctx, caller); err != nil || !slices.Equal(o, []dispatch.OpenReport{want}) {
				t.Errorf("%s at screen %d: %+v %v, want %+v", tc.state, tc.screen, o, err, want)
			}
			for _, before := range []bool{false, true} { // finished, when they rang back
				waits := tc.unaccepted && (before || tc.heard > 10*time.Minute)
				if got, err := r.ivr.ReportWaits(ctx, dispatch.OpenReport{IncidentID: r.incident, Finished: before}, 10*time.Minute); err != nil || got != waits {
					t.Errorf("%s, finished before %v, %v old: waits %v %v, want %v", tc.state, before, tc.heard, got, err, waits)
				}
			}
			if id, got, err := r.ivr.FindResumable(ctx, caller, 10*time.Minute); err != nil || got != tc.resumes || got && id != r.incident {
				t.Errorf("%s at screen %d, %v old, resumes: %v %v, want %v", tc.state, tc.screen, tc.heard, got, err, tc.resumes)
			}
			escalations++ // each in a scope of its own, so each is recorded
			if err := r.ivr.Escalate(ctx, r.incident, incident.ReasonBridgeUnanswered, fmt.Sprint("aged:", escalations), 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	other := []crypto.MAC{{KeyID: "dev:k:2", Sum: append(make([]byte, 31), 1)}}
	if o, err := r.ivr.OpenReportsForCaller(ctx, other); err != nil || len(o) != 0 {
		t.Fatalf("another number found an incident: %+v %v", o, err)
	}
	for _, scope := range []string{"bridge:in-1", "bridge:in-1", "bridge:in-2"} {
		if err := r.ivr.Escalate(ctx, r.incident, incident.ReasonBridgeUnanswered, scope, 0); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := r.ivr.Escalate(ctx, r.incident, incident.ReasonBridgeUnanswered, "bridge-open", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := r.c.Owner(t, pg.StoreOperational).QueryRow(ctx, `SELECT count(*) FROM op.incident_events
		WHERE incident_id = $1 AND type = 'incident.escalated' AND payload ->> 'reason' = 'bridge_unanswered'`, r.incident).Scan(&n); err != nil || n-escalations != 3 {
		t.Fatalf("escalations %d %v, want %d, one per bridge call and one in the window", n, err, escalations+3)
	}
	// Of two reports the newer one comes first, also after Sauti escalated the older.
	p := openParams(t)
	p.PhoneMAC = caller[0]
	newer, err := r.intake.OpenIncident(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ivr.Escalate(ctx, r.incident, incident.ReasonBridgeUnanswered, "bridge:in-3", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, "UPDATE op.incidents SET state = 'intake' WHERE id = $1", r.incident); err != nil {
		t.Fatal(err)
	}
	if o, err := r.ivr.OpenReportsForCaller(ctx, caller); err != nil || len(o) != 2 || o[0].IncidentID != newer.IncidentID {
		t.Errorf("found %+v %v, want the newer report %v", o, err, newer.IncidentID)
	}
	// Until the caller goes back to the older one.
	if _, err := r.intake.ResumeSession(ctx, incident.ResumeParams{IncidentID: r.incident, Channel: p.Channel, SessionID: uuid.NewV7(),
		ProviderSessionID: "again", IdemKey: "resume:again", Phone: p.Phone, PhoneMAC: p.PhoneMAC}); err != nil {
		t.Fatal(err)
	}
	if o, err := r.ivr.OpenReportsForCaller(ctx, caller); err != nil || len(o) != 2 || o[0].IncidentID != r.incident {
		t.Errorf("found %+v %v, want the report the caller went back to, %v", o, err, r.incident)
	}
}
