# Runbook: Outbox poison row

| Field | Value |
|---|---|
| Owner | Platform engineering on call, with the Data Protection Officer |
| Severity | SEV-2 |
| Alert / trigger | the page `SautiOutboxPoison` (`sauti_outbox_halted` is 1); `sauti_outbox_poison_total` increases every minute; log line `outbox-relay held by a poison row; nothing is skipped` |
| Last reviewed: | 2026-12-27 |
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
2. A malformed row that cannot be relayed is corrected by a forward migration that rewrites it to the contract, under a deviation record. It is never deleted silently.
3. Do nothing to the outbox-relay after a migration: it goes on within a minute. Relay code that accepts a new field needs a deployment.

## Escalation

DPO immediately if personal data is suspected; platform lead for every occurrence.

## Verification

`sauti_outbox_halted` is 0, `sauti_outbox_lag_seconds` falls, and `sautictl verify-ledger` passes.

## References

ADR-0004, ADR-0005; `internal/audit/outbox.go` (`ParseOutboxPayload`).
