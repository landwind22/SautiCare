//go:build integration

package opstore_test

import (
	"context"
	"encoding/json/v2"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"sautihealth.com/sauti/internal/audit"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
	"sautihealth.com/sauti/internal/responder"
)

// inLedger says how the changes of each table reach the ledger, or why they do
// not. "itself" is a table whose rows each have an entry (op.audit_gaps), and
// "logged" one with a trigger that writes to op.control_changes. A name without
// a schema is in op.
var inLedger = map[string]string{
	"incident_events":      "itself",
	"control_changes":      "itself",
	"console_audit_events": "itself",
	"reveal_log":           "itself",
	"dispatch_control_log": "itself",

	"responders":        "logged",
	"config_versions":   "logged",
	"bridge_calls":      "logged",
	"coordinator_calls": "logged",

	"incidents":            "a projection of incident_events",
	"event_keys":           "written with incident_events",
	"alerts":               "each change is an incident event",
	"assignments":          "each change is an incident event",
	"forwards":             "each change is an incident event",
	"caller_notices":       "each change is an incident event",
	"follow_ups":           "changed on the console only, which writes console_audit_events",
	"breach_register":      "changed on the console only, which writes console_audit_events",
	"dsr_requests":         "changed on the console only, which writes console_audit_events",
	"dispatch_control":     "each change is in dispatch_control_log",
	"availability":         "logged",
	"incident_transitions": "part of the schema: only a migration changes it",
	"key_periods":          "nothing writes it yet (M6)",
	"outbox":               "holds the entries",
	"alert_attempts":       "a message to one alert, not a decision",
	"notice_attempts":      "a message, not a decision",
	"forward_attempts":     "a message, not a decision",
	"sessions":             "personal data: the event session.started has the rest",
	"incident_identifiers": "personal data: the event has the rest",
	"ussd_steps":           "the answers are events",
	"responder_menu_pins":  "what a menu shows while it is open",
	"dispatch_timers":      "when the planner looks again",
	"availability_clock":   "a counter",
	"console_sessions":     "who is signed in now: the console logs each sign-in",
	"console_pending_auth": "a sign-in that is not finished",
	"console_logout_jtis":  "a sign-out that was used",
	"gazetteer_versions":   "frozen when config_versions names it",
	"wards":                "frozen with its gazetteer version",
	"ward_zones":           "frozen with its gazetteer version",
	"landmarks":            "frozen with its gazetteer version",
	"landmark_aliases":     "frozen with its gazetteer version",
	"stages":               "frozen with its gazetteer version",
	"facilities":           "frozen with its gazetteer version",
	"dispatch_hubs":        "frozen with its gazetteer version",

	"public.schema_migrations": "holds the checksum of each migration",
}

