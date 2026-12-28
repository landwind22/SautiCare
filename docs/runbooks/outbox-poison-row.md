# Runbook: Outbox poison row

| Field | Value |
|---|---|
| Owner | Platform engineering on call, with the Data Protection Officer |
| Severity | SEV-2 |
| Alert / trigger | the page `SautiOutboxPoison` (`sauti_outbox_halted` is 1); `sauti_outbox_poison_total` increases every minute; log line `outbox-relay held by a poison row; nothing is skipped` |
| Last reviewed: | 2026-12-28 |
| Last drilled | Not yet drilled (M0, development only) |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary

An audit outbox row does not match the payload contract: an unknown key, a malformed field, trailing data after the JSON object, or an entry ID that does not match the row. The relay stops rather than skipping the row or copying unknown fields into the five-year ledger, because an unknown field could carry personal data (hard constraint 8). The process itself stays up, so that the page keeps its signal, and it tries the row again every minute ([ADR-0068](../adr/ADR-0068-nothing-is-lost-unseen.md)).

## Triggers and detection

* `SautiOutboxPoison`: `max(sauti_outbox_halted) >= 1` for 1 minute. It clears by itself once a row is delivered.
* Metric `sauti_outbox_poison_total`: one for each time a poison row was read.
* Log line `outbox-relay held by a poison row; nothing is skipped`, with the outbox ID only.

## Impact

* **Dispatch is not affected**.
* The audit ledger stops advancing until the row is resolved; the lag alert follows.

## Diagnosis

1. As `op_readonly`, read the row: `SELECT id, created_at, payload FROM op.outbox WHERE id = '<outbox_id>';`
2. Identify which code path wrote it. Only `op.enqueue_audit` should write audit rows, so a poison row means a migration or code change broke the contract.
3. If the payload contains anything resembling personal data, treat it as a breach (ISP §7) before going further.

## Mitigation

