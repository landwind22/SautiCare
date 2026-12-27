---
status: accepted
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0022; ADR-0023; ADR-0026; ADR-0027; ADR-0028; ADR-0034; ADR-0067
informed: Principal Investigator, Medical Director, Data Protection Officer, coordinators, technical operator
---
# ADR-0068: No emergency, message or fault is lost unseen

## Context and Problem Statement

Triage and dispatch run without a person ([ADR-0067](ADR-0067-one-code-and-one-number.md)). So a fault that nobody sees has nobody to correct it. A review on 27 December 2026 looked for ways to lose an emergency, a message or a fault without a trace. It found these:

- A second emergency could join a case whose patient had already left. Nobody was sent to the second one.
- The watchdog stopped watching a case as soon as one of its two roles was accepted.
- A case still open from an earlier suspension was not told to a coordinator when dispatch was suspended again.
- Reports that a caller had given up came before a red case in the coordinator's queue.
- If ivr-controller stopped, callers on the masked bridge heard silence, and no new leader looked for them.
- A slow database lookup for one bridge call held up a coordinator's key press.
- The voice line, the outbound calls or the SMS provider could fail for hours, and nothing paged.
- One bad audit row stopped the whole relay process, again and again.
- 200 people calling at once waited for one lock.
- A forged caller ID could close somebody else's report.

How should Sauti behave so that each of these is either handled or seen?

## Decision Drivers

* Every failure path ends with a person (Build Prompt §3 rule 14).
* Of two errors, choose the one that sends help twice, never the one that sends none.
* An alert that nobody has tested is not an alert.
* No change to the triage rules, the protocol times or any approved wording.

## Decision Outcome

**Cases** (migration 0051)

- **A call joins only a case whose patient still waits** (`dispatching`, `assigned` or `on_scene`). This narrows [ADR-0022](ADR-0022-deduplication-merge-and-split.md). A call about a patient already on the way to care becomes its own case.
- **Merge decisions wait for each other only within one kind of emergency.** The lock was one for the whole country. Only calls of one category can merge, so the rule that two such calls never both survive is unchanged.
- **The watchdog covers `assigned` and `on_scene` cases too.** An overdue dispatch timer there means that the other role, the caller's message or the follow-up is late. This widens [ADR-0034](ADR-0034-every-failure-path-ends-with-a-person.md).
- **Each suspension is told to a coordinator again**, for every case that it holds. Within one suspension a case is still told once.
- **The coordinator line, the console and `sautictl escalations` use one order** (`op.coordinator_rank`): first red, or a danger sign with no severity yet; then no severity yet; then yellow; then green. The oldest is first within each. No severity changes.

**The voice line**

- **A new leader looks for the bridge calls that the last one left.** Two people who are talking are left alone. A caller whom nobody serves goes to a coordinator. If Asterisk cannot say who is talking, nobody is moved, and the leader asks again every 5 seconds.
- **Each kind of outbound call has its own queue of events**, handled in order. A slow bridge lookup holds up only bridge calls.
- **A voice call never takes a shared report away from its caller.** The number that a voice call shows can be forged, and an unfinished report is resumed by number. So, once a second session has worked on a report, a voice call can add answers, with two limits. "Somewhere else" records the flag, and does not close the report. The number to call back is not asked for, and does not change. It does not matter which session came first. The write that closes a report also fails if anything happened to the report since it was read, and the call then goes to a coordinator. USSD is unchanged, because the mobile network vouches for the number there.
- **Asterisk must be 22.10.1 or a later 22 release.** Earlier ones have published flaws in ARI. ivr-controller reads the version every hour and raises an alert for another one. It does not stop, because a voice line with a known flaw, on loopback, is better than none.

**Faults that nobody saw**

- New alert rules, each with a unit test and a runbook: `SautiVoiceLineDown`, `SautiOutboundCallsDown`, `SautiVoiceHandoverHigh`, `SautiIVRHandoverUnrecorded`, `SautiAsteriskUnsupported`, `SautiSMSFailing`, `SautiDispatchSuspended`, `SautiDispatchPassFailing`, `SautiUSSDCallbacksRefused`, `SautiUSSDVoiceFallbackLowVolume`, `SautiManyReportsFromOneNumber` and `SautiDatabaseConnectionsHigh`.
- **Every SMS is counted** by its result: taken, refused or unknown. The provider's reason is in the log. A number that Sauti itself cannot use counts as none of these.
- **A poison row holds the audit relay, not the process.** The process stays up, says so in a gauge, and tries the row again every minute. `SautiOutboxPoison` reads that gauge.
- **One number that opens many reports asks a person to look.** It never blocks a caller. A family may share one phone, and a wrong block costs a life.
- **Call IDs and row IDs stay readable in the logs.** The mask for phone numbers had cut some of them.

