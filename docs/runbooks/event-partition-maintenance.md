# Runbook: Event partition maintenance

| Field | Value |
|---|---|
| Owner | Platform engineering |
| Severity | SEV-3 |
| Alert / trigger | `SautiEventPartitionsMissing`: `SELECT op.default_partition_rows();` is above 0, or `SELECT op.event_partitions_ahead();` is below 2 |
| Last reviewed: | 2026-12-30 |
| Last drilled | Not yet drilled (M0, development only) |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary

`op.incident_events` is partitioned by month (ADR-0003). A DEFAULT partition catches rows if a monthly partition is missing, so a dispatch write never fails, but rows there break the "one period, whole partitions" retention mapping.

## Triggers and detection

* `SautiEventPartitionsMissing`: for 30 minutes, `max(sauti_event_default_partition_rows)` was above 0, or `max(sauti_event_partitions_ahead)` was below 2 while a relay led. The leader reads both every 5 minutes. If it cannot read them, it logs `the event partitions cannot be read` and exports 0 months ahead, so the alert also covers that. A standby exports 0 for both.
* The same two values, as `op_readonly`: `SELECT op.default_partition_rows(), op.event_partitions_ahead();`. The second is the number of coming months that have their partition, up to the first that has none. A later month behind a gap does not count.
* The active outbox-relay (leader) runs `op.ensure_event_partitions(3)` at start and every 24 h as `op_relay`, and logs `event partitions ensured` with the number created. A month that fails does not keep the later months from their partitions. The log line `event partition maintenance failed` names each such month with the reason, and the run is repeated at the next interval. `canceling statement due to lock timeout` means that something was reading the log for a long time, such as `sautictl verify-coverage`: the relay gives way to it, so that no report waits. With three months in advance, one missed day does no harm. If it happens every day, run the check at another hour.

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

1. `SELECT op.default_partition_rows();` returns 0, `SELECT op.event_partitions_ahead();` returns 3 or more, `SELECT count(*) FROM op.incident_events;` is no lower than the total from Diagnosis step 3 (new events may have arrived since), and `sautictl verify-projections` passes. This also shows whether the script's `COMMIT` succeeded, if the session broke.
2. As `op_readonly`, note both times that this gives: `SELECT clock_timestamp(), max(recorded_at) FROM op.incident_events;`. No event that was moved is later than the second one.
3. Wait until the relay has delivered every entry from before the first time: `SELECT count(*) FROM op.outbox WHERE topic = 'audit' AND delivered_at IS NULL AND created_at <= '<the first time>';` returns 0.
4. Run `sautictl verify-coverage --all`. It leaves out the youngest records: the time after `records before` in its output must be later than the second time from step 2. If it is not, wait and run it again. It must report `coverage OK`, or only the documented gaps from Mitigation step 1. If it names any other gap, follow [audit-ledger-verification-failure.md](audit-ledger-verification-failure.md), Diagnosis step 5.
5. If the second time is too far ahead to wait for, do not close this work: no check has compared the events of a time that has not come. Follow the same runbook for them, and let the platform lead decide.

## References

ADR-0003; `db/operational/migrations/0001_core.sql`; `internal/platform/pg/opstore/opstore_integration_test.go::TestEventLandsInDefaultPartitionAndIsReported`; the script above runs in `internal/platform/pg/opstore/audit_integration_test.go::TestTheRunbookMovesStrayEvents`.