1. Fix the producer in a pull request: a forward migration that corrects `op.enqueue_audit`, or relay code that accepts a new, reviewed field.
2. A malformed row that cannot be relayed is corrected by a forward migration, under a deviation record. It is never deleted silently.
   1. Stop the outbox-relay, which delivers nothing past this row in any case. A newer version that can read the row could otherwise deliver it while you prepare the correction. Keep the row as it was (Diagnosis step 1) with the deviation record. If it holds personal data, keep it with the breach case instead, and write none of it into the migration.
   2. See that the ledger does not have the entry. As `audit_reader`: `SELECT seq FROM audit.entries WHERE entry_id = '<outbox_id>';`. If it has, do not use the script: the relay would leave the ledger's entry as it is and mark the row delivered. The ledger does not say why the row is different. The operational store may have been restored from a backup that is older than a correction of this row, or somebody changed the row after the relay had read it. See whether there was a restore, and check the ledger against its witness ([audit-ledger-verification-failure.md](audit-ledger-verification-failure.md)), before you call it tampering. The row then needs a migration and proof of its own, as in step 4.
   3. The outbox refuses the change, also from its owner ([ADR-0071](../adr/ADR-0071-no-record-goes-missing-unseen.md)). The migration switches that trigger off and on again in its one transaction, in which nobody else can write to the outbox. It makes the entry again from its record.

      Find out first which record that is, and write in the deviation record what shows it. The row itself is no proof, because a fault can have given it all the fields of another record. A record that happens to have no entry is no proof either. But a record and its row are written in one transaction, and PostgreSQL marks both with its number, `xmin`. As the store's owner, ask for the records of the row's transaction:

      ```sql
      SELECT tx, id, at, type, inc AS incident_id FROM op.written_with('<outbox_id>');
      ```

      If it gives one, that is the record, as long as a known fault broke the row: the migration or the program version from Diagnosis step 2. Write down what shows it. If nobody can say what broke the row, stop as in step 4. Somebody with the owner's rights may have changed it, and they can write a second record in the same transaction. If it gives several, nothing in the outbox says which of them this row is for, because the same fault can have mixed up the other rows too. You then need evidence from outside the outbox, such as the programs' logs. If there is none, or if the search gives no record, stop as in step 4. The store may have been loaded from a dump, the event may have been moved out of the default partition ([event-partition-maintenance.md](event-partition-maintenance.md)), or somebody may have changed the row or the record since.

      Then compare the record with the row as you kept it. The script takes the record's type, incident, person, logic version and time as they are now, and the hash does not cover them. Each of these fields that can still be read in the row must agree. For one that cannot, find other evidence, such as the incident's other events, and write it down too. If a field does not agree, or nothing confirms it, stop as in step 4.

      The script needs both IDs, and `tx` as the search gave it when you compared the fields. It fails, and changes nothing, unless the row is not delivered and has the salted hash of that record. Both must still have that `tx`, so a change after your comparison stops the script. The record's ID must be unique. The record must have no other entry, and it must have been made within a minute of the row's own ID. In a database that does not have the row, such as a new one, it does nothing and says nothing, because every migration runs there as well. A wrong `<outbox_id>` does the same, so compare the ID in the finished migration with the one from Diagnosis first:

      ```sql
      ALTER TABLE op.outbox DISABLE TRIGGER append_only;
      DO $$
      DECLARE
          v_rows int;
      BEGIN
          UPDATE op.outbox o
             SET payload = jsonb_build_object('entry_id', o.id, 'event_id', r.id, 'occurred_at', r.at, 'event_type', r.type,
                                              'incident_id', r.inc, 'staff_id', r.staff, 'logic_version', r.logic,
                                              'payload_sha256', op.payload_sum(r.salt, r.payload))
            FROM op.audit_records r
           WHERE o.id = '<outbox_id>' AND r.id = '<record_id>' AND o.delivered_at IS NULL
             AND r.id IN (SELECT w.id FROM op.written_with('<outbox_id>') w WHERE w.tx::text = '<tx>')
             AND r.at BETWEEN uuid_extract_timestamp(o.id) - interval '1 minute' AND uuid_extract_timestamp(o.id) + interval '1 minute'
             AND op.payload_sum(r.salt, r.payload) = o.payload ->> 'payload_sha256'
             AND (SELECT count(*) FROM op.audit_records x WHERE x.id = r.id) = 1
             AND NOT EXISTS (SELECT 1 FROM op.outbox x WHERE x.id <> o.id AND CASE WHEN pg_input_is_valid(x.payload ->> 'event_id', 'uuid')
                             THEN (x.payload ->> 'event_id')::uuid = r.id END);
          GET DIAGNOSTICS v_rows = ROW_COUNT;
          IF v_rows <> 1 AND EXISTS (SELECT 1 FROM op.outbox WHERE id = '<outbox_id>') THEN
              RAISE EXCEPTION 'not corrected: the row is delivered, or it does not have the hash, the time and the transaction of this record, or the record has another entry or a second copy';
          END IF;
      END
      $$;
      ALTER TABLE op.outbox ENABLE TRIGGER append_only;
      ```
   4. If the script fails, stop and call the platform lead. The row does not prove which record it belongs to, and a wrong entry cannot be taken back from the ledger. There are two causes:
      - A fault in the producer, or a wrong clock. The next migration then needs its own proof, such as the producer's code and every row that it broke, and its own review. If the row's ID is not of its record's time, `verify-coverage` goes on to name it. The deviation record says so.
      - Somebody wrote the row by hand or changed its record. It is evidence: treat it as tampering ([audit-ledger-verification-failure.md](audit-ledger-verification-failure.md)) before you correct anything.
3. Start the outbox-relay again after the migration. Relay code that accepts a new field needs a deployment.

## Escalation

DPO immediately if personal data is suspected; platform lead for every occurrence.

## Verification

`sauti_outbox_halted` is 0, `sauti_outbox_lag_seconds` falls, and `sautictl verify-ledger` passes. Five minutes after the relay has delivered the row, `sautictl verify-coverage --all` reports `coverage OK`, or only gaps that were investigated and documented before. None of its lines has the ID of this row or of its record: the entry agrees with its record, and the ledger with the entry. The time after `records before` in its output must be later than the record's, or the check has left the record out.

## References

ADR-0004, ADR-0005, ADR-0071; `internal/audit/outbox.go` (`ParseOutboxPayload`); the script above runs in `internal/platform/pg/opstore/audit_integration_test.go::TestTheRunbookCorrectsAPoisonRow`.
