---
status: accepted
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0003; ADR-0005; ADR-0051; ADR-0068; the November 2026 UX audit
informed: Principal Investigator, Data Protection Officer, technical operator
---
# ADR-0071: No record goes missing unseen: the logs refuse to be changed, and a command compares them with the ledger

## Context and Problem Statement

Sauti triages without a person. If a call ends badly, the review can rely only on what the system recorded. The [November 2026 audit](../explanation/ux-audit-2026-11.md) found that nothing protects these records from an owner of the tables. They could delete an event before it reached the audit ledger, or change one afterwards, and every check still passed (F-47).

How can a review trust that the records are all there, and unchanged?

## Decision Drivers

* The ledger never holds a name, a number or free text (hard constraint 8).
* No caller and no alert waits longer for the audit trail.
* What Sauti cannot prevent, it must be able to show.

## Decision Outcome

Chosen option: **the logs refuse to be changed, and a command compares the stores**. Migration `0054_tamper_evident_logs`.

**1. The logs refuse to be changed.** `op.incident_events` refuses every `UPDATE`, `DELETE` and `TRUNCATE`, whoever asks. `op.outbox` allows one change: the relay marks a row as delivered, once. The logs of the console, of revealed numbers and of a stopped dispatch refuse changes already (migrations 0046, 0045 and 0016). No role that a program uses owns a table, so none can take a trigger off.

**2. A command compares the stores.** `sautictl verify-coverage` checks that each record has its entry, with the same time, type, incident, person and hash, that each entry has its record, and that the ledger holds the same entries as the outbox. It works each hash out again from the record, so a changed payload shows. It relies on no time that somebody could change unseen: a record or an entry of a time more than 24 hours ahead, or from before 2026, is named, and an entry's time is read from its ID, which the ledger holds too. Go reads an entry as PostgreSQL does: a name in it counts only if it is written exactly so, and only once. It prints IDs and Sauti's own event types only, also about a row that it cannot read. A type that Sauti does not write can be anything, also a name, so the line only says that there is one. Records of the last 5 minutes are left out, because the relay may still be on its way. Every test that sets up the stores with `pgtest.Cluster` runs the first half of this check at its end.

### Consequences

* Good: an event that was deleted, changed or written past the write path is named.
* Neutral: a correction of the outbox needs a migration that switches the trigger off and on again. The runbook for a poison row has it: a person finds out which record the row belongs to, and the script refuses it unless both were written in one transaction and the row has that record's salted hash.
* Neutral: the check reads the whole store. Run it at night, beside `verify-ledger`. One statement on the operational store may take 30 minutes there, and 5 seconds everywhere else. The whole command also ends after 30 minutes. A new partition needs the log for itself: the relay and the runbook give up that attempt after half a second, because every report waits behind them.
* Limit: **a table's owner or a superuser can take the trigger off.** If they delete an event and its entry before the relay has delivered it, which takes seconds, neither store knows of it. If they change both in that time so that they agree, the ledger gets the changed one. The check shows that the copies agree, not that they are the first ones. Only a log on another machine can show that (pgAudit, R-16, P0). Until then it is an open risk. The operator and the Data Protection Officer must accept it before go-live.
* Limit: **three columns of an event are in no hash:** `actor_kind` (a caller, a responder, staff or Sauti), `seq` and `idem_key`. Somebody who can take the trigger off can change them, and the check does not show it. The time, the type, the incident, the person, the logic version and the payload are covered. To add the others needs a second version of the hash, together with the event's ID (see below).
* Limit: **the check runs as `op_readonly`, which ems-link and console-api use too.** The role reads the outbox, so it knows the ID, type, incident and person of each console action and of each number that was shown. The check adds the ID, type and incident of such a record if its entry is missing or different, and its time to whoever asks for one short span after another. The Data Protection Officer must accept this, or the check needs a role of its own.
* Limit: a record has the time at which it was written, and is seen once its transaction has ended. If that takes longer than `--older-than` (5 minutes), a run can end before it. Sauti's transactions take seconds, and every run compares all records from the first one, so the next run finds it.
* Limit: nothing removes old rows from the outbox yet. The retention of a later milestone (M6) must allow the removal of delivered rows, and teach the check about months that were dropped.
* Limit: **a change that none of the four logs holds has no record here:** a responder's registration, their checks and availability when they are changed outside the console (with `sautictl`, or by the responder's own phone), a new gazetteer, a bridge call, a ring of the coordinator's line (F-44, F-45). A log of them needs a new table, and a new table needs the approval of the Data Protection Officer before it is merged (T-012).

## Considered Options

* **A log that refuses changes, and a check** (chosen).
* **The check without the triggers.** Rejected: a mistake at a terminal is better refused than found the next night.
* **The triggers without the check.** Rejected: an owner can take a trigger off, and nothing would say so.
* **Give the ledger the event's ID.** Then the ledger alone could be compared with the events. Rejected for now: it changes what is hashed, so it needs a second version of the encoding. The outbox holds the ID and the entry together.
* **pgAudit instead.** It sees the owner, and this does not. Sauti needs both, and pgAudit needs the real host (P0).

## Confirmation

- `internal/platform/pg/schemas_integration_test.go::TestAStrayEventDoesNotStopTheUpgrade`.
- `cmd/demo/board_integration_test.go::TestThePageAsksAgainAboutALateEntry`.
- `internal/platform/pg/opstore/audit_integration_test.go::TestTheRecordsCannotBeChanged`, `::TestNoRuntimeRoleHasAnOwnersPowers`, `::TestAuditGapsFindsARewrittenRecord`, `::TestAnEntryFitsTheRecordThatItNames`, `::TestTheRunbookMovesStrayEvents`, `::TestTheRunbookCorrectsAPoisonRow`.
- `internal/audit/reconcile_test.go::TestCoverageNamesEveryGap`, `::TestAGapShowsOnlySautisOwnTypes`, `::TestCoverageFailsWhenAStoreCannotBeRead`.
- `cmd/sautictl/verify_coverage_integration_test.go::TestVerifyCoverage`, `::TestVerifyCoverageNeedsBothStores`.

## More Information

* Runbooks: [audit-ledger-verification-failure.md](../runbooks/audit-ledger-verification-failure.md), [event-partition-maintenance.md](../runbooks/event-partition-maintenance.md), [outbox-poison-row.md](../runbooks/outbox-poison-row.md).
* OWASP ASVS 5.0, V16 (what a security log holds, and that it is protected): <https://github.com/OWASP/ASVS/blob/v5.0.0/5.0/en/0x25-V16-Security-Logging-and-Error-Handling.md>. NIST SP 800-53r5, AU-3 and AU-9: <https://csrc.nist.gov/pubs/sp/800/53/r5/upd1/final>.
