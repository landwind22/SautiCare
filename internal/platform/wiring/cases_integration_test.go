//go:build integration

package wiring_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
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

	// The event log and the outbox to the ledger both name the member of staff, once.
	// With another number to call back it is another case, and is not taken for this one.
	changed := e
	if changed.Phone, err = pii.ParsePhone("0772999888"); err != nil {
		t.Fatal(err)
	}
	if again, err := in.Service.Enter(r.ctx, changed, record); !errors.Is(err, intake.ErrEnteredDifferently) {
		t.Errorf("the same request with another number: %+v, %v", again, err)
	}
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
	calledAfterT1 := func() *time.Duration {
		t.Helper()
		recs, _, err := r.as(t, "op_readonly").ReportingFacts(r.ctx, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		recs = slices.DeleteFunc(recs, func(x reporting.IncidentRecord) bool { return x.State == incident.StateMerged })
		if len(recs) != 1 {
			t.Fatalf("%d cases, want one", len(recs))
		}
		if recs[0].CalledAt == nil {
			return nil
		}
		d := recs[0].CalledAt.Sub(recs[0].T1)
		return &d
	}

	alone := enter()
	if d := calledAfterT1(); d != nil {
		t.Errorf("nobody called, and the report counts from %v after the entry", *d)
	}
	exec("UPDATE op.incidents SET state = 'merged' WHERE id = $1", alone) // out of the way

	open := r.answered(t, incident.SevRed)
	if got := enter(); got != open {
		t.Fatalf("the entry is %s, want the open case %s", got, open)
	}
	// The coordinator began a minute before the caller.
	exec(`UPDATE op.incidents i SET t1 = i.created_at - interval '1 minute',
		absorbed = (SELECT jsonb_object_agg(k, i.created_at - interval '1 minute') FROM jsonb_object_keys(i.absorbed) k) WHERE id = $1`, open)
	if d := calledAfterT1(); d == nil || *d != time.Minute {
		t.Errorf("the entry came first: the report counts from %v after it, want one minute", d)
	}
	// The other way round: the case of the coordinator took in that of the caller.
	exec(`UPDATE op.incidents SET channel = CASE WHEN id = $1 THEN 'console' ELSE 'ussd_at' END WHERE id = $1 OR merged_into = $1`, open)
	if d := calledAfterT1(); d == nil || *d != 0 {
		t.Errorf("the caller came first: the report counts from %v after them, want at once", d)
	}
}

// Only the console says who entered a case, only of a case entered there, and
// only with a name.
func TestWhoMayRecordThat912PhonedACaseIn(t *testing.T) {
	r := newEngineRig(t, nil)
	red := r.answered(t, incident.SevRed)
	if err := r.console.ConsoleRecordPhonedIn(r.ctx, red, uuid.NewV7()); !errors.Is(err, incident.ErrNotFound) {
		t.Errorf("a caller's own report became one that 912 phoned in: %v", err)
	}
	if err := r.console.ConsoleRecordPhonedIn(r.ctx, red, uuid.UUID{}); err == nil {
		t.Error("recorded without a member of staff")
	}
	for _, role := range []string{"op_intake", "op_ivr", "op_dispatch", "op_readonly"} {
		if err := r.as(t, role).ConsoleRecordPhonedIn(r.ctx, red, uuid.NewV7()); err == nil || errors.Is(err, incident.ErrNotFound) {
			t.Errorf("%s may record it: %v", role, err)
		}
	}
}
