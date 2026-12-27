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
   1. Keep the row as it was (Diagnosis step 1) with the deviation record. If it holds personal data, keep it with the breach case instead, and write none of it into the migration.
   2. Find its record. Do not take the row's `event_id` for true: what broke the row can have changed that as well, and a wrong entry cannot be taken back from the ledger. Run `sautictl verify-coverage --all`, more than 5 minutes after the row was written. It names the row as `an entry that cannot be read`, and those that wait behind it as `an entry that is not in the ledger`. Look for `a record without its entry`:
      - There is one. That record is the one, whatever the row says. If there are several, compare their type and incident with what is left of the row. If more than one still fits, stop and call the platform lead.
      - There is none. Then the row's own `event_id`, time, type and hash agree with a record, and only its form is wrong. That record is the one.
   3. The outbox refuses the change, also from its owner ([ADR-0071](../adr/ADR-0071-no-record-goes-missing-unseen.md)). The migration switches that trigger off and on again in its one transaction, in which nobody else can write to the outbox. It makes the entry again from the record. It fails, and changes nothing, unless it corrects exactly one row that is not delivered, from a record of the same minute that no other entry names:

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
           WHERE o.id = '<outbox_id>' AND o.delivered_at IS NULL AND r.id = '<event_id>'
             AND r.at BETWEEN o.created_at - interval '1 minute' AND o.created_at + interval '1 minute'
             AND NOT EXISTS (SELECT 1 FROM op.outbox x WHERE x.id <> o.id AND x.payload ->> 'event_id' = r.id::text);
          GET DIAGNOSTICS v_rows = ROW_COUNT;
          IF v_rows <> 1 THEN
              RAISE EXCEPTION 'no row corrected: a wrong ID, a delivered row, or a record of another time or with an entry of its own';
          END IF;
      END
      $$;
      ALTER TABLE op.outbox ENABLE TRIGGER append_only;
      ```
   4. A row that somebody wrote by hand has no record. It is evidence: treat it as tampering ([audit-ledger-verification-failure.md](audit-ledger-verification-failure.md)) before you correct anything.
3. Do nothing to the outbox-relay after a migration: it goes on within a minute. Relay code that accepts a new field needs a deployment.

## Escalation

DPO immediately if personal data is suspected; platform lead for every occurrence.

## Verification

`sauti_outbox_halted` is 0, `sauti_outbox_lag_seconds` falls, and `sautictl verify-ledger` passes. Five minutes after the relay has delivered the row, `sautictl verify-coverage` reports `coverage OK`: the entry agrees with its record.

## References

ADR-0004, ADR-0005, ADR-0071; `internal/audit/outbox.go` (`ParseOutboxPayload`); the script above runs in `internal/platform/pg/opstore/audit_integration_test.go::TestTheRunbookCorrectsAPoisonRow`.
