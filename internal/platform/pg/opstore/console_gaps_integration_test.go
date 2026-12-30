//go:build integration

package opstore_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/pg/opstore/opdb"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// A caller who gave another number on screen 8 can be called back on it. The
// log says which of the two numbers was shown, and the ledger agrees with it.
func TestTheRevealShowsTheNumberThatWasAskedFor(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	began, staff := time.Now().Add(-time.Minute), uuid.NewV7()
	reveal := func(n opstore.CallerNumber) (string, error) {
		rev, err := r.console.ConsoleRevealCallerPhone(ctx, r.incident, n, "callback", staff)
		if err != nil {
			return "", err
		}
		if rev.Contact.AAD.Table == "sessions" {
			return "the number they rang from", nil // the rig seals no real number there
		}
		plain, err := r.ids.Env.Open(ctx, rev.Contact.Sealed, rev.Contact.AAD)
		return string(plain), err
	}
	given := func() bool {
		t.Helper()
		d, err := r.console.ConsoleIncidentDetail(ctx, r.incident)
		if err != nil {
			t.Fatal(err)
		}
		return d.CallbackGiven
	}
	if _, err := reveal(opstore.NumberCallback); !errors.Is(err, incident.ErrNotFound) || given() {
		t.Fatalf("no number given: %v, shown as given %v", err, given())
	}

	phone, err := pii.ParsePhone("0772555666")
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewV7()
	sealed, err := r.ids.SealPhone(ctx, phone, crypto.AAD{Store: "operational", Table: "incident_identifiers", Column: "ct", RowID: id.String()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.intake.StoreIdentifier(ctx, incident.IdentifierParams{ID: id, IncidentID: r.incident, Kind: incident.IdentifierCallback,
		Sealed: sealed, IdemKey: "s8:callback"}); err != nil {
		t.Fatal(err)
	}
	appendEv(t, r.intake, r.incident, incident.EvScreenAnswered,
		`{"screen":8,"field":"callback","value":"provided","identifier_id":"`+id.String()+`"}`, "")
	if got, err := reveal(opstore.NumberCallback); err != nil || got != phone.E164() || !given() {
		t.Fatalf("the call-back number: %q, %v, shown as given %v", got, err, given())
	}
	if got, err := reveal(opstore.NumberRangFrom); err != nil || got != "the number they rang from" {
		t.Fatalf("the other number: %q, %v", got, err)
	}
	if _, err := reveal("both"); err == nil {
		t.Error("an unknown kind of number was accepted")
	}

	log, err := r.console.ConsoleListRevealLog(ctx, 10)
	if err != nil || len(log) != 2 || log[0].Number != opstore.NumberRangFrom || log[1].Number != opstore.NumberCallback {
		t.Fatalf("the reveal log: %+v, %v", log, err)
	}
	if gaps, err := r.ro.AuditGaps(ctx, began, time.Now().Add(time.Minute)); err != nil || len(gaps) != 0 {
		t.Fatalf("the ledger does not agree with the log: %+v, %v", gaps, err)
	}
}

// A health centre that answers a coordinator's call takes the case. It is
// recorded once, with who heard it, and Sauti stops calling that centre.
func TestAHealthCentreTakesACaseByPhone(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	began, staff := time.Now().Add(-time.Minute), uuid.NewV7()
	if _, err := r.console.ConsoleAcknowledgeForward(ctx, r.incident, "hc_1", staff); !errors.Is(err, incident.ErrNotFound) {
		t.Fatalf("a centre that was never told: %v", err)
	}
	if _, err := r.dispatcher.RecordForward(ctx, r.incident, "hc_1", gazetteerVersion(t, r.c), dispatchLogic); err != nil {
		t.Fatal(err)
	}
	if _, err := r.console.ConsoleAcknowledgeForward(ctx, r.incident, "hc_1", uuid.UUID{}); err == nil {
		t.Error("recorded without a staff ID")
	}
	for i, want := range []bool{true, false} { // a second press changes nothing
		if got, err := r.console.ConsoleAcknowledgeForward(ctx, r.incident, "hc_1", staff); err != nil || got != want {
			t.Fatalf("press %d: %v %v, want %v", i+1, got, err, want)
		}
	}
	if again, err := r.ivr.AcknowledgeForward(ctx, r.incident, "hc_1"); err != nil || again {
		t.Fatalf("the centre presses 1 later: %v %v", again, err)
	}
	d, err := r.console.ConsoleIncidentDetail(ctx, r.incident)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Forwards) != 1 || d.Forwards[0].AcknowledgedAt == nil || d.Forwards[0].Name == "" {
		t.Fatalf("the case shows %+v", d.Forwards)
	}
	var by []uuid.UUID
	for _, e := range d.Events {
		if e.Type == incident.EvForwardAcknowledged {
			if e.StaffID == nil {
				t.Fatal("the event does not say who heard it")
			}
			by = append(by, *e.StaffID)
		}
	}
	if len(by) != 1 || by[0] != staff {
		t.Fatalf("acknowledged by %v, want %v once", by, staff)
	}
	if gaps, err := r.ro.AuditGaps(ctx, began, time.Now().Add(time.Minute)); err != nil || len(gaps) != 0 {
		t.Fatalf("the ledger does not agree: %+v, %v", gaps, err)
	}
	r.noDrift(t)
}

// The first centre answers by phone after its time, when the next one has the
// request. Nobody calls the next one then, or sends it an SMS.
func TestALateAnswerStopsTheCallsToTheNextCentre(t *testing.T) {
	for name, late := range map[string]func(r *dispatchRig) (bool, error){
		"to a coordinator": func(r *dispatchRig) (bool, error) {
			return r.console.ConsoleAcknowledgeForward(t.Context(), r.incident, "hc_1", uuid.NewV7())
		},
		"by pressing 1": func(r *dispatchRig) (bool, error) { return r.ivr.AcknowledgeForward(t.Context(), r.incident, "hc_1") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newDispatchRig(t)
			ctx := t.Context()
			two := strings.NewReplacer(`"it-1"`, `"it-two"`, `lon: 32.5700}}`, `lon: 32.5700}, forwarding_enabled: true, phone: "+256000000002"}`).Replace(gazYAML)
			file, _, err := loadGaz(t, r.c, two)
			if err != nil {
				t.Fatal(err)
			}
			gaz := file.Version
			if _, err := r.dispatcher.RecordForward(ctx, r.incident, "hc_1", gaz, dispatchLogic); err != nil {
				t.Fatal(err)
			}
			if out, err := r.dispatcher.TimeOutForward(ctx, r.incident, "hc_1"); err != nil || !out {
				t.Fatal(out, err)
			}
			if _, err := r.dispatcher.RecordForward(ctx, r.incident, "hc_2", gaz, dispatchLogic); err != nil {
				t.Fatal(err)
			}
			due := func(want int) {
				t.Helper()
				if calls, err := r.ivr.DueForwardCalls(ctx, 50); err != nil || len(calls) != want {
					t.Fatalf("calls that are due: %+v, %v, want %d", calls, err, want)
				}
			}
			due(1)
			if ok, err := late(r); err != nil || !ok {
				t.Fatalf("the late answer: %v, %v", ok, err)
			}
			var said, named string
			if err := r.c.Superuser(t, pg.StoreOperational).QueryRow(ctx, `SELECT
				(SELECT string_agg(facility_id, ',') FROM op.forwards WHERE incident_id = $1 AND acknowledged_at IS NOT NULL),
				(SELECT string_agg(payload->>'facility', ',') FROM op.incident_events WHERE incident_id = $1 AND type = 'incident.forward_acknowledged')`,
				r.incident.String()).Scan(&said, &named); err != nil || said != "hc_1" || named != "hc_1" {
				t.Errorf("recorded for %q, and the log names %q: %v", said, named, err)
			}
			due(0) // or it would keep a place in every round
			if _, fresh, err := r.ivr.BeginForwardAttempt(ctx, r.incident, "hc_2", dispatch.ChannelVoice); err != nil || fresh {
				t.Errorf("the next centre is called: %v, %v", fresh, err)
			}
			if _, fresh, err := r.dispatcher.BeginForwardAttempt(ctx, r.incident, "hc_2", dispatch.ChannelSMS); err != nil || fresh {
				t.Errorf("the next centre gets an SMS: %v, %v", fresh, err)
			}
		})
	}
}

