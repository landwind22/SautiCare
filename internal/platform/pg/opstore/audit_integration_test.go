//go:build integration

package opstore_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"sautihealth.com/sauti/internal/audit"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// F-47: nobody changes or removes what was recorded, not even the owner of the
// tables, unless they take the trigger off first. Only the owner can do that.
func TestTheRecordsCannotBeChanged(t *testing.T) {
	c := pgtest.Cluster(t)
	ctx, owner := pgtest.Context(t), c.Owner(t, pg.StoreOperational)
	if _, err := storeAs(t, c, "op_intake").OpenIncident(ctx, openParams(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `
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
			"DROP TRIGGER append_only ON op.incident_events",
			"SET session_replication_role = replica",
			"SET ROLE op_owner",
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
		// Nor does one whose entry is gone, or names no ID that can be read.
		{"DELETE FROM op.outbox WHERE payload ->> 'event_type' = 'session.started' AND id <> $1", ids[0]},
		{`UPDATE op.outbox SET payload = payload || '{"event_id":"Jane Doe","incident_id":"Jane Doe","staff_id":"Jane Doe"}' WHERE payload ->> 'event_id' = $1::uuid::text`, ids[5]},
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
	misdated, err := r.ro.AuditMisdated(ctx, to)
	if err != nil || len(misdated) != 2 || misdated[0].ID != ids[4] || misdated[1].ID != ids[3] || misdated[0].Problem != audit.GapMisdated {
		t.Errorf("misdated: %v %v", misdated, err)
	}
	var got []string
	for _, g := range gaps {
		got = append(got, g.Problem+" "+g.EventType)
	}
	slices.Sort(got)
	want := []string{audit.GapChanged + " incident.flagged", audit.GapChanged + " incident.flagged", audit.GapNoRecord + " incident.flagged",
		audit.GapNoRecord + " incident.flagged", audit.GapNoRecord + " incident.flagged",
		audit.GapNoEntry + " session.started", audit.GapNoEntry + " incident.escalated",
		audit.GapNoEntry + " incident.flagged", audit.GapNoRecord + " incident.flagged", // the entry names no ID
		audit.GapNoEntry + " incident.flagged"} // the entry has no time
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("gaps\n got %q\nwant %q", got, want)
	}
}

// sautictl verify-coverage shows no type that internal/audit does not know. That
// list has every type of an incident event, and every one that a function of the
// database writes for the console.
func TestTheCheckKnowsEveryTypeThatSautiWrites(t *testing.T) {
	c := pgtest.Cluster(t)
	rows, err := c.Owner(t, pg.StoreOperational).Query(pgtest.Context(t), `SELECT DISTINCT m[1] FROM pg_proc p
		CROSS JOIN LATERAL regexp_matches(p.prosrc, 'enqueue_console_audit\([^;]*?''([a-z_]+\.[a-z_]+)''', 'g') m WHERE p.pronamespace = 'op'::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(types) < 12 {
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

// F-47: the outbox refuses a correction. The runbook's script makes the entry of a
// poison row again from its record, and protects the outbox again.
func TestTheRunbookCorrectsAPoisonRow(t *testing.T) {
	doc, err := os.ReadFile("../../../../docs/runbooks/outbox-poison-row.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)```sql\n(.*?)```").FindSubmatch(doc)
	if m == nil {
		t.Fatal("the runbook has no script")
	}
	c := pgtest.Cluster(t)
	ctx, owner := pgtest.Context(t), c.Owner(t, pg.StoreOperational)
	s := storeAs(t, c, "op_intake")
	o, err := s.OpenIncident(ctx, openParams(t))
	if err != nil {
		t.Fatal(err)
	}
	var row, event, good string
	if err := owner.QueryRow(ctx, "SELECT id::text, payload ->> 'event_id', payload::text FROM op.outbox WHERE payload ->> 'incident_id' = $1", o.IncidentID.String()).Scan(&row, &event, &good); err != nil {
		t.Fatal(err)
	}
	other, err := s.OpenIncident(ctx, openParams(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pgtest.Rewrite(ctx, owner, `UPDATE op.outbox SET payload = '{"occurred_at":"never","more":"x"}' WHERE id = $1`, row); err != nil {
		t.Fatal(err)
	}
	var older string // it has no entry either
	if _, err := pgtest.Rewrite(ctx, owner, `INSERT INTO op.incident_events (incident_id, seq, recorded_at, type, actor_kind, payload, idem_key)
		VALUES ($1, 1000, now() - interval '2 minutes', 'incident.escalated', 'system', '{"reason":"test"}', 'by-hand')`, other.IncidentID); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(ctx, "SELECT id::text FROM op.incident_events WHERE idem_key = 'by-hand'").Scan(&older); err != nil {
		t.Fatal(err)
	}
	correct := func(row, event string) error {
		return pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error { // as sautictl migrate does
			_, err := tx.Exec(ctx, strings.NewReplacer("<outbox_id>", row, "<event_id>", event).Replace(string(m[1])))
			return err
		})
	}
	for name, err := range map[string]error{
		"another record, which has its entry": correct(row, other.EventID.String()),
		"a record of another time":            correct(row, older),
		"no such record":                      correct(row, row),
		"no such row":                         correct(event, event),
	} {
		if pgCode(err) != "P0001" {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
	if _, err := owner.Exec(ctx, "UPDATE op.outbox SET payload = '{}'"); pgCode(err) != "SA403" {
		t.Errorf("after a refusal: %v, want SA403", err)
	}
	if err := correct(row, event); err != nil {
		t.Fatalf("the script: %v", err)
	}
	if err := correct(row, event); err != nil {
		t.Errorf("the script again, before the relay has the row: %v", err)
	}
	var now string
	if err := owner.QueryRow(ctx, "SELECT payload::text FROM op.outbox WHERE id = $1", row).Scan(&now); err != nil || now != good {
		t.Errorf("the entry is\n%s\nwant\n%s (%v)", now, good, err)
	}
	if _, err := owner.Exec(ctx, "UPDATE op.outbox SET payload = '{}'"); pgCode(err) != "SA403" {
		t.Errorf("after the script: %v, want SA403", err)
	}
	batch, err := storeAs(t, c, "op_relay").Claim(ctx, audit.TopicAudit, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Abort(ctx)
	if err := batch.Complete(ctx, []uuid.UUID{uuid.MustParse(row)}); err != nil {
		t.Fatal(err)
	}
	if err := correct(row, event); pgCode(err) != "P0001" {
		t.Errorf("a row that is delivered: %v, want a refusal", err)
	}
}

// The runbook moves events out of the DEFAULT partition. The script is run as it
// is written there.
func TestTheRunbookMovesStrayEvents(t *testing.T) {
	doc, err := os.ReadFile("../../../../docs/runbooks/event-partition-maintenance.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)```sql\n(   BEGIN;.*?COMMIT;)\n").FindSubmatch(doc)
	if m == nil {
		t.Fatal("the runbook has no script")
	}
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
	if _, err := owner.Exec(ctx, string(m[1])); err != nil {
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
	for _, sql := range []string{"DELETE FROM op.incident_events", "TRUNCATE op.incident_events_default", "TRUNCATE " + part} {
		if _, err := owner.Exec(ctx, sql); pgCode(err) != "SA403" {
			t.Errorf("after the script: %s: %v, want SA403", sql, err)
		}
	}
}
