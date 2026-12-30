---
status: accepted
date: 2026-12-30
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0021; ADR-0027; ADR-0044; the audit of 30 December 2026
informed: Principal Investigator, Medical Director, Data Protection Officer
---
# ADR-0075: A repeated callback of the responder menu means the same thing

## Context and Problem Statement

A telephone network can send one USSD callback more than once. A caller's session stores each screen, so a repeated callback gets the stored one ([ADR-0021](ADR-0021-sealed-answers-and-keyed-step-keys.md)). The responder menu stores no screens. It works out what a key means from what is recorded about the incident ([ADR-0027](ADR-0027-channels-and-the-alert-ladder.md)).

The first callback changes that record, so the second one meant something else:

- **"Arrived", sent three times,** recorded the arrival, the departure and the arrival at a health facility. The last one releases the responder, who was still with the patient. The times of all three are kept for ever.
- **"Accept", sent twice,** showed the menu for the next step in place of the answer that says where to go.
- **"Unsafe" or "Cannot find", reported a second time later,** answered "Saved" and told nobody. The key that stops a duplicate was one for the whole case, not one for each report.

How can the menu tell a repeated callback from a new answer?

## Decision Outcome

By the session. A final screen ends the session, and the next time that the responder dials, the network gives a new one. So one session holds one answer.

- **Each session has its own keys** for what it records: its field status, and each kind of problem. A repeated callback has the same key and writes nothing. A new session has another key, so a second report of an unsafe scene is a new report.
- **The menu goes by what the responder had recorded at the session's first screen.** The database keeps the version of the case that this screen was made from. The menu leaves out each status after that version, whether this session or another one recorded it. In the same way the database says whether the alert was accepted after it, and whether the responder's own last status released them after it (migration `0057_a_repeated_callback`).
- **What other people do is live.** If a coordinator closes the case during the session, a key for a field status writes nothing more. An acceptance that is repeated after the closure is told that the case no longer needs them, and a repeated status gets the menu without the case.

So, while the case is open, a key means what the screen of its session said. It leads to the same step each time, is recorded once, and gets the same screen.

A responder can have two sessions, for example when the telephone lost the first one. If both screens offer "Arrived" and both are answered, that is one arrival. `op.record_field_status` stores no status twice. It locks the incident before it looks for the event, so two sessions that answer at the same moment also store one event and get the same answer.

## Considered Options

* **Keys for each session, and a view from its first screen** (chosen).
* **A view that leaves out only what this session recorded.** Rejected: if another session has recorded the arrival, "Arrived" on this screen would record the departure.
* **Store each screen, as for a caller.** Rejected: a stored screen would hold the ward and the landmark of the case for as long as the step is kept. The menu can also change between two callbacks when another responder takes the case, and then the stored screen would be wrong.
* **Compare the times of the status and of the first screen.** Rejected: a status that is being stored while the screen is drawn has an earlier time, and the screen does not show it.
* **Ignore a second status within some seconds.** Rejected: any number of seconds is a guess. Too few lets a late repeat through, and too many refuses a responder who presses the next key quickly.
* **Ask "are you sure?" before each status.** Rejected: it adds a screen for each responder and still does not tell the two callbacks apart.

## Consequences

* Good: a repeated callback can no longer release a responder who is with a patient.
* Good: each report of an unsafe scene reaches a coordinator.
* Neutral: a responder who reports the same problem in two sessions makes two escalations. The coordinator hears of both.
* Bad: if a provider gave two dials the same session number, the second answer would be read as a repeat. The callers' sessions already rely on a new number for each dial. No real line has confirmed it yet, so the [adapter's page](../reference/ussd-at-adapter.md#behaviour) lists it as something to test before go-live.

## Confirmation

`internal/platform/pg/opstore/respond_integration_test.go::TestARepeatedMenuCallbackChangesNothing` sends each answer three times, from the acceptance to the health facility, on a real database. `internal/respond/ussd_test.go::TestARepeatedStatusCallbackRecordsOneStatus`, `::TestAKeyMeansWhatTheScreenOfItsSessionSaid`, `::TestASecondReportOfAnUnsafeSceneIsRecorded` and `::TestARepeatedAcceptSaysAgainWhereToGo` do the same for each rule alone. `internal/platform/pg/opstore/field_integration_test.go::TestTwoSessionsRecordOneStatus` sends one status from two sessions at once. `internal/platform/pg/opstore/respond_integration_test.go::TestAKeyMeansWhatTheScreenOfItsSessionSaid` answers the same screen in two sessions and repeats each answer, for every status. `::TestAScreenDoesNotCountWhatItCouldNotSee` draws the second screen while the first arrival is being stored.