// F-45: a table added later fails this test until somebody decides whether the
// ledger must tell who changed it.
func TestEveryTableReachesTheLedgerOrSaysWhyNot(t *testing.T) {
	c := pgtest.Cluster(t)
	rows, err := c.Owner(t, pg.StoreOperational).Query(pgtest.Context(t), `SELECT CASE n.nspname WHEN 'op' THEN '' ELSE n.nspname || '.' END || c.relname,
		EXISTS (SELECT 1 FROM pg_trigger g JOIN pg_proc p ON p.oid = g.tgfoid WHERE g.tgrelid = c.oid AND p.proname LIKE 'log\_%'),
		EXISTS (SELECT 1 FROM pg_trigger g WHERE g.tgrelid = c.oid AND g.tgname LIKE '%truncate%' AND g.tgtype & 32 <> 0)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname IN ('op', 'public') AND c.relkind IN ('r', 'p') AND NOT c.relispartition`)
	if err != nil {
		t.Fatal(err)
	}
	var name string
	var logged, kept bool
	seen := map[string]bool{}
	if _, err := pgx.ForEachRow(rows, []any{&name, &logged, &kept}, func() error {
		seen[name] = true
		if how, ok := inLedger[name]; !ok {
			t.Errorf("%s: say how its changes reach the ledger, or why they do not", name)
		} else if logged != (how == "logged") {
			t.Errorf("%s: %q, but a log trigger: %v", name, how, logged)
		} else if (logged || how == "itself") && !kept {
			t.Errorf("%s can be emptied with TRUNCATE, which leaves no entry", name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name := range inLedger {
		if !seen[name] {
			t.Errorf("%s: no such table", name)
		}
	}
}

// changes returns the control changes that began after the first n, as "type
// payload" with the IDs left out.
func changes(t *testing.T, c *pgtest.TestCluster, n int) []string {
	t.Helper()
	rows, err := c.Owner(t, pg.StoreOperational).Query(pgtest.Context(t), `SELECT type || ' ' || (payload - ARRAY['responder', 'call', 'from', 'until'])::text ||
		CASE WHEN incident_id IS NULL THEN '' ELSE ' about an incident' END FROM op.control_changes ORDER BY recorded_at, id OFFSET $1`, n)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// F-44, F-45: whoever makes a control change, by whatever way, the ledger gets
// an entry (pgtest checks that at the end of every test). It names what changed
// and shows no name and no number.
func TestControlChangesAreLogged(t *testing.T) {
	r := newDispatchRig(t)
	ctx, owner := pgtest.Context(t), r.c.Owner(t, pg.StoreOperational)
	vht := r.responder(t, responder.RoleVHT) // sets themselves on duty too
	soon := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	do := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	do("the same gates again", r.console.SetGates(ctx, vht, responder.Gates{CertifiedAt: gate(t, owner, vht, "certified_at"),
		InsuredUntil: gate(t, owner, vht, "insured_until"), KitOK: true, Status: responder.StatusActive}))
	do("gates", r.console.SetGates(ctx, vht, responder.Gates{CertifiedAt: gate(t, owner, vht, "certified_at"), InsuredUntil: &soon,
		KitOK: false, Status: responder.StatusActive}))
	_, err := r.console.SetAvailability(ctx, vht, false, "console")
	do("duty", err)
	_, err = owner.Exec(ctx, "UPDATE op.responders SET phone_ct = '\\x00', kit_ok = true, skills = '{Jane Doe}' WHERE id = $1", vht)
	do("a hand in the table", err)
	_, err = r.console.SetAvailability(ctx, vht, true, "ussd") // whatever source it names
	do("duty", err)
	reminded, err := r.dispatcher.ClaimAvailabilityReminders(ctx, 24*time.Hour, 10) // no change of duty
	if do("reminder", err); len(reminded) == 0 {
		t.Fatal("nobody was reminded")
	}
	_, err = r.intake.AcceptAlert(ctx, r.issue(t, r.incident, vht, responder.RoleVHT).AlertID, vht)
	do("accept", err)
	_, err = owner.Exec(ctx, "DELETE FROM op.availability WHERE responder_id = $1 AND source = 'ussd' AND upper(period) > now()", vht)
	do("a hand in the duty table", err)
	call, err := r.ivr.BeginBridgeCall(ctx, r.incident, dispatch.BridgeByVHT)
	do("bridge", err)
	do("answered", r.ivr.BridgeCallAnswered(ctx, call))
	for range 2 { // the second end changes nothing
		do("bridge", r.ivr.FinishBridgeCall(ctx, call, "connected"))
	}
	appendEv(t, r.intake, r.incident, incident.EvEscalated, `{"reason":"triage_rule_error"}`, "")
	calls, err := r.ivr.ClaimCoordinatorCalls(ctx, 2*time.Minute, 10)
	do("claim", err)
	for range 2 { // each one is somebody's act
		do("acknowledge", r.ivr.AcknowledgeCoordinatorCall(ctx, r.incident, calls[0].Seq))
	}
	_, err = owner.Exec(ctx, `INSERT INTO op.config_versions (kind, version, fingerprint) VALUES ('Jane.Doe', 'Jane.Doe', 'Jane.Doe'); DELETE FROM op.config_versions WHERE kind = 'Jane.Doe'`)
	do("config", err)
	_, err = owner.Exec(ctx, `UPDATE op.responders SET ward = 'jane.doe';
		INSERT INTO op.bridge_calls (id, incident_id, initiated_by, ended_at, result) SELECT uuidv7(), incident_id, 'transporter', now(), 'failed' FROM op.coordinator_calls`)
	do("a hand in the ward and a bridge call", err)
	_, err = owner.Exec(ctx, `UPDATE op.coordinator_calls SET calls = calls;
		UPDATE op.coordinator_calls SET acknowledged_at = NULL;
		UPDATE op.coordinator_calls SET acked_seq = 0, last_call_at = now();
		UPDATE op.coordinator_calls SET last_call_at = NULL;
		UPDATE op.coordinator_calls SET calls = 7;
		UPDATE op.coordinator_calls SET acknowledged_at = now(), calls = 5;
		UPDATE op.coordinator_calls SET acknowledged_at = NULL, last_call_at = now() + interval '1 second'`)
	do("a hand in the calls", err)
	left, err := r.ivr.BeginBridgeCall(ctx, r.incident, dispatch.BridgeByCaller)
	do("bridge", err)
	do("answered", r.ivr.BridgeCallAnswered(ctx, left))
	for _, sql := range []string{"DELETE FROM op.bridge_calls", "DELETE FROM op.coordinator_calls",
		"UPDATE op.bridge_calls SET result = 'failed' WHERE ended_at IS NOT NULL",
		"UPDATE op.bridge_calls SET answered_at = now() WHERE ended_at IS NULL", "UPDATE op.bridge_calls SET started_at = now() WHERE ended_at IS NULL",
		"UPDATE op.bridge_calls SET initiated_by = 'transporter' WHERE ended_at IS NULL", "UPDATE op.bridge_calls SET incident_id = uuidv7()",
		"UPDATE op.coordinator_calls SET incident_id = uuidv7()", "UPDATE op.availability SET responder_id = uuidv7()", "UPDATE op.responders SET id = uuidv7()"} {
		if _, err := owner.Exec(ctx, sql); pgCode(err) != "SA403" {
			t.Errorf("%s: %v, want SA403", sql, err)
		}
	}

	got := changes(t, r.c, 0)
	want := []string{
		`config.published {"by": "op_owner", "fingerprint": "sha256:*"}`,
		`responder.registered {"by": "op_console", "now": {*"ward": "*", *"kit_ok": true*}, "changed": [*"name_ct"*"phone_ct"*]}`,
		`responder.duty_set {"by": "op_intake", "change": "insert", "source": "ussd"}`,
		`responder.changed {"by": "op_console", "now": {"kit_ok": false, "insured_until": "2030-01-02T03:04:05+00:00"}, "changed": ["insured_until", "kit_ok"]}`,
		`responder.duty_set {"by": "op_console", "change": "update", "source": "ussd"}`,
		`responder.changed {"by": "op_owner", "now": {"kit_ok": true}, "changed": ["kit_ok", "phone_ct", "skills"]}`,
		`responder.duty_set {"by": "op_console", "change": "insert", "source": "ussd"}`,
		`responder.duty_set {"by": "op_owner", "change": "delete", "source": "ussd"}`,
		`bridge.call_started {"by": "op_ivr", "party": "vht"} about an incident`,
		`bridge.call_ended {"by": "op_ivr", "party": "vht", "result": "connected"} about an incident`,
		`coordinator.call_started {"by": "op_ivr", "seq": *} about an incident`,
		`coordinator.acknowledged {"by": "op_ivr", "seq": *, "again": false} about an incident`,
		`coordinator.acknowledged {"by": "op_ivr", "seq": *, "again": true} about an incident`,
		`config.published {"by": "op_owner", "fingerprint": "(no sha256)"}`,
		`config.withdrawn {"by": "op_owner", "fingerprint": "(no sha256)"}`,
		`responder.changed {"by": "op_owner", "now": {}, "changed": ["ward"]}`,
		`bridge.call_started {"by": "op_owner", "party": "transporter"} about an incident`,
		`bridge.call_ended {"by": "op_owner", "party": "transporter", "result": "failed"} about an incident`,
		`coordinator.changed {"by": "op_owner", "seq": *, "acked": *} about an incident`,
		`coordinator.call_started {"by": "op_owner", "seq": *} about an incident`,
		`coordinator.changed {"by": "op_owner", "seq": *, "acked": 0} about an incident`,
		`coordinator.changed {"by": "op_owner", "seq": *, "acked": 0} about an incident`,
		`coordinator.changed {"by": "op_owner", "seq": *, "acked": 0} about an incident`,
		`coordinator.acknowledged {"by": "op_owner", "seq": 0, "again": true} about an incident`,
		`coordinator.changed {"by": "op_owner", "seq": *, "acked": 0} about an incident`,
		`coordinator.call_started {"by": "op_owner", "seq": *} about an incident`,
		`coordinator.changed {"by": "op_owner", "seq": *, "acked": 0} about an incident`,
		`bridge.call_started {"by": "op_ivr", "party": "caller"} about an incident`,
	}
	for i := range max(len(got), len(want)) {
		if i >= len(got) || i >= len(want) || !regexp.MustCompile("^"+strings.ReplaceAll(regexp.QuoteMeta(want[i]), `\*`, ".*")+"$").MatchString(got[i]) {
			t.Fatalf("change %d:\n got %q\nwant %q", i, got[min(i, len(got)):], want[min(i, len(want)):])
		}
	}
	for what, sql := range map[string]string{
		"rows that show a name or number": `SELECT payload::text FROM op.control_changes WHERE payload::text ~* '"(name_ct|phone_ct|[a-z_]*phone_mac)":|jane'`,
		// Programs can read the outbox, and not the log.
		"entries that show which responder": `SELECT o.payload::text FROM op.outbox o JOIN op.control_changes c ON c.id = (o.payload->>'event_id')::uuid
			WHERE strpos(o.payload::text, c.payload->>'responder') > 0`,
		// It is kept for years longer than the records it tells about (ADR-0072), so it
		// must not hold one of them back.
		"foreign keys to records that go before it": "SELECT conname::text FROM pg_constraint WHERE conrelid = 'op.control_changes'::regclass AND contype = 'f'",
		"roles that can read the history of each responder": `SELECT rolname::text FROM pg_roles WHERE NOT rolsuper AND rolname <> 'op_owner' AND rolname !~ '^pg_'
			AND has_any_column_privilege(oid, 'op.control_changes', 'SELECT')`,
	} {
		rows, err := owner.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		if bad, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(bad) > 0 {
			t.Errorf("%s: %q, %v", what, bad, err)
		}
	}
}

func gate(t *testing.T, owner *pgx.Conn, id [16]byte, column string) *time.Time {
	t.Helper()
	var at time.Time
	if err := owner.QueryRow(pgtest.Context(t), "SELECT "+pgx.Identifier{column}.Sanitize()+" FROM op.responders WHERE id = $1", id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return &at
}

// F-47: nobody changes or removes what was recorded, not even the owner of the
// tables, unless they take the trigger off first. Only the owner can do that.
func TestTheRecordsCannotBeChanged(t *testing.T) {
	c := pgtest.Cluster(t)
	ctx, owner := pgtest.Context(t), c.Owner(t, pg.StoreOperational)
	if _, err := storeAs(t, c, "op_intake").OpenIncident(ctx, openParams(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `INSERT INTO op.config_versions (kind, version, fingerprint) VALUES ('test', 'v1', 'sha256:00');
		CREATE TABLE op.incident_events_y2001m01 PARTITION OF op.incident_events FOR VALUES FROM ('2001-01-01 00:00+00') TO ('2001-02-01 00:00+00');
		SELECT op.ensure_event_partitions(3)`); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		"UPDATE op.incident_events SET seq = seq",
		"DELETE FROM op.incident_events",
		"TRUNCATE op.incident_events",
		"TRUNCATE op.incident_events_default",
		"TRUNCATE op.incident_events_y2001m01", // made by hand, and protected by the relay's daily call
		"UPDATE op.control_changes SET type = type",
		"DELETE FROM op.control_changes",
		"TRUNCATE op.control_changes",
		"TRUNCATE op.config_versions CASCADE",
		"TRUNCATE op.coordinator_calls",
		"DELETE FROM op.outbox",
		"TRUNCATE op.outbox",
		"UPDATE op.outbox SET payload = '{}'",
		"UPDATE op.outbox SET payload = '{}', delivered_at = now()",
		"UPDATE op.outbox SET created_at = now(), delivered_at = now()",
	} {
		if _, err := owner.Exec(ctx, sql); pgCode(err) != "SA403" {
			t.Errorf("the owner: %s: %v, want SA403", sql, err)
		}
	}
	// The relay still delivers, once.
	relay := storeAs(t, c, "op_relay")
	batch, err := relay.Claim(ctx, audit.TopicAudit, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Abort(ctx) // or the pool never closes
	if len(batch.Rows()) == 0 {
		t.Fatal("no row to deliver")
	}
	row := batch.Rows()[0].ID
	if err := batch.Complete(ctx, []uuid.UUID{row}); err != nil {
		t.Fatalf("the relay cannot mark a row as delivered: %v", err)
	}
	for _, sql := range []string{"UPDATE op.outbox SET delivered_at = now() WHERE id = $1", "UPDATE op.outbox SET delivered_at = NULL WHERE id = $1"} {
		if _, err := owner.Exec(ctx, sql, [16]byte(row)); pgCode(err) != "SA403" {
			t.Errorf("a delivered row: %s: %v, want SA403", sql, err)
		}
	}
	for _, role := range pg.StoreOperational.RuntimeRoles() {
		conn := pgtest.Connect(t, c.DSN(pg.StoreOperational, role))
		for _, sql := range []string{
			"ALTER TABLE op.incident_events DISABLE TRIGGER append_only",
			"ALTER TABLE op.outbox DISABLE TRIGGER no_delete",
			"ALTER TABLE op.control_changes DISABLE TRIGGER ALL",
			"DROP TRIGGER append_only ON op.incident_events",
			"SET session_replication_role = replica",
			"SET ROLE op_owner",
			"INSERT INTO op.control_changes (type, payload) VALUES ('responder.changed', '{}')",
			"SELECT op.log_change('responder.changed', NULL, '{}')",
		} {
			if _, err := conn.Exec(ctx, sql); pgCode(err) != "42501" {
				t.Errorf("%s: %s: %v, want 42501", role, sql, err)
			}
		}
	}
}

// No role that a program uses may become an owner, make roles, or read past the
// rules of a table. The roles come from the catalogue, so a new one is covered.
func TestNoRuntimeRoleHasAnOwnersPowers(t *testing.T) {
	c := pgtest.Cluster(t)
	var bad []string
	if err := c.Superuser(t, pg.StoreOperational).QueryRow(pgtest.Context(t), `SELECT coalesce(array_agg(r.rolname::text), '{}')
		FROM pg_roles r WHERE r.rolname ~ '^(op|audit|an|lk|md)_' AND r.rolname NOT IN ('op_owner', 'audit_owner', 'an_owner', 'lk_owner', 'md_owner')
		  AND (r.rolsuper OR r.rolcreaterole OR r.rolbypassrls OR r.rolreplication OR EXISTS (SELECT 1 FROM pg_roles o
		       WHERE o.rolname IN ('op_owner', 'audit_owner', 'an_owner', 'lk_owner', 'md_owner') AND pg_has_role(r.oid, o.oid, 'MEMBER')))`).Scan(&bad); err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Errorf("these roles have more power than a program needs: %v", bad)
	}
}

// F-47: the owner takes the trigger off and rewrites the records. The check
// names each one, and shows no payload.
func TestAuditGapsFindsARewrittenRecord(t *testing.T) {
	r := newDispatchRig(t)
	ctx, owner := pgtest.Context(t), r.c.Owner(t, pg.StoreOperational)
	for _, flag := range []string{"one", "two", "three", "four", "five", "six", "seven"} {
		appendEv(t, r.intake, r.incident, incident.EvFlagged, `{"flag":"`+flag+`"}`, "")
	}
	began, now, err := r.ro.AuditSpan(ctx)
	if err != nil || began.IsZero() || !began.Before(now) {
		t.Fatalf("span %v to %v, %v", began, now, err)
	}
	to := now.Add(time.Minute)
	if gaps, err := r.ro.AuditGaps(ctx, began, to); err != nil || len(gaps) != 0 {
		t.Fatalf("a store that nobody touched: %v %v", gaps, err)
	}
	var ids [][16]byte
	if err := owner.QueryRow(ctx, "SELECT array_agg(id ORDER BY seq) FROM op.incident_events WHERE type = 'incident.flagged'").Scan(&ids); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		sql string
		id  [16]byte
	}{
		{"UPDATE op.incident_events SET payload = '{\"flag\":\"other\"}' WHERE id = $1", ids[0]},
		{"UPDATE op.incident_events SET recorded_at = recorded_at - interval '1 second' WHERE id = $1", ids[1]},
		{"DELETE FROM op.incident_events WHERE id = $1", ids[2]},
		{"UPDATE op.incident_events SET recorded_at = 'infinity' WHERE id = $1", ids[3]},
		{"UPDATE op.incident_events SET recorded_at = '-infinity' WHERE id = $1", ids[4]},
		// An entry with an ID of another version, before all others.
		{`INSERT INTO op.outbox (id, topic, payload)
			SELECT overlay((op.id_from(clock_timestamp() - interval '3 days'))::text PLACING '4' FROM 15 FOR 1)::uuid, 'audit', '{}'
			  FROM op.incident_events WHERE id = $1`, ids[0]},
		// An event that somebody writes past the write path has no entry.
		{`INSERT INTO op.incident_events (incident_id, seq, type, actor_kind, payload, idem_key)
			VALUES ($1, 1000, 'incident.escalated', 'system', '{"reason":"test"}', 'by-hand')`, r.incident},
		// Nor does one whose entry is gone, here a gazetteer that was published, or names no ID that can be read.
		{"DELETE FROM op.outbox WHERE payload ->> 'event_type' = 'config.published' AND id <> $1", ids[0]},
		{`UPDATE op.outbox SET payload = payload || '{"event_id":"Jane Doe","incident_id":"Jane Doe","staff_id":"Jane Doe"}' WHERE payload ->> 'event_id' = $1::uuid::text`, ids[5]},
		{`INSERT INTO op.outbox (id, topic, payload)
			SELECT uuidv7(), 'audit', jsonb_build_object('occurred_at', recorded_at) FROM op.incident_events WHERE id = $1`, ids[0]}, // no type
		{`UPDATE op.outbox SET payload = payload || '{"occurred_at":"Jane Doe"}' WHERE payload ->> 'event_id' = $1::uuid::text`, ids[6]},
	} {
		if _, err := pgtest.Rewrite(ctx, owner, change.sql, change.id); err != nil {
			t.Fatal(err)
		}
	}
	if again, _, err := r.ro.AuditSpan(ctx); err != nil || !again.Before(now.Add(-72*time.Hour)) {
		t.Errorf("the span begins at %v, %v", again, err)
	}
	gaps, err := r.ro.AuditGaps(ctx, began, to)
	if err != nil {
		t.Fatal(err)
	}
	misdated, err := r.ro.AuditMisdated(ctx)
	if err != nil || len(misdated) != 2 || misdated[0].ID != ids[4] || misdated[1].ID != ids[3] || misdated[0].Problem != audit.GapMisdated {
		t.Errorf("misdated: %v %v", misdated, err)
	}
	var untyped [16]byte // it has no ID of a record: its own is named
	if err := owner.QueryRow(ctx, "SELECT id FROM op.outbox WHERE payload ? 'occurred_at' AND NOT payload ? 'event_type'").Scan(&untyped); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(gaps, func(g audit.Gap) bool { return g.ID == untyped && g.EventType == "" }) {
		t.Errorf("the entry without a type is not named: %v", gaps)
	}
	var got []string
	for _, g := range gaps {
		got = append(got, g.Problem+" "+g.EventType)
	}
	slices.Sort(got)
	want := []string{audit.GapChanged + " incident.flagged", audit.GapChanged + " incident.flagged", audit.GapNoRecord + " incident.flagged",
		audit.GapNoRecord + " incident.flagged", audit.GapNoRecord + " incident.flagged", audit.GapNoRecord + " ",
		audit.GapNoEntry + " config.published", audit.GapNoEntry + " incident.escalated",
		audit.GapNoEntry + " incident.flagged", audit.GapNoRecord + " incident.flagged", // the entry names no ID
		audit.GapNoEntry + " incident.flagged"} // the entry has no time
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("gaps\n got %q\nwant %q", got, want)
	}
	// A record of no time at all, alone in the store, does not make the check begin in the year 1.
	for _, sql := range []string{"DELETE FROM op.outbox WHERE id <> $1", "DELETE FROM op.incident_events WHERE id <> $1", "DELETE FROM op.control_changes WHERE id <> $1"} {
		if _, err := pgtest.Rewrite(ctx, owner, sql, ids[3]); err != nil {
			t.Fatal(err)
		}
	}
	if began, now, err := r.ro.AuditSpan(ctx); err != nil || !began.Equal(now) {
		t.Errorf("the span is %v to %v, %v; want none", began, now, err)
	}
}

// An entry fits its record if its ID was made up to an hour before or after it, to
// the millisecond, whatever the ID's version. It fits none if it does not say which: its own ID is no proof.
func TestAnEntryFitsTheRecordThatItNames(t *testing.T) {
	r := newDispatchRig(t)
	ctx, owner := pgtest.Context(t), r.c.Owner(t, pg.StoreOperational)
	for _, tc := range []struct {
		key, entryID, leftOut string
		want                  []string
	}{
		{"an hour later", "op.id_from(r.recorded_at + interval '1 hour')", "", nil},
		{"an hour earlier", "overlay(op.id_from(r.recorded_at - interval '1 hour')::text PLACING '0' FROM 15 FOR 1)::uuid", "", nil}, // of no version
		{"no event ID", "r.id", "event_id", []string{audit.GapChanged}},
	} {
		if _, err := pgtest.Rewrite(ctx, owner, `WITH r AS (
				INSERT INTO op.incident_events (id, incident_id, seq, type, actor_kind, payload, idem_key, recorded_at)
				VALUES (op.id_from(now() - interval '2 hours'), $1, 1000 + length($2), 'incident.escalated', 'system', '{"reason":"test"}', $2, date_trunc('milliseconds', now() - interval '2 hours') + interval '455 microseconds')
				RETURNING *)
			INSERT INTO op.outbox (id, topic, payload)
			SELECT `+tc.entryID+`, 'audit', jsonb_build_object('event_id', r.id, 'occurred_at', r.recorded_at, 'event_type', r.type, 'incident_id', r.incident_id,
				'staff_id', r.staff_id, 'logic_version', r.logic_version, 'payload_sha256', op.payload_sum(r.payload_salt, r.payload)) - $3 FROM r`, r.incident, tc.key, tc.leftOut); err != nil {
			t.Fatal(err)
		}
		var id [16]byte
		var at time.Time
		if err := owner.QueryRow(ctx, "SELECT id, recorded_at FROM op.incident_events WHERE idem_key = $1", tc.key).Scan(&id, &at); err != nil {
			t.Fatal(err)
		}
		gaps, err := r.ro.AuditGaps(ctx, at, at.Add(time.Microsecond))
		var got []string
		for _, g := range gaps {
			if g.ID == id {
				got = append(got, g.Problem)
			}
		}
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, %v; want %q", tc.key, got, err, tc.want)
		}
	}
}

// sautictl verify-coverage shows no type that internal/audit does not know. That
// list has every type of an incident event, and every one that a function of the
// database writes for the console or for the log of control changes.
func TestTheCheckKnowsEveryTypeThatSautiWrites(t *testing.T) {
	c := pgtest.Cluster(t)
	rows, err := c.Owner(t, pg.StoreOperational).Query(pgtest.Context(t), `SELECT DISTINCT m[1] FROM pg_proc p
		CROSS JOIN LATERAL regexp_matches(p.prosrc, '''([a-z_]+\.[a-z_]+)''', 'g') m
		WHERE p.pronamespace = 'op'::regnamespace AND p.prosrc ~ '(enqueue_console_audit|log_change)\('`)
	if err != nil {
		t.Fatal(err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(types) < 23 {
		t.Fatalf("found only %v, %v", types, err)
	}
	for _, e := range incident.EventTypes() {
		types = append(types, string(e))
	}
	for _, name := range types {
		if !audit.KnownType(name) {
			t.Errorf("internal/audit does not know %s", name)
		}
	}
}

// The search for a poison row's record looks in every log that the check compares.
func TestTheSearchForARecordKnowsEveryLog(t *testing.T) {
	c := pgtest.Cluster(t)
	var compared, searched []string
	if err := c.Owner(t, pg.StoreOperational).QueryRow(pgtest.Context(t), `SELECT
			(SELECT array_agg(DISTINCT m[1]) FROM regexp_matches(pg_get_viewdef('op.audit_records'::regclass), 'FROM (?:op\.)?(\w+)', 'g') m),
			(SELECT array_agg(DISTINCT m[1]) FROM pg_proc p CROSS JOIN LATERAL regexp_matches(p.prosrc, 'FROM op\.(\w+) WHERE xmin = o\.xmin', 'g') m
			  WHERE p.oid = 'op.written_with(uuid)'::regprocedure)`).Scan(&compared, &searched); err != nil {
		t.Fatal(err)
	}
	if len(compared) != 5 || !slices.Equal(compared, searched) {
		t.Errorf("the check compares %v, and the search looks in %v", compared, searched)
	}
}

// F-47: the outbox refuses a correction. The runbook's script makes the entry of a
// poison row again from its record, and protects the outbox again.
func TestTheRunbookCorrectsAPoisonRow(t *testing.T) {
	doc, err := os.ReadFile("../../../../docs/runbooks/outbox-poison-row.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)```sql\n(.*?)```").FindAllSubmatch(doc, -1)
	if len(m) != 2 {
		t.Fatalf("the runbook has %d scripts, want the search and the correction", len(m))
	}
	c := pgtest.Cluster(t)
	ctx, owner := pgtest.Context(t), c.Owner(t, pg.StoreOperational)
	s := storeAs(t, c, "op_intake")
	o, err := s.OpenIncident(ctx, openParams(t))
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.OpenIncident(ctx, openParams(t))
	if err != nil {
		t.Fatal(err)
	}
	entry := func(incident uuid.UUID) (id, payload string) {
		t.Helper()
		if err := owner.QueryRow(ctx, "SELECT id::text, payload::text FROM op.outbox WHERE payload ->> 'incident_id' = $1", incident.String()).Scan(&id, &payload); err != nil {
			t.Fatal(err)
		}
		return id, payload
	}
	row, good := entry(o.IncidentID)
	second, others := entry(other.IncidentID)
	rewrite := func(sql string, args ...any) {
		t.Helper()
		if _, err := pgtest.Rewrite(ctx, owner, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// A record and its row are of one transaction. If that wrote several records, the
	// search gives them all, whatever their times.
	search := func(id string) []map[string]any {
		t.Helper()
		rows, err := owner.Query(ctx, strings.ReplaceAll(string(m[0][1]), "<outbox_id>", id))
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowToMap)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	for id, want := range map[string]uuid.UUID{row: o.EventID, second: other.EventID} {
		if found := search(id); len(found) != 1 || found[0]["id"] != [16]byte(want) || found[0]["type"] != "session.started" {
			t.Errorf("the search finds %v; want the record %s", found, want)
		}
	}
	rewrite(`WITH r AS (UPDATE op.incident_events SET seq = seq WHERE id = $2), far AS (
			INSERT INTO op.incident_events (recorded_at, incident_id, seq, type, actor_kind, payload, idem_key)
			SELECT now() + interval '5 minutes', incident_id, 1002, 'incident.escalated', 'system', '{"reason":"test"}', 'far' FROM op.incident_events WHERE id = $2)
		UPDATE op.outbox SET payload = payload WHERE id = $1`, row, o.EventID)
	if found := search(row); len(found) != 2 {
		t.Errorf("the search finds %v; want both records of the transaction", found)
	}
	rewrite("DELETE FROM op.incident_events WHERE idem_key = 'far'")
	// A record of the same moment that has no entry is not this row's.
	rewrite(`INSERT INTO op.incident_events (incident_id, seq, type, actor_kind, payload, idem_key) VALUES ($1, 1000, 'incident.escalated', 'system', '{"reason":"test"}', 'by-hand')`, other.IncidentID)
	var seen string // the transaction, when a person compared the row with its record
	correct := func(row string) error {
		return pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error { // as sautictl migrate does
			_, err := tx.Exec(ctx, strings.NewReplacer("<outbox_id>", row, "<record_id>", o.EventID.String(), "<tx>", seen).Replace(string(m[1][1])))
			return err
		})
	}
	const broken = "UPDATE op.outbox SET payload = $2 WHERE id = $1"
	poison := func(sql string, args ...any) { // in one transaction with the record, as a faulty producer
		t.Helper()
		rewrite("WITH r AS (UPDATE op.incident_events SET seq = seq WHERE id = '"+o.EventID.String()+"') "+sql, args...)
		if err := owner.QueryRow(ctx, "SELECT xmin::text FROM op.incident_events WHERE id = $1", o.EventID).Scan(&seen); err != nil {
			t.Fatal(err)
		}
	}
	for name, payload := range map[string]string{
		"a row without its hash":      `{"event_id":"` + o.EventID.String() + `"}`,
		"the hash of another entry's": others,
	} {
		poison(broken, row, payload)
		if err := correct(row); pgCode(err) != "P0001" {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
	var sum string
	if err := owner.QueryRow(ctx, "SELECT $1::jsonb ->> 'payload_sha256'", good).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	// A faulty producer gave the row the hash of another record that has no entry.
	rewrite(broken, row, `{}`)
	poison("UPDATE op.outbox SET payload = (SELECT jsonb_build_object('payload_sha256', op.payload_sum(payload_salt, payload)) FROM op.incident_events WHERE idem_key = 'by-hand') WHERE id = $1", row)
	if err := correct(row); pgCode(err) != "P0001" {
		t.Errorf("the hash of another record without an entry: %v, want a refusal", err)
	}
	upper := strings.ToUpper(o.EventID.String()) // the relay accepts it so
	rewrite(broken, second, strings.ReplaceAll(good, o.EventID.String(), upper))
	poison(broken, row, `{"payload_sha256":"`+sum+`"}`)
	if err := correct(row); pgCode(err) != "P0001" {
		t.Errorf("a record that another entry names as %s: %v, want a refusal", upper, err)
	}
	rewrite(broken, second, others)
	theirs := `{"payload_sha256":"` + sum + `","event_id":"` + other.EventID.String() + `","occurred_at":"never","more":"x"}`
	rewrite(broken, row, theirs)
	if err := correct(row); pgCode(err) != "P0001" {
		t.Errorf("a row that was changed after its record: %v, want a refusal", err)
	}
	poison(broken, row, theirs)
	before := seen
	poison(broken, row, theirs)
	compared := seen
	if seen = before; pgCode(correct(row)) != "P0001" {
		t.Error("a row and a record that were changed together after the comparison: want a refusal")
	}
	seen = compared
	if err := correct(uuid.NewV7().String()); err != nil {
		t.Errorf("a database without the row, which the migration meets too: %v", err)
	}
	if _, err := owner.Exec(ctx, "UPDATE op.outbox SET payload = '{}'"); pgCode(err) != "SA403" {
		t.Errorf("after these: %v, want SA403", err)
	}
	const twice = `INSERT INTO op.incident_events (id, recorded_at, incident_id, seq, type, actor_kind, payload_salt, payload, idem_key)
		SELECT id, recorded_at + interval '1 second', incident_id, 1001, type, 'system', payload_salt, payload, 'twice' FROM op.incident_events WHERE id = $1`
	rewrite(twice, o.EventID)
	if err := correct(row); pgCode(err) != "P0001" {
		t.Errorf("two records of one ID: %v, want a refusal", err)
	}
	rewrite("DELETE FROM op.incident_events WHERE idem_key = 'twice'")
	if err := correct(row); err != nil {
		t.Fatalf("the script: %v", err)
	}
	if err := correct(row); pgCode(err) != "P0001" {
		t.Errorf("the script again, before the relay has the row: %v, want a refusal", err)
	}
	var now string
	if err := owner.QueryRow(ctx, "SELECT payload::text FROM op.outbox WHERE id = $1", row).Scan(&now); err != nil || now != good {
		t.Errorf("the entry is\n%s\nwant\n%s (%v)", now, good, err)
	}
	if _, err := owner.Exec(ctx, "UPDATE op.outbox SET payload = '{}'"); pgCode(err) != "SA403" {
		t.Errorf("after the script: %v, want SA403", err)
	}
	// A good row, but its ID is of two hours ago.
	var odd string
	poison("UPDATE op.outbox SET id = uuidv7(interval '-2 hours') WHERE id = $1", row)
	if err := owner.QueryRow(ctx, "SELECT min(id::text) FROM op.outbox").Scan(&odd); err != nil {
		t.Fatal(err)
	}
	if err := correct(odd); pgCode(err) != "P0001" {
		t.Errorf("a row whose ID is of another time: %v, want a refusal", err)
	}
	poison("UPDATE op.outbox SET id = $2 WHERE id = $1", odd, row)
	batch, err := storeAs(t, c, "op_relay").Claim(ctx, audit.TopicAudit, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Abort(ctx)
	if err := batch.Complete(ctx, []uuid.UUID{uuid.MustParse(row)}); err != nil {
		t.Fatal(err)
	}
	if err := correct(row); pgCode(err) != "P0001" {
		t.Errorf("a row that is delivered: %v, want a refusal", err)
	}
}

// The runbook moves events out of the DEFAULT partition. The script is run as it
// is written there.
func TestTheRunbookMovesStrayEvents(t *testing.T) {
	script, verify := partitionScript(t)
	c := pgtest.Cluster(t)
	ctx, owner := pgtest.Context(t), c.Owner(t, pg.StoreOperational)
	var part string
	if err := owner.QueryRow(ctx, "SELECT 'op.incident_events_y' || to_char(now() AT TIME ZONE 'UTC', 'YYYY') || 'm' || to_char(now() AT TIME ZONE 'UTC', 'MM')").Scan(&part); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, "DROP TABLE "+part); err != nil {
		t.Fatal(err)
	}
	s, ro := storeAs(t, c, "op_intake"), storeAs(t, c, "op_readonly")
	o, err := s.OpenIncident(ctx, openParams(t))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := ro.DefaultPartitionRows(ctx); err != nil || n != 1 {
		t.Fatalf("%d stray rows, %v; want 1", n, err)
	}
	if _, err := owner.Exec(ctx, script); err != nil {
		t.Fatalf("the script: %v", err)
	}
	if n, err := ro.DefaultPartitionRows(ctx); err != nil || n != 0 {
		t.Fatalf("%d stray rows after the script, %v", n, err)
	}
	if evs, err := s.Events(ctx, o.IncidentID); err != nil || len(evs) != 1 {
		t.Fatalf("%d events after the script, %v; want 1", len(evs), err)
	}
	appendEv(t, s, o.IncidentID, incident.EvFlagged, `{"flag":"test_call"}`, "")
	if _, drift, err := opstore.VerifyProjections(ctx, ro); err != nil || len(drift) != 0 {
		t.Fatalf("drift %v %v", drift, err)
	}
	reader, err := pg.Connect(ctx, c.DSN(pg.StoreOperational, "op_readonly"), "test", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for _, sql := range verify {
		if _, err := reader.Exec(ctx, strings.ReplaceAll(sql, "<the first time>", "now")); err != nil {
			t.Errorf("the runbook's Verification: %s: %v", sql, err)
		}
	}
	for _, sql := range []string{"DELETE FROM op.incident_events", "TRUNCATE op.incident_events_default", "TRUNCATE " + part} {
		if _, err := owner.Exec(ctx, sql); pgCode(err) != "SA403" {
			t.Errorf("after the script: %s: %v, want SA403", sql, err)
		}
	}
}

// partitionScript returns the runbook's script, and the queries of its Verification.
func partitionScript(t *testing.T) (script string, verify []string) {
	t.Helper()
	doc, err := os.ReadFile("../../../../docs/runbooks/event-partition-maintenance.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)```sql\n(   BEGIN;.*?COMMIT;)\n").FindSubmatch(doc)
	if m == nil {
		t.Fatal("the runbook has no script")
	}
	_, after, _ := strings.Cut(string(doc), "## Verification")
	verify = regexp.MustCompile("`(SELECT [^`]*;)`").FindAllString(after, -1)
	if len(verify) != 4 {
		t.Fatalf("the runbook's Verification has %d queries, want 4", len(verify))
	}
	for i, q := range verify {
		verify[i] = strings.Trim(q, "`")
	}
	return string(m[1]), verify
}

// A new partition needs the event log for itself, and a check at night reads the
// log for minutes. The partition can wait for tomorrow. A report cannot, and it
// queues behind whoever waits for the lock.
func TestAReportDoesNotWaitForAPartition(t *testing.T) {
	script, _ := partitionScript(t)
	c := pgtest.Cluster(t)
	ctx := pgtest.Context(t)
	maintainer, reader, watch := c.Owner(t, pg.StoreOperational), c.Owner(t, pg.StoreOperational), c.Owner(t, pg.StoreOperational)
	intake, relay := storeAs(t, c, "op_intake"), storeAs(t, c, "op_relay")
	check, err := reader.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = check.Rollback(ctx) }()
	if _, err := check.Exec(ctx, "SELECT FROM op.incident_events"); err != nil {
		t.Fatal(err)
	}
	for name, maintain := range map[string]func(context.Context) error{
		"the relay":   func(ctx context.Context) error { _, err := relay.EnsureEventPartitions(ctx, 6); return err },
		"the runbook": func(ctx context.Context) error { _, err := maintainer.Exec(ctx, script); return err },
	} {
		done := make(chan error, 1)
		go func() {
			mctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			done <- maintain(mctx)
		}()
		for waits := false; !waits; {
			if err := watch.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_locks WHERE relation = 'op.incident_events'::regclass AND NOT granted)").Scan(&waits); err != nil {
				t.Fatal(err)
			}
			if len(done) > 0 {
				break // it gave way between two looks
			}
		}
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if _, err := intake.OpenIncident(rctx, openParams(t)); err != nil {
			t.Errorf("%s: a report behind it: %v", name, err)
		}
		cancel()
		if err := <-done; pgCode(err) != "55P03" {
			t.Errorf("%s: %v, want a refused lock", name, err)
		}
	}
	if err := check.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := relay.EnsureEventPartitions(ctx, 6); err != nil || n == 0 {
		t.Fatalf("after the check: %d partitions, %v", n, err)
	}
}

// An entry that the relay takes is one that op.audit_gaps can read, and both read the
// same. Otherwise an entry without a record would be in the ledger, and in no gap.
func TestTheRelayTakesOnlyWhatPostgreSQLReads(t *testing.T) {
	c := pgtest.Cluster(t)
	ctx, db := pgtest.Context(t), c.Owner(t, pg.StoreOperational)
	id, inc := uuid.NewV7(), uuid.NewV7().String()
	take := func(at, incident string) (audit.AppendRequest, error) {
		body, err := json.Marshal(map[string]string{"entry_id": id.String(), "event_id": inc, "occurred_at": at, "event_type": "x",
			"incident_id": incident, "payload_sha256": strings.Repeat("0a", 32)})
		if err != nil {
			t.Fatal(err)
		}
		return audit.ParseOutboxPayload(audit.OutboxRow{ID: id, Payload: body})
	}
	for _, zone := range []string{"UTC", "Africa/Kampala", "America/New_York", "Asia/Kolkata"} {
		for _, at := range []string{"2026-12-28 04:00:00.123456+00", "2026-12-28 04:00:00.12+00", "2026-12-28 04:00:00+00"} {
			var written string
			var want time.Time
			if _, err := db.Exec(ctx, "SELECT set_config('TimeZone', $1, false)", zone); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(ctx, "SELECT to_jsonb($1::text::timestamptz) ->> 0, $1::text::timestamptz", at).Scan(&written, &want); err != nil {
				t.Fatal(err)
			}
			if req, err := take(written, inc); err != nil || !req.OccurredAt.Equal(want) {
				t.Errorf("what PostgreSQL wrote, %s: %v, %v", written, req.OccurredAt, err)
			}
		}
	}
	const day = "2026-12-28T"
	for _, at := range []string{day + "04:00:00+16:00", day + "04:00:00-23:00", day + "04:00:00+03:60", day + "04:00:00,5+00:00", day + "4:00:00+00:00",
		day + "04:00:00.1234567+00:00", "0000-01-01T00:00:00+00:00", day + "04:00:00-15:59", day + "04:00:00+15:59"} {
		req, err := take(at, inc)
		var reads *time.Time
		if err := db.QueryRow(ctx, "SELECT CASE WHEN pg_input_is_valid($1::text, 'timestamptz') THEN $1::text::timestamptz END", at).Scan(&reads); err != nil {
			t.Fatal(err)
		}
		if err == nil && (reads == nil || !reads.Equal(req.OccurredAt)) {
			t.Errorf("the relay takes %s as %v, and PostgreSQL reads %v", at, req.OccurredAt, reads)
		}
	}
	for _, form := range []string{"urn:uuid:" + inc, "{" + inc + "}", strings.ToUpper(inc), strings.ReplaceAll(inc, "-", "")} {
		if _, err := take(day+"04:00:00+00:00", form); err == nil {
			t.Errorf("the relay takes the ID %s", form)
		}
	}
}
