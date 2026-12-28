---
status: accepted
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

Chosen option: **the tables log their own changes**. Migration `0055_control_changes`.

`op.control_changes` takes one row for each change that is no incident event, and the outbox carries its entry to the ledger:

| Type | When |
|---|---|
| `responder.registered`, `.changed`, `.removed` | any column of a responder's row changed. It names the columns, and shows only the role, the ward, the status, and the checks: certificate, insurance, kit and research consent. A ward that no gazetteer has is not shown. Any other column, such as the sealed name and number or the skills, is named as changed and never shown |
| `responder.duty_set` | a responder went on or off duty, or was put on or off: by code, by phone, on the console or at a terminal. What responders do themselves is there too, because the database cannot tell it from a program that does it in their name. The entry has the database role, and the source that the program gave |
| `config.published`, `.withdrawn` | a row was added to or removed from `op.config_versions`, the list of gazetteers that were loaded. Any change of a row gives both entries. They do not say which version was in force: the latest one counts, and a program takes it when it starts ([gazetteer update](../runbooks/gazetteer-update.md)). An entry shows the checksum of the file. `op.gazetteer_versions` has the version for it, and refuses every change and deletion. That holds for a row that Sauti's loader wrote. At a terminal, the version in a row can be changed without its checksum, and the entries then show only the checksum. The version itself can be any text. `(no sha256)` says that the row had something else in the place of a checksum, which is not shown |
| `bridge.call_started`, `.call_ended` | a masked call: who began it, and how it ended |
| `coordinator.call_started`, `.acknowledged`, `.changed` | Sauti set out to ring a coordinator about an incident, or a coordinator acknowledged. By key 1 that is each time, and `again` says that it went no further than the one before: the entry then has the latest escalation that was acknowledged, also if the key was for an earlier one. On the console it is only an acknowledgement that goes further than the one before. For the same escalation again, or for an earlier one, the console also answers that it is acknowledged, but nothing changes and there is no entry. `.changed` is any other change of the row, such as a correction at a terminal. No function of Sauti makes one |

Triggers on the tables write the rows. So a new function, or somebody at a terminal, cannot leave one out. These five tables refuse `TRUNCATE`, which runs no such trigger, and the two tables of calls refuse `DELETE`, which Sauti never does. A row also cannot be moved to another responder or incident, and a masked call that ended stays as it ended. A test reads the list of tables from the database, and fails for a table that nobody has decided about.

Each row says which database role made the change. It does not say which person: a key press and a command do not show that (F-46, with the Data Protection Officer). An entry tells what was written in the table, and by which role. It is no proof that a phone rang or that somebody pressed a key: the store's owner at a terminal, or whoever has the password of `op_ivr`, can write the same. Only the log has the role, and the ledger does not. So a review of a doubtful entry needs the log too. The console knows its person, and writes its own entry as before ([ADR-0051](ADR-0051-console-m5-enterprise-hardening-and-boardhub.md)). A change on the console can therefore have two entries, one with the person and one with the columns.

No role that a program uses can read the log. For a review, the owner of the store reads it, and the ledger shows the time, the type and the incident of each entry to `audit_reader`. `op_readonly`, which `ems-link` and `console-api` also use, can read the same of each entry in the outbox, as it can of every other entry (ADR-0071). Such an entry does not say which responder it is about, but its time can be compared with the duty times in `op.availability`, which the role also reads. The log refuses every `UPDATE`, `DELETE` and `TRUNCATE`, and `sautictl verify-coverage` compares it with the ledger, both as in ADR-0071.

**What the Data Protection Officer approved.** The table holds data about responders, who are identified by Sauti's own ID: their role, ward, status, every change of their duty times, also those that they make themselves, and whether their certificate, insurance, kit and research consent are in order, with the dates of the first two. The first version also showed the stage, skills, scope of practice and cadre, which this description did not name. They were taken out. It holds the same facts as `op.responders` and `op.availability`, and adds when each one changed. About a caller it holds the ID of the incident and, for a masked call, whether the caller began it and how it ended.

**How long it is kept.** As long as the audit ledger: until 5 years after study completion. The rest of the operational store goes 12 months after the window closes ([stores](../reference/stores.md#retention)). So the table has no foreign key to the incidents, which would refuse to let them go. The repository owner reported the approval and this rule on 2026-12-28. This repository does not hold the approval itself.

### Consequences

* Good: a review can say when a coordinator's line was rung, how often, and when somebody acknowledged.
* Bad: a coordinator call, a bridge call and a registration each write two rows more.
* Limit: `coordinator.call_started` says that Sauti set out to ring. Whether the phone rang, which of the two lines it was, and which one was answered is not recorded.
* Limit: the time at which a bridge call was answered has no entry, only its start and its end.
* Limit: changes made before this migration have no entries, and none are made up.
* Limit: a table's owner can take the triggers off, as in ADR-0071.
* Limit: nothing deletes old rows yet. The retention of a later milestone (M6) must keep this table, with its salts, when it deletes the rest of the store, and delete it after its own period. The two tables of calls now refuse `DELETE`, as the incident events do, so it also needs a way to remove their rows that does not leave these protections off.

## Considered Options

* **Triggers on the tables, and a log of their own** (chosen).
* **One entry in each function that changes something**, as the audit proposed. Rejected: nine functions write these tables, and the next one can forget it. A gazetteer is published by no function at all, and an owner's `UPDATE` would leave no entry.
* **An incident event for each acknowledgement.** Rejected: an event changes the incident's version and its projection. Two coordinators who press 1 at once would then make each other fail.
* **Use `op.console_audit_events` for all of it.** Rejected: each of its rows has a person, and that is what makes it worth reading. It would also put a new kind of data into a table that exists, and no check would ask the Data Protection Officer.

## Confirmation

- `internal/platform/pg/opstore/audit_integration_test.go::TestControlChangesAreLogged`, `::TestEveryTableReachesTheLedgerOrSaysWhyNot`, `::TestTheRecordsCannotBeChanged`.

## More Information

* OWASP ASVS 5.0, V16 (what a security log holds): <https://github.com/OWASP/ASVS/blob/v5.0.0/5.0/en/0x25-V16-Security-Logging-and-Error-Handling.md>. NIST SP 800-53r5, AU-3: <https://csrc.nist.gov/pubs/sp/800/53/r5/upd1/final>.