**Load**

- CI runs 200 callers at the same moment against a real PostgreSQL ([tests/load](../../tests/load/README.md)). It fails if one report is lost or if 95 percent of the answers are not within 800 ms.

## Considered Options

* **Handle or show each fault, as above** (chosen).
* **Merge into any open case, and let the coordinator split it.** Rejected: the second caller hears that help is coming, and nothing tells the coordinator to look.
* **Limit how many reports one number may open.** Rejected, for the reason above.
* **Ask every resumed voice caller to prove who they are.** Rejected: there is nothing to prove it with, and it delays an honest caller.
* **Refuse to start on an old Asterisk.** Rejected: an upgrade that goes wrong would take the voice line away.

## Consequences

* Good: a second emergency near a first one always gets its own responders.
* Good: the merge lock no longer limits how many people can report at once. Measured on a development machine with a delay added to each commit, 200 callers at once had 152 to 173 refusals at 20 ms before, and none after.
* Bad: a late bystander of an emergency whose patient has just left opens a new case, and a responder is alerted for nothing. This is the safe error. A coordinator closes the case.
* Bad: at 40 ms for each commit, most of 200 simultaneous callers are still refused. The 800 ms target is also the moment at which intake gives up. Whether it should be is a decision for the Principal Investigator ([R-10](../explanation/ux-audit-2026-11.md)).
* Bad: a caller who begins on USSD, loses the session and goes on by voice cannot give another number to call back. A coordinator who rings the first number can ask.
* Bad: a person who forges a number can still add answers to that person's unfinished report. This was so before ([T-030](../../threat-model/threats.yaml)).
* Neutral: a voice caller who says "somewhere else" on a shared report hears the same closing words as before. If a danger sign was reported and nobody goes on, a coordinator is rung after 2 minutes.

The Medical Director and the Principal Investigator should be told of the narrower merge, the coordinator's order and the rule for shared reports. None of them changes the protocol text.

Not tested here: a call on a real telephone line, a real network, or a running Asterisk. The tests use Asterisk's documented interface.

## Confirmation

- Cases: `internal/platform/pg/opstore/gaps_integration_test.go::TestACallNeverJoinsACaseAlreadyOnItsWayToCare`, `::TestOnlyCallsOfOneCategoryWaitForEachOther`, `::TestTheWatchdogStillWatchesAfterOneAcceptance`, `::TestEverySuspensionIsToldToACoordinator`, `::TestTheMostDangerousCaseIsRungFirst`, `::TestTheBusiestNumberIsCounted`.
- Shared reports: `internal/intake/ivr_test.go::TestAVoiceCallCannotTakeASharedReportAway`, `::TestAForgedCallThatCameFirstCannotTakeTheReportAway`, `::TestASessionThatJoinsAtTheLastMomentKeepsItsReport`, `::TestACallAloneOnItsReportDecidesAsOnUSSD`, `::TestUSSDDecidesOnASharedReport`.
- Lost calls: `internal/platform/ivr/lost_calls_test.go::TestTheNextLeaderFindsTheBridgeCallsLeftBehind`, `::TestAReconnectionLeavesTheCallsBeingServed`, `::TestAdoptionIsTriedAgainUntilAsteriskAnswers`, `::TestAFailedAdoptionOnConnectIsTriedAgain`, `::TestASlowBridgeCallHoldsBackNoOtherKind`, `::TestEventsQueuedWhenTheTermEndsAreNotHandled`; `cmd/ivr-controller/main_test.go::TestANewTermFindsTheBridgeCallsLeftBehind`.
- Faults: `cmd/dispatch-worker/smsresults_test.go::TestEveryMessageIsCountedByItsResult`; `cmd/outbox-relay/main_test.go::TestAPoisonRowHoldsTheRelayUntilItIsCorrected`; `cmd/ivr-controller/main_test.go::TestTheVoiceLineExportsWhetherItWorks`, `::TestAnUnsupportedAsteriskIsReported`; `internal/platform/logging/redact_test.go::TestCallsAndRowIDsStayReadable`; `governance/tests/test_runbooks.py::test_every_alert_is_tested_firing_and_quiet`.
- Load: `tests/e2e/load_test.go::TestTwoHundredCallersAtOnce`.
