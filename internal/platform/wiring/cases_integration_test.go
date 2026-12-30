//go:build integration

package wiring_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
	"sautihealth.com/sauti/internal/platform/wiring"
	"sautihealth.com/sauti/internal/reporting"
)

// A case that 912 phones in, on a real database and with the login roles that
// console-api uses: op_intake gives the answers and op_console says who entered
// them (ADR-0073).
func TestACaseThat912PhonesIn(t *testing.T) {
	r := newEngineRig(t, nil)
	o := options(t, r.c, false)
	o.Config.Flags.RedToCoordinator = true
	in, err := wiring.BuildIntake(r.ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	staff := uuid.NewV7()
	record := func(ctx context.Context, id uuid.UUID) error { return r.console.ConsoleRecordPhonedIn(ctx, id, staff) }
	number, err := pii.ParsePhone("0772123456")
	if err != nil {
		t.Fatal(err)
	}
	e := intake.Entry{RequestID: uuid.NewV7(), Language: "en", Danger: "yes", Category: "obstetric", AgeBand: "age_18_59", SpecificDanger: "no",
		Ward: "w01", Landmark: "w01_market", Phone: number}
	got, err := in.Service.Enter(r.ctx, e, record)
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.intake.Projection(r.ctx, got.IncidentID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Channel != string(incident.ChannelConsole) || p.T[2] == nil || p.Severity != incident.SevRed || p.Escalated || !slices.Contains(p.Flags, incident.FlagPhonedIn) || p.Reference != got.Reference {
		t.Errorf("the case is %+v", p)
	}
	if again, err := in.Service.Enter(r.ctx, e, record); err != nil || again != got {
		t.Errorf("sent again: %+v, %v", again, err)
	}
	r.board(t, got.IncidentID, opstore.ConsoleTaskCounts{}, func(e *opstore.ConsoleEMS) bool {
		return e != nil && e.PhonedInAt != nil && time.Since(*e.PhonedInAt) < time.Minute && e.DeskCalls == 0
	})

	// With anything else on the form it is another case, and is not taken for this
	// one, nor are its author's words.
	bySomebodyElse := func(ctx context.Context, id uuid.UUID) error {
		return r.console.ConsoleRecordPhonedIn(ctx, id, uuid.NewV7())
	}
	changed, moved := e, e
	if changed.Phone, err = pii.ParsePhone("0772999888"); err != nil {
		t.Fatal(err)
	}
	moved.Landmark = "w01_clinic"
	for _, another := range []intake.Entry{changed, moved} {
		if again, err := in.Service.Enter(r.ctx, another, bySomebodyElse); !errors.Is(err, intake.ErrEnteredDifferently) {
			t.Errorf("the same request with something else on the form: %+v, %v", again, err)
		}
	}
	// The person whose number 912 gave calls Sauti, and does not go on with this case.
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(r.ctx, `UPDATE op.incidents SET last_screen = 7 WHERE id = $1`, got.IncidentID); err != nil {
		t.Fatal(err)
	}
	macs, err := crypto.Identifiers{Env: crypto.NewEnvelope(o.Keys, o.Rand)}.PhoneLookupMACs(r.ctx, number)
	if err != nil {
		t.Fatal(err)
	}
	if id, ok, err := r.intake.FindResumable(r.ctx, macs, time.Hour); ok || err != nil {
		t.Errorf("the caller goes on with %s, %v", id, err)
	}
	if l, err := r.ivr.OpenReportsForCaller(r.ctx, macs); err != nil || len(l) != 1 || l[0].IncidentID != got.IncidentID || !l[0].Finished {
		t.Errorf("their open reports are %+v, %v: the case is to count as finished for them", l, err)
	}
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(r.ctx, `UPDATE op.incidents SET last_screen = 8 WHERE id = $1`, got.IncidentID); err != nil {
		t.Fatal(err)
	}
	// The event log and the outbox to the ledger both name the member of staff, once.
	owner := r.c.Owner(t, pg.StoreOperational)
	var events, audited int
	if err := owner.QueryRow(r.ctx, `SELECT
		(SELECT count(*) FROM op.incident_events WHERE incident_id = $1 AND type = 'incident.flagged' AND actor_kind = 'staff' AND staff_id = $2),
		(SELECT count(*) FROM op.outbox WHERE topic = 'audit' AND payload ->> 'incident_id' = $1::text AND payload ->> 'staff_id' = $2::text)`,
		got.IncidentID.String(), staff.String()).Scan(&events, &audited); err != nil {
		t.Fatal(err)
	}
	if events != 1 || audited != 1 {
		t.Errorf("%d events and %d audit records name who entered it, want one each", events, audited)
	}

	// The number is sealed like a caller's, and a coordinator can reveal it.
	rev, err := r.console.ConsoleRevealCallerPhone(r.ctx, got.IncidentID, "callback", staff)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := crypto.NewEnvelope(o.Keys, o.Rand).Open(r.ctx, rev.Sealed, crypto.AAD{Store: "operational", Table: "sessions", Column: "phone", RowID: rev.SessionID.String()})
	if err != nil || string(plain) != number.E164() {
		t.Errorf("revealed %q, %v", plain, err)
	}

	// 912 is not rung about its own case, and its number is not one that keeps
	// reporting. Another red incident shows that both still count.
	other := r.answered(t, incident.SevRed)
	due, err := r.ivr.DueDeskCalls(r.ctx, time.Minute, time.Hour, 10)
	if err != nil || len(due) != 1 || due[0].IncidentID != other {
		t.Errorf("912 is to be rung about %+v (%v), want only %s", due, err, other)
	}
	for range 3 {
		e.RequestID = uuid.NewV7()
		if _, err := in.Service.Enter(r.ctx, e, record); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := r.intake.MostReportsFromOneNumber(r.ctx, time.Hour); err != nil || n != 1 {
		t.Errorf("one number has made %d reports, %v: a case that 912 phones in is none", n, err)
	}
}

// untoldRedByHand is the query that a person runs while the sweeper fails.
func untoldRedByHand(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile("../../../docs/runbooks/intake-gateway-errors.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)```sql\n(.*?)```").FindSubmatch(doc)
	if m == nil {
		t.Fatal("the runbook has no query")
	}
	return string(m[1])
}

// Red reports that owe the coordinator line its ring, on a real database (ADR-0073).
// Whatever kept the ring from being recorded, the abandonment sweeper makes it good:
// also for a report that has joined a case, which no other list holds.
func TestTheSweeperRingsAboutRedReportsThatNobodyWasToldOf(t *testing.T) {
	r := newEngineRig(t, nil)
	o := options(t, r.c, false)
	quiet, err := wiring.BuildIntake(r.ctx, o) // the flag is off, so nothing rings
	if err != nil {
		t.Fatal(err)
	}
	o.Config.Flags.RedToCoordinator = true
	in, err := wiring.BuildIntake(r.ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	staff := uuid.NewV7()
	entered := func(ward, landmark string) uuid.UUID {
		t.Helper()
		number, _ := pii.ParsePhone("0772123456")
		got, err := quiet.Service.Enter(r.ctx, intake.Entry{RequestID: uuid.NewV7(), Language: "en", Danger: "yes", Category: "obstetric", AgeBand: "age_18_59",
			SpecificDanger: "yes", Ward: ward, Landmark: landmark, Phone: number},
			func(ctx context.Context, id uuid.UUID) error { return r.console.ConsoleRecordPhonedIn(ctx, id, staff) })
		if err != nil {
			t.Fatal(err)
		}
		return got.IncidentID
	}
	byHand := untoldRedByHand(t)
	reader := pgtest.Connect(t, r.c.DSN(pg.StoreOperational, "op_readonly"))
	untold := func() []uuid.UUID {
		t.Helper()
		ids, err := r.intake.ListUntoldRed(r.ctx, 2*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, id := range ids {
			p, err := r.intake.Projection(r.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			want = append(want, string(p.Reference))
		}
		rows, _ := reader.Query(r.ctx, byHand)
		if got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			v, err := row.Values()
			return v[0].(string), err
		}); err != nil || !slices.Equal(got, want) {
			t.Errorf("the runbook's query lists %v, %v, want %v", got, err, want)
		}
		return ids
	}
	sweep := func() {
		t.Helper()
		if _, err := intake.NewSweeper(r.intake, in.Incidents, in.Service, 2*time.Minute).RunOnce(r.ctx); err != nil {
			t.Fatal(err)
		}
	}

	// A coordinator knows of the case that they entered: nobody is told.
	joined := entered("w01", "w01_market")
	if ids := untold(); len(ids) != 0 {
		t.Fatalf("a case that a coordinator entered is listed: %v", ids)
	}
	// A caller's red report joins it, and its ring was not recorded.
	caller := r.voice(t, quiet.Service, "ch-joins", "0772999888", "1", "1", "2", "3", "1", "1", "1", "1")
	if p, err := r.intake.Projection(r.ctx, caller); err != nil || p.MergedInto == nil || *p.MergedInto != joined {
		t.Fatalf("the report did not join the case: %+v, %v", p, err)
	}
	if ids := untold(); !slices.Equal(ids, []uuid.UUID{joined}) {
		t.Fatalf("listed %v, want the case %s that the report joined", ids, joined)
	}
	if idle, err := r.intake.ListIdle(r.ctx, time.Second); err != nil || slices.ContainsFunc(idle, func(x intake.Idle) bool { return x.ID == joined || x.ID == caller }) {
		t.Fatalf("the abandoned reports hold it after all: %v, %v", idle, err)
	}
	for range 2 {
		sweep()
	}
	var rings int
	if err := r.c.Owner(t, pg.StoreOperational).QueryRow(r.ctx, `SELECT count(*) FROM op.incident_events
		WHERE type = 'incident.escalated' AND payload ->> 'reason' = 'red_report' AND incident_id = $1`, joined).Scan(&rings); err != nil || rings != 1 {
		t.Errorf("%d rings, %v, want one", rings, err)
	}
	if ids := untold(); len(ids) != 0 {
		t.Errorf("listed after the ring: %v", ids)
	}

	// No answer of its own is asked of the case that a caller has joined: they hear
	// their own reference.
	p, err := r.intake.Projection(r.ctx, caller)
	if err != nil {
		t.Fatal(err)
	}
	if pr, err := in.Service.Unanswered(r.ctx, "ch-joins"); err != nil || !pr.End || pr.Reference != p.Reference.Spoken() {
		t.Errorf("the caller hears %+v, %v, want the reference %s", pr, err, p.Reference)
	}

	// A red case that a coordinator entered joins a caller's yellow report, and makes
	// it red. The coordinator knows of it.
	yellow := r.voice(t, in.Service, "ch-yellow", "0772999777", "1", "2", "2", "3", "2", "2", "1")
	raised := entered("w02", "w02_market")
	if p, err := r.intake.Projection(r.ctx, yellow); err != nil || raised != yellow || p.Severity != incident.SevRed {
		t.Fatalf("the entry did not make the caller's report red: %+v, %v", p, err)
	}
	if ids := untold(); len(ids) != 0 {
		t.Errorf("a case that only the coordinator's own entry made red is listed: %v", ids)
	}
	if again := r.voice(t, in.Service, "ch-yellow", "0772999777", "1"); again != yellow { // the last answer
		t.Fatalf("the call goes on with %s", again)
	}
	if err := r.c.Owner(t, pg.StoreOperational).QueryRow(r.ctx, `SELECT count(*) FROM op.incident_events
		WHERE type = 'incident.escalated' AND payload ->> 'reason' = 'red_report' AND incident_id = $1`, yellow).Scan(&rings); err != nil || rings != 0 {
		t.Errorf("%d rings about it after the caller's last answer, %v", rings, err)
	}

	// A report of its own is listed for a day.
	alone := r.answered(t, incident.SevRed)
	if ids := untold(); !slices.Equal(ids, []uuid.UUID{alone}) {
		t.Errorf("listed %v, want %s", ids, alone)
	}
	// The same report, had a coordinator entered it and not finished: they are still
	// at it for two minutes.
	if _, err := r.c.Owner(t, pg.StoreOperational).Exec(r.ctx, `UPDATE op.incidents SET channel = 'console' WHERE id = $1`, alone); err != nil {
		t.Fatal(err)
	}
	if ids := untold(); len(ids) != 0 {
		t.Errorf("listed while a coordinator is entering it: %v", ids)
	}
	// They are also still at it if they began long ago and sent the form again.
	// What Sauti records about the case itself is no sign of them.
	rewrite := func(sql string) {
		t.Helper()
		if _, err := pgtest.Rewrite(r.ctx, r.c.Owner(t, pg.StoreOperational), sql, alone); err != nil {
			t.Fatal(err)
		}
	}
	r.age(t, alone, 3*time.Minute)
	rewrite(`UPDATE op.incidents SET updated_at = clock_timestamp() WHERE id = $1`)
	rewrite(`UPDATE op.incident_events SET actor_kind = 'caller' WHERE incident_id = $1 AND type = 'screen.answered'`)
	rewrite(`UPDATE op.incident_events SET recorded_at = clock_timestamp() WHERE incident_id = $1 AND type = 'incident.dispatch_ready'`)
	if ids := untold(); !slices.Equal(ids, []uuid.UUID{alone}) {
		t.Errorf("an entry that was left unfinished: listed %v, want %s", ids, alone)
	}
	rewrite(`UPDATE op.incident_events SET recorded_at = clock_timestamp() WHERE incident_id = $1 AND payload ->> 'field' = 'landmark'`)
	if ids := untold(); len(ids) != 0 {
		t.Errorf("listed while a coordinator is entering it again: %v", ids)
	}
	r.age(t, alone, 24*time.Hour)
	if ids := untold(); len(ids) != 0 {
		t.Errorf("listed a day later: %v", ids)
	}
	over := r.answered(t, incident.SevRed)
	if _, err := r.intake.Append(r.ctx, incident.AppendParams{IncidentID: over, Type: incident.EvClosed, ActorKind: incident.ActorSystem, IdemKey: "end"}); err != nil {
		t.Fatal(err)
	}
	if ids := untold(); len(ids) != 0 {
		t.Errorf("a case that is over is listed: %v", ids)
	}
	r.answered(t, incident.SevYellow)
	if ids := untold(); len(ids) != 0 {
		t.Errorf("a yellow report is listed: %v", ids)
	}
}

// A coordinator was rung about a red report and has acknowledged it, and then the
// report joins a case that nobody rang about. The line has rung for that case: the
// caller's next step does not ring it again, and nor does the sweeper.
func TestAnAcknowledgedRedReportRingsNoSecondTime(t *testing.T) {
	r := newEngineRig(t, nil)
	o := options(t, r.c, false)
	o.Config.Flags.RedToCoordinator, o.Config.Intake.DispatchTriggerScreen = true, 8
	in, err := wiring.BuildIntake(r.ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	open := r.answered(t, incident.SevYellow)
	// The number is withheld, so the caller is asked for one once the place is known.
	turn, err := in.Service.StartIVR(r.ctx, "ch-acked", pii.Phone{})
	if err != nil {
		t.Fatal(err)
	}
	answer := func(a string) {
		t.Helper()
		if turn, err = in.Service.AnswerIVR(r.ctx, turn.Call, a); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []string{"1", "1", "2", "3", "1", "1", "1"} {
		answer(a)
	}
	calls, err := r.ivr.ClaimCoordinatorCalls(r.ctx, 2*time.Minute, 5)
	if err != nil || len(calls) != 1 || calls[0].IncidentID != turn.Call.IncidentID || !slices.Contains(calls[0].Reasons, incident.ReasonRedReport) {
		t.Fatalf("the line rings about %+v, %v, want the red report", calls, err)
	}
	if err := r.ivr.AcknowledgeCoordinatorCall(r.ctx, calls[0].IncidentID, calls[0].Seq); err != nil {
		t.Fatal(err)
	}
	answer("0772999888")
	if p, err := r.intake.Projection(r.ctx, turn.Call.IncidentID); err != nil || p.MergedInto == nil || *p.MergedInto != open {
		t.Fatalf("the report did not join the case: %+v, %v", p, err)
	}
	if ids, err := r.intake.ListUntoldRed(r.ctx, 2*time.Minute); err != nil || len(ids) != 0 {
		t.Errorf("listed %v, %v: the coordinator knows of it", ids, err)
	}
	if _, err := in.Service.CatchUp(r.ctx, turn.Call.IncidentID); err != nil {
		t.Fatal(err)
	}
	if calls, err := r.ivr.ClaimCoordinatorCalls(r.ctx, time.Microsecond, 5); err != nil || slices.ContainsFunc(calls, func(c dispatch.CoordinatorCall) bool {
		return slices.Contains(c.Reasons, incident.ReasonRedReport)
	}) {
		t.Errorf("the line rings a second time: %+v, %v", calls, err)
	}
}

// voice answers every question of one voice call, and is the caller's own report.
func (r *engineRig) voice(t *testing.T, s *intake.Service, callID, number string, answers ...string) uuid.UUID {
	t.Helper()
	phone, err := pii.ParsePhone(number)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := s.StartIVR(r.ctx, callID, phone)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range answers {
		if turn, err = s.AnswerIVR(r.ctx, turn.Call, a); err != nil {
			t.Fatal(err)
		}
	}
	return turn.Call.IncidentID
}

// 912 phones in a case that is already open: the two become one, with the
// reference of the first.
func TestACaseThat912PhonesInJoinsTheOpenOne(t *testing.T) {
	r := newEngineRig(t, nil)
	in, err := wiring.BuildIntake(r.ctx, options(t, r.c, false))
	if err != nil {
		t.Fatal(err)
	}
	open := r.answered(t, incident.SevYellow)
	number, _ := pii.ParsePhone("0772123456")
	staff := uuid.NewV7()
	got, err := in.Service.Enter(r.ctx, intake.Entry{RequestID: uuid.NewV7(), Language: "en", Danger: "yes", Category: "obstetric", AgeBand: "age_18_59",
		SpecificDanger: "no", Ward: "w01", Landmark: "w01_market", Phone: number},
		func(ctx context.Context, id uuid.UUID) error { return r.console.ConsoleRecordPhonedIn(ctx, id, staff) })
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.intake.Projection(r.ctx, open)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Joined || got.IncidentID != open || got.Reference != p.Reference || got.Severity != incident.SevRed || p.Severity != incident.SevRed {
		t.Errorf("entered = %+v, the open case is %+v", got, p)
	}
}

// The report counts from the first caller, and never from the entry of a
// coordinator: whichever of the two came first, and whichever took in the other.
// Nor is that entry one more call about the case.
func TestTheReportCountsFromTheFirstCaller(t *testing.T) {
	r := newEngineRig(t, nil)
	in, err := wiring.BuildIntake(r.ctx, options(t, r.c, false))
	if err != nil {
		t.Fatal(err)
	}
	number, _ := pii.ParsePhone("0772123456")
	enter := func() uuid.UUID {
		t.Helper()
		got, err := in.Service.Enter(r.ctx, intake.Entry{RequestID: uuid.NewV7(), Language: "en", Danger: "yes", Category: "obstetric", AgeBand: "age_18_59",
			SpecificDanger: "no", Ward: "w01", Landmark: "w01_market", Phone: number},
			func(ctx context.Context, id uuid.UUID) error {
				return r.console.ConsoleRecordPhonedIn(ctx, id, uuid.NewV7())
			})
		if err != nil {
			t.Fatal(err)
		}
		return got.IncidentID
	}
	owner := r.c.Owner(t, pg.StoreOperational)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(r.ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	calledAfterT1 := func(moreCalls int) *time.Duration {
		t.Helper()
		recs, _, err := r.as(t, "op_readonly").ReportingFacts(r.ctx, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		recs = slices.DeleteFunc(recs, func(x reporting.IncidentRecord) bool { return x.State == incident.StateMerged })
		if len(recs) != 1 {
			t.Fatalf("%d cases, want one", len(recs))
		}
		if recs[0].AbsorbedCount != moreCalls {
			t.Errorf("%d more calls about the case, want %d", recs[0].AbsorbedCount, moreCalls)
		}
		if recs[0].CalledAt == nil {
			return nil
		}
		d := recs[0].CalledAt.Sub(recs[0].T1)
		return &d
	}

	alone := enter()
	if d := calledAfterT1(0); d != nil {
		t.Errorf("nobody called, and the report counts from %v after the entry", *d)
	}
	exec("UPDATE op.incidents SET state = 'merged' WHERE id = $1", alone) // out of the way

	open := r.answered(t, incident.SevRed)
	for range 2 {
		if got := enter(); got != open {
			t.Fatalf("the entry is %s, want the open case %s", got, open)
		}
	}
	// The coordinator began a minute before the caller.
	exec(`UPDATE op.incidents i SET t1 = i.created_at - interval '1 minute',
		absorbed = (SELECT jsonb_object_agg(k, i.created_at - interval '1 minute') FROM jsonb_object_keys(i.absorbed) k) WHERE id = $1`, open)
	if d := calledAfterT1(0); d == nil || *d != time.Minute {
		t.Errorf("the entry came first: the report counts from %v after it, want one minute", d)
	}
	// The other way round: the case of the coordinator took in those of two callers.
	exec(`UPDATE op.incidents SET channel = CASE WHEN id = $1 THEN 'console' ELSE 'ussd_at' END WHERE id = $1 OR merged_into = $1`, open)
	if d := calledAfterT1(1); d == nil || *d != 0 {
		t.Errorf("the callers came first: the report counts from %v after them, want at once", d)
	}
	exec(`UPDATE op.incidents SET channel = 'ussd_at' WHERE id = $1`, open) // three callers
	calledAfterT1(2)
}

// Only the console says who entered a case, only of a case entered there, and
// only with a name.
func TestWhoMayRecordThat912PhonedACaseIn(t *testing.T) {
	r := newEngineRig(t, nil)
	red := r.answered(t, incident.SevRed)
	if err := r.console.ConsoleRecordPhonedIn(r.ctx, red, uuid.NewV7()); !errors.Is(err, incident.ErrNotFound) {
		t.Errorf("a caller's own report became one that 912 phoned in: %v", err)
	}
	for _, role := range []string{"op_intake", "op_ivr", "op_dispatch", "op_readonly"} {
		if err := r.as(t, role).ConsoleRecordPhonedIn(r.ctx, red, uuid.NewV7()); err == nil || errors.Is(err, incident.ErrNotFound) {
			t.Errorf("%s may record it: %v", role, err)
		}
	}
	// Nor can anybody write the flag into a caller's report, where it would keep
	// Sauti from ringing 912 and its own coordinator: two logins cannot name a
	// member of staff, and the console's may not append events as it likes.
	flag := incident.AppendParams{IncidentID: red, Type: incident.EvFlagged, Payload: []byte(`{"flag": "ems_phoned_in"}`), IdemKey: "phoned"}
	for _, by := range []struct {
		role, refusal, actor string
		staff                *uuid.UUID
	}{
		{"op_intake", "member of staff", incident.ActorSystem, nil},
		{"op_ivr", "member of staff", incident.ActorCaller, nil},
		{"op_console", "permission denied for function append_incident_event", incident.ActorStaff, new(uuid.NewV7())},
	} {
		a := flag
		a.ActorKind, a.StaffID = by.actor, by.staff
		if _, err := r.as(t, by.role).Append(r.ctx, a); err == nil || !strings.Contains(err.Error(), by.refusal) {
			t.Errorf("%s says that 912 phoned in a caller's report: %v", by.role, err)
		}
	}

	// They may open a case on any channel. One from the console takes nothing
	// of substance until a member of staff stands behind it, with the flag on or off.
	for _, role := range []string{"op_intake", "op_ivr"} {
		s := r.as(t, role)
		number, err := pii.ParsePhone("0772123456")
		if err != nil {
			t.Fatal(err)
		}
		made, err := incident.NewService(s, r.ids, rand.Reader).StartSession(r.ctx, incident.StartSession{Channel: incident.ChannelConsole,
			ProviderSessionID: uuid.NewV7().String(), Phone: number, IdemKey: "start"})
		if err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		answer := incident.AppendParams{IncidentID: made.IncidentID, Type: incident.EvScreenAnswered, ActorKind: incident.ActorCaller,
			Payload: []byte(`{"screen": 1, "field": "language", "value": "en"}`), IdemKey: "s1"}
		if _, err := s.Append(r.ctx, answer); err == nil || !strings.Contains(err.Error(), "member of staff") {
			t.Errorf("%s answers a case that nobody entered: %v", role, err)
		}
		// Nor does it take what follows from answers, or the word of anybody else.
		for _, a := range []incident.AppendParams{
			{Type: incident.EvClassified, Payload: []byte(`{"severity": "red"}`), LogicVersion: "tool1-v1+sha256:" + strings.Repeat("0", 64)},
			{Type: incident.EvDispatchReady, Payload: []byte(`{"zone": {"col": 1, "row": 1}, "location_quality": "landmark"}`)},
			{Type: incident.EvFlagged, Payload: []byte(`{"flag": "ems_phoned_in"}`)},
		} {
			a.IncidentID, a.ActorKind, a.IdemKey = made.IncidentID, incident.ActorSystem, string(a.Type)
			if _, err := s.Append(r.ctx, a); err == nil {
				t.Errorf("%s writes %s about a case that nobody entered", role, a.Type)
			}
		}
		// The sweeper can still say that the entry stopped.
		if _, err := s.Append(r.ctx, incident.AppendParams{IncidentID: made.IncidentID, Type: incident.EvFlagged, ActorKind: incident.ActorSystem,
			Payload: []byte(`{"flag": "abandoned"}`), IdemKey: "abandoned"}); err != nil {
			t.Errorf("%s cannot flag it as abandoned: %v", role, err)
		}
		if err := r.console.ConsoleRecordPhonedIn(r.ctx, made.IncidentID, uuid.UUID{}); err == nil || !strings.Contains(err.Error(), "entering a case requires staff identity") {
			t.Errorf("%s: recorded without a member of staff: %v", role, err)
		}
		if p, err := r.intake.Projection(r.ctx, made.IncidentID); err != nil || slices.Contains(p.Flags, incident.FlagPhonedIn) {
			t.Errorf("%s: flags %v, %v, and nobody has entered the case", role, p.Flags, err)
		}
		if err := r.console.ConsoleRecordPhonedIn(r.ctx, made.IncidentID, uuid.NewV7()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(r.ctx, answer); err != nil {
			t.Errorf("%s, after it was recorded who entered it: %v", role, err)
		}
	}
}
