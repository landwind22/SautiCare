---
status: proposed
date: 2026-12-28
decision-makers: Sauti engineering (repository owner); the Data Protection Officer, for the new table
consulted: ADR-0003; ADR-0005; ADR-0026; ADR-0028; ADR-0051; ADR-0071; the November 2026 UX audit
informed: Principal Investigator, coordinators, technical operator
---
# ADR-0072: Who did what is in the ledger, also when it is no incident event

## Context and Problem Statement

[ADR-0071](ADR-0071-no-record-goes-missing-unseen.md) makes sure that no record goes missing unseen. But some things were never recorded. The [November 2026 audit](../explanation/ux-audit-2026-11.md) found two:

- A coordinator's acknowledgement overwrote the count of rings. The store could say "acknowledged at 03:41", but not when the line was first rung, or how often (F-44).
- A change to a responder's checks at a terminal, a new gazetteer and a bridge call left no entry in the audit ledger (F-45). Somebody could switch a responder's kit check off, which keeps every alert from them, and nothing said so.

How does a review learn who did these things, and when?

## Decision Drivers

* The ledger never holds a name, a number or free text (hard constraint 8).
* No new kind of record without the Data Protection Officer (hard constraint 12, T-012).
* A function that is added later must not be able to leave a change out.
* No caller and no alert waits longer for the audit trail.

## Decision Outcome

Proposed option: **the tables log their own changes**. Migration `0055_control_changes`. It is not to be merged before the Data Protection Officer has approved `op.control_changes` in `governance/record-categories.yaml`: the governance check refuses it until then.

`op.control_changes` takes one row for each change that is no incident event, and the outbox carries its entry to the ledger:

| Type | When |
|---|---|
| `responder.registered`, `.changed`, `.removed` | any column of a responder's row changed. It names the columns, and shows only the checks, the status, the role and the place. A sealed name or number is named as changed and never shown |
| `responder.duty_set` | a responder went on or off duty, or was put on or off: by code, by phone, on the console or at a terminal. What responders do themselves is there too, because the database cannot tell it from a program that does it in their name. The entry has the database role, and the source that the program gave |
| `config.published`, `.withdrawn` | a gazetteer came into force |
| `bridge.call_started`, `.call_ended` | a masked call: who began it, and how it ended |
| `coordinator.call_started`, `.acknowledged`, `.changed` | Sauti set out to ring a coordinator about an incident, or a coordinator acknowledged, by key 1 or on the console, also if they did before. `.changed` is any other change of the row, which no function of Sauti makes |

Triggers on the tables write the rows. So a new function, or somebody at a terminal, cannot leave one out. These five tables refuse `TRUNCATE`, which runs no such trigger, and the two tables of calls refuse `DELETE`, which Sauti never does. A row also cannot be moved to another responder or incident, and a masked call that ended stays as it ended. A test reads the list of tables from the database, and fails for a table that nobody has decided about.

Each row says which database role made the change. It does not say which person: a key press and a command do not show that (F-46, with the Data Protection Officer). The console knows its person, and writes its own entry as before ([ADR-0051](ADR-0051-console-m5-enterprise-hardening-and-boardhub.md)). A change on the console can therefore have two entries, one with the person and one with the columns.

The log refuses every `UPDATE`, `DELETE` and `TRUNCATE`, and `sautictl verify-coverage` compares it with the ledger, both as in ADR-0071.

**What the Data Protection Officer is asked to approve.** The table holds data about responders, who are identified by Sauti's own ID: their role, ward, status, every change of their duty times, also those that they make themselves, and whether their certificate, insurance, kit and research consent are in order. It holds the same facts as `op.responders` and `op.availability`, and adds when each one changed. It holds nothing about a caller except the ID of the incident. It has no retention period yet.

### Consequences

* Good: a review can say when a coordinator's line was rung, how often, and when somebody acknowledged.
* Bad: a coordinator call, a bridge call and a registration each write two rows more.
* Limit: `coordinator.call_started` says that Sauti set out to ring. Whether the phone rang, which of the two lines it was, and which one was answered is not recorded.
* Limit: changes made before this migration have no entries, and none are made up.
* Limit: a table's owner can take the triggers off, as in ADR-0071.

## Considered Options

* **Triggers on the tables, and a log of their own** (proposed).
* **One entry in each function that changes something**, as the audit proposed. Rejected: nine functions write these tables, and the next one can forget it. A gazetteer is published by no function at all, and an owner's `UPDATE` would leave no entry.
* **An incident event for each acknowledgement.** Rejected: an event changes the incident's version and its projection. Two coordinators who press 1 at once would then make each other fail.
* **Use `op.console_audit_events` for all of it.** Rejected: each of its rows has a person, and that is what makes it worth reading. It would also put a new kind of data into a table that exists, and no check would ask the Data Protection Officer.

## Confirmation

- `internal/platform/pg/opstore/audit_integration_test.go::TestControlChangesAreLogged`, `::TestEveryTableReachesTheLedgerOrSaysWhyNot`, `::TestTheRecordsCannotBeChanged`.

## More Information

* OWASP ASVS 5.0, V16 (what a security log holds): <https://github.com/OWASP/ASVS/blob/v5.0.0/5.0/en/0x25-V16-Security-Logging-and-Error-Handling.md>. NIST SP 800-53r5, AU-3: <https://csrc.nist.gov/pubs/sp/800/53/r5/upd1/final>.