// Search finds a case by its reference, and a closed one too: the board does
// not show it.
func TestACaseIsFoundByItsReference(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	d, err := r.console.ConsoleIncidentDetail(ctx, r.incident)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.console.ConsoleCloseIncident(ctx, r.incident, "coordinator_closed", uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	if id, ok, err := r.console.ConsoleFindIncident(ctx, d.Incident.Reference); err != nil || !ok || id != r.incident {
		t.Fatalf("found %v %v %v, want %v", id, ok, err, r.incident)
	}
	if _, ok, err := r.console.ConsoleFindIncident(ctx, "0000000000"); err != nil || ok {
		t.Fatalf("a reference that nobody has: %v %v", ok, err)
	}
}

// The identity provider signs somebody out while their sign-in is on its way back.
// Whichever of the two is stored first, no session is left (0059).
func TestASignOutAlsoEndsASignInThatIsOnItsWay(t *testing.T) {
	c := pgtest.Cluster(t)
	ctx := bounded(t)
	s := storeAs(t, c, "op_session")
	owner := c.Owner(t, pg.StoreOperational)
	var n byte
	signIn := func(sid, subject string, began time.Time) error {
		n++
		hash, exp := bytes.Repeat([]byte{n}, 32), time.Now().Add(12*time.Hour)
		return s.ConsoleUpsertSession(ctx, hash, opstore.ConsoleSession{StaffID: uuid.NewV7(), Role: "coordinator",
			DisplayName: "Ada", Subject: subject, SID: sid, ExpiresAt: exp, IdleExpiresAt: exp, SignInBegan: began})
	}
	signOut := func(jti, sid, subject string) (int, error) {
		_, ended, err := s.ConsoleApplyBackchannelLogout(ctx, "https://idp.example.ug", jti, sid, subject, time.Now().Add(2*time.Minute))
		return ended, err
	}
	// A sign-in may take five minutes to come back. This one took almost all of them.
	longAgo := func() time.Time { return time.Now().Add(-290 * time.Second) }
	refused := func(sid, subject string, began time.Time) bool {
		t.Helper()
		err := signIn(sid, subject, began)
		if err != nil && !errors.Is(err, incident.ErrForbidden) {
			t.Fatal(err)
		}
		return err != nil
	}

	// Three sessions that no sign-out can name, because the ID token had no session ID.
	for _, subject := range []string{"ada", "grace", ""} {
		if err := signIn("", subject, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// The sign-out is first. It names a session, so the person's next one is not refused.
	if k, err := signOut("1", "s1", "ada"); err != nil || k != 1 {
		t.Errorf("a sign-out of one session ended %d of the sessions without an ID: %v", k, err)
	}
	if !refused("s1", "ada", longAgo()) || refused("s2", "ada", longAgo()) {
		t.Error("a sign-out of one session does not refuse exactly that one")
	}
	if !refused("", "ada", longAgo()) || refused("", "ada", time.Now().Add(6*time.Second)) || refused("", "grace", longAgo()) {
		t.Error("a sign-in without a session ID is not judged by its person and its start")
	}
	if k, err := signOut("no-subject", "s9", ""); err != nil || k != 0 {
		t.Errorf("a sign-out that names no person ended %d sessions without an ID: %v", k, err)
	}
	// The sign-in is first, but not stored yet. The sign-out waits, and finds it.
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT op.upsert_console_session_v2($1, $2, 'coordinator', 'Ada', 'ada', 's3', '', NULL, '', '{}',
		now() + interval '12 hours', now() + interval '12 hours')`, bytes.Repeat([]byte{99}, 32), uuid.NewV7().String()); err != nil {
		t.Fatal(err)
	}
	ended := make(chan int, 1)
	go func() {
		k, err := signOut("2", "s3", "ada")
		if err != nil {
			t.Error(err)
		}
		ended <- k
	}()
	waitForLockWaits(ctx, t, c, "op_session", 1)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if k := <-ended; k != 2 { // and the one without an ID
		t.Errorf("the sign-out ended %d sessions", k)
	}
	// A sign-out of the whole account names no session. It refuses what began before it.
	if k, err := signOut("3", "", "ada"); err != nil || k != 1 {
		t.Errorf("a sign-out of the account ended %d sessions: %v", k, err)
	}
	if !refused("s4", "ada", longAgo()) || !refused("s4", "ada", time.Time{}) || refused("s5", "grace", longAgo()) {
		t.Error("a sign-out of an account does not refuse exactly that person's sign-ins from before it")
	}
	var at time.Time
	if err := owner.QueryRow(ctx, "SELECT received_at FROM op.console_logout_jtis WHERE jti = '3'").Scan(&at); err != nil {
		t.Fatal(err)
	}
	// The clocks of two servers can differ by five seconds.
	if !refused("s6", "ada", at.Add(4*time.Second)) || refused("s6", "ada", at.Add(6*time.Second)) {
		t.Error("a sign-in that began after the sign-out is not judged by the five seconds")
	}
	// Four minutes later, one that began before the sign-out can still come back.
	if _, err := owner.Exec(ctx, "UPDATE op.console_logout_jtis SET received_at = received_at - interval '4 minutes'"); err != nil {
		t.Fatal(err)
	}
	if !refused("s7", "ada", longAgo()) || refused("s8", "ada", time.Now().Add(-3*time.Minute)) || !refused("s1", "ada", time.Now()) {
		t.Error("four minutes after the sign-out, the wrong sign-ins are refused")
	}
}

// The consoles show the age of a board by its time. One that was read before a change
// must not have a later time than the change, however long it took to read.
func TestABoardHasTheTimeOfWhatItShows(t *testing.T) {
	r := newDispatchRig(t)
	ctx := bounded(t)
	other := opdb.New(r.c.Superuser(t, pg.StoreOperational))
	tx, err := r.c.Owner(t, pg.StoreOperational).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE op.follow_ups IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	type read struct {
		board opstore.ConsoleBoardSnapshot
		err   error
	}
	slow := make(chan read, 1)
	go func() {
		b, err := r.console.ConsoleBoardSnapshot(ctx, false, 100)
		slow <- read{b, err}
	}()
	waitForLockWaits(ctx, t, r.c, "op_console", 1)
	// Nothing has finished since that read began, so only its own number tells the two apart.
	during, err := other.ConsoleBoardMoment(ctx)
	if err != nil {
		t.Fatal(err)
	}
	change := appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"triage_rule_error"}`, "").Event
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	old := <-slow
	if old.err != nil {
		t.Fatal(old.err)
	}
	fresh, err := r.console.ConsoleBoardSnapshot(ctx, false, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(old.board.Escalations) != 0 || len(fresh.Escalations) != 1 {
		t.Fatalf("the boards show %d and %d escalations", len(old.board.Escalations), len(fresh.Escalations))
	}
	if !old.board.ServerTime.Before(change.RecordedAt) || !fresh.ServerTime.After(change.RecordedAt) {
		t.Errorf("the change is of %s, and the boards of %s and %s", change.RecordedAt, old.board.ServerTime, fresh.ServerTime)
	}
	if old.board.Sequence <= 0 || old.board.Sequence >= during.Sequence || during.Sequence >= fresh.Sequence {
		t.Errorf("three boards, each read after the one before, have the numbers %d, %d and %d", old.board.Sequence, during.Sequence, fresh.Sequence)
	}
}

// Counts and overdue calls change with the time alone, so the consoles must know the
// newer one of two boards also when nothing was written between them.
func TestALaterBoardHasALargerNumberAlsoWhenNothingWasWritten(t *testing.T) {
	r := newDispatchRig(t)
	ctx := bounded(t)
	var last int64
	for i := range 20 {
		b, err := r.console.ConsoleBoardSnapshot(ctx, i%2 == 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		if b.Sequence <= last {
			t.Fatalf("board %d has number %d after %d", i, b.Sequence, last)
		}
		last = b.Sequence
	}
}

// The coordinators call back who is not known to have got an SMS. The query for that
// is in a runbook.
func TestTheRunbookFindsEachCallerWhoMayHaveNoSMS(t *testing.T) {
	page, err := os.ReadFile("../../../../docs/runbooks/sms-gateway-down.md")
	if err != nil {
		t.Fatal(err)
	}
	_, query, _ := strings.Cut(string(page), "```sql\n")
	query, _, found := strings.Cut(query, "```")
	if !found || !strings.Contains(query, "op.notice_attempts") {
		t.Fatalf("the first query of the runbook is another one: %s", query)
	}
	r := newDispatchRig(t)
	ctx := bounded(t)
	db := r.c.Superuser(t, pg.StoreOperational)
	if _, err := db.Exec(ctx, "INSERT INTO op.caller_notices (incident_id, kind, created_at) VALUES ($1, 'helper_on_the_way', now())", r.incident.String()); err != nil {
		t.Fatal(err)
	}
	const none = -time.Second
	for _, c := range []struct {
		status        string
		age           time.Duration
		report        string
		final         bool
		sinceReported time.Duration
		want          int
	}{
		{"failed", 0, "", false, none, 1},
		{"unknown", 0, "", false, none, 1},
		{"claimed", 50 * time.Second, "", false, none, 0},
		{"claimed", 70 * time.Second, "", false, none, 1},
		{"claimed", 110 * time.Minute, "", false, none, 1},
		{"claimed", 130 * time.Minute, "", false, none, 0},
		{"sent", 9 * time.Minute, "", false, none, 0},
		{"sent", 11 * time.Minute, "", false, none, 1},
		{"sent", 9 * time.Minute, "Buffered", false, time.Minute, 0},
		{"sent", 11 * time.Minute, "Buffered", false, time.Minute, 1},
		{"sent", time.Minute, "Success", true, 0, 0},
		{"sent", 11 * time.Minute, "Success", true, time.Minute, 0},
		{"sent", time.Minute, "Failed", true, 0, 1},
		{"sent", time.Minute, "Rejected", true, 0, 1},
		{"sent", time.Minute, "Expired", true, 0, 1},
		{"sent", time.Minute, "AbsentSubscriber", true, 0, 1},
		{"sent", 130 * time.Minute, "Failed", true, 110 * time.Minute, 1}, // sent before the outage
		{"sent", 150 * time.Minute, "Failed", true, 130 * time.Minute, 0},
	} {
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO op.notice_attempts (id, incident_id, kind, channel, status, claimed_at, settled_at, delivery_status, delivery_final, delivery_at)
			VALUES (uuidv7(), $1, 'helper_on_the_way', 'sms', $2, now() - $3 * interval '1 second', CASE WHEN $2 <> 'claimed' THEN now() END,
				nullif($4, ''), $5, CASE WHEN $6::float8 >= 0 THEN now() - $6::float8 * interval '1 second' END)`,
			r.incident.String(), c.status, c.age.Seconds(), c.report, c.final, c.sinceReported.Seconds()); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE op_readonly"); err != nil {
			t.Fatal(err)
		}
		if tag, err := tx.Exec(ctx, query); err != nil || tag.RowsAffected() != int64(c.want) {
			t.Errorf("%s for %s with the report %q (%s ago): %d callers, want %d: %v", c.status, c.age, c.report, c.sinceReported, tag.RowsAffected(), c.want, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
