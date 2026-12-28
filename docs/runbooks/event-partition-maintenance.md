# Runbook: Event partition maintenance

| Field | Value |
|---|---|
| Owner | Platform engineering |
| Severity | SEV-3 |
| Alert / trigger | `SELECT op.default_partition_rows()` > 0, or fewer than 2 future monthly partitions exist |
| Last reviewed: | 2026-11-13 |
| Last drilled | Not yet drilled (M0, development only) |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary

`op.incident_events` is partitioned by month (ADR-0003). A DEFAULT partition catches rows if a monthly partition is missing, so a dispatch write never fails, but rows there break the "one period, whole partitions" retention mapping.

## Triggers and detection

* Monitoring query (role `op_readonly`): `SELECT op.default_partition_rows();` (alert when > 0).
* The active outbox-relay (leader) runs `op.ensure_event_partitions(3)` at start and every 24 h as `op_relay`, and logs `event partitions ensured` with the number created. A logged failure retries at the next interval. `canceling statement due to lock timeout` means that something was reading the log for a long time, such as `sautictl verify-coverage`: the relay gives way to it, so that no report waits. With three months in advance, one missed day does no harm. If it happens every day, run the check at another hour.

## Impact

* **Dispatch is not affected**: writes succeed in the default partition.
* Retention by partition and the key period is blocked for the affected rows until they are moved.

## Diagnosis

1. List partitions: `SELECT inhrelid::regclass FROM pg_inherits WHERE inhparent = 'op.incident_events'::regclass;`
2. Find the UTC months of the stray rows (role `op_readonly`): `SELECT date_trunc('month', recorded_at AT TIME ZONE 'UTC') AS month_utc, count(*) FROM op.incident_events WHERE tableoid = 'op.incident_events_default'::regclass GROUP BY 1 ORDER BY 1;`
3. Note the total for Verification: `SELECT count(*) FROM op.incident_events;`

## Mitigation

1. Run `sautictl verify-coverage --all` and keep what it prints. A gap that was investigated and is documented ([audit-ledger-verification-failure.md](audit-ledger-verification-failure.md)) can stay, and does not stop this work. If the command reports an undelivered entry that cannot be read, or if the outbox-relay is halted at a row, correct that row first ([outbox-poison-row.md](outbox-poison-row.md)). Its correction needs the transaction number of the event, and this script gives each event that it moves a new one.
2. As the store owner, run this script during low traffic. It is one transaction; save it to a file and run it with `psql -v ON_ERROR_STOP=1 -f <file>`, so any error stops it and the transaction rolls back.
   - The DEFAULT partition is detached first, because PostgreSQL refuses to create a partition for a range that rows in the DEFAULT partition already hold.
   - Once detached, a row whose month has no partition has nowhere to go. The script therefore creates a partition for **every month that holds stray rows** (Diagnosis step 2), including past months and months beyond the three-month window of `op.ensure_event_partitions`. It uses the same name pattern and UTC month bounds as that function.
   - A new, empty DEFAULT partition replaces the old one. The old one is dropped, not emptied: nobody can `TRUNCATE` a table of the event log ([ADR-0071](../adr/ADR-0071-no-record-goes-missing-unseen.md)). `op.ensure_event_partitions` runs last, because it also gives every new partition that protection.
   - `DETACH PARTITION` blocks every write to `op.incident_events` until `COMMIT`, and intake connections give up after their 5 s `statement_timeout`, so keep the transaction short. While the script waits for that lock, every report waits behind it. It therefore gives up after half a second. If it ends with `canceling statement due to lock timeout`, nothing was changed: something reads or writes the log, such as `sautictl verify-coverage` or a report. Find it in `pg_stat_activity`, wait until it has ended, and run the script again.

   ```sql
   BEGIN;
   SET LOCAL lock_timeout = '500ms';
   ALTER TABLE op.incident_events DETACH PARTITION op.incident_events_default;
   SELECT max(recorded_at) FROM op.incident_events_default; -- note it for Verification
   DO $$
   DECLARE
       v_month date;
       v_name  text;
   BEGIN
       FOR v_month IN
           SELECT DISTINCT date_trunc('month', recorded_at AT TIME ZONE 'UTC')::date
           FROM op.incident_events_default ORDER BY 1
       LOOP
           v_name := 'incident_events_y' || to_char(v_month, 'YYYY') || 'm' || to_char(v_month, 'MM');
           IF to_regclass('op.' || v_name) IS NULL THEN
               EXECUTE format('CREATE TABLE op.%I PARTITION OF op.incident_events FOR VALUES FROM (%L) TO (%L)',
                              v_name, v_month::timestamp AT TIME ZONE 'UTC',
                              (v_month + interval '1 month')::timestamp AT TIME ZONE 'UTC');
               RAISE NOTICE 'created op.%', v_name;
           END IF;
       END LOOP;
   END
   $$;
   INSERT INTO op.incident_events SELECT * FROM op.incident_events_default;
   DROP TABLE op.incident_events_default;
   CREATE TABLE op.incident_events_default PARTITION OF op.incident_events DEFAULT;
   SELECT op.ensure_event_partitions(3);
   COMMIT;
   ```
3. This moves rows without changing them, so their IDs, timestamps and hashes are preserved. Record it as a maintenance deviation, listing the partitions the script created.

## Escalation

Platform lead.

## Verification

`SELECT op.default_partition_rows();` returns 0, `SELECT count(*) FROM op.incident_events;` is no lower than the total from Diagnosis step 3 (new events may have arrived since), and `sautictl verify-projections` passes. Then wait until the script ended more than 5 minutes ago and the relay has delivered every entry from before its end: as `op_readonly`, `SELECT count(*) FROM op.outbox WHERE topic = 'audit' AND delivered_at IS NULL AND created_at <= '<end of the script>';` returns 0. Run `sautictl verify-coverage`: it leaves out younger records, so before that it can pass over an event that the script moved. The time after `records before` in its output must also be later than the `max(recorded_at)` that the script printed, if it printed one: if the clock was set back since, wait longer. If the session broke and you do not know whether the script's `COMMIT` succeeded, use `SELECT max(recorded_at) FROM op.incident_events;` for that time: it is not earlier than any event that was moved. An event with a time in the future that is wrong would make you wait for that time. Leave it out of this comparison if `verify-coverage --all` named it before the script as `a record of a time that cannot be`, and names it again now with the same ID: that also shows that it came through the move. It must report `coverage OK`, or, with `--all`, only the documented gaps from Mitigation step 1. If it names any other gap, follow [audit-ledger-verification-failure.md](audit-ledger-verification-failure.md), Diagnosis step 5.

## References

ADR-0003; `db/operational/migrations/0001_core.sql`; `internal/platform/pg/opstore/opstore_integration_test.go::TestEventLandsInDefaultPartitionAndIsReported`; the script above runs in `internal/platform/pg/opstore/audit_integration_test.go::TestTheRunbookMovesStrayEvents`.
