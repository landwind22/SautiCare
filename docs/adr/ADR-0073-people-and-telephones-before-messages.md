---
status: accepted
date: 2026-12-28
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0010; ADR-0022; ADR-0029; ADR-0034; ADR-0063; ADR-0064; ADR-0067; ADR-0068; ADR-0069
informed: Principal Investigator, Medical Director, Data Protection Officer
---
# ADR-0073: People and telephones, for the time before messages with 912 are agreed

## Context and Problem Statement

[ADR-0063](ADR-0063-three-ways-to-work-with-912.md) built three ways to work with 912. All of them wait for an agreement with the Ministry of Health and 912. Until then the two sides have people and telephones, and Sauti leaves gaps there:

* A red caller speaks to a machine only. A coordinator hears of the case when something goes wrong with it.
* A caller who never presses a key is cut off.
* When nobody at the 912 desk confirms a call, the console shows it after three calls, about 9 minutes, and no telephone rings.
* 912 cannot hand Sauti a case. Nobody can enter one.
* Alert calls and callers share one trunk. Many alert calls at once can leave no line for a caller.

How can Sauti close these gaps without a new kind of record, and without changing today's study protocol?

## Decision Drivers

* Dispatch never waits, and every failure ends with a person (hard constraint 14).
* A change of the study protocol ships behind a gated flag that keeps today's behaviour (hard constraint 11).
* A new table or column needs the DPO first (hard constraint 12).
* No rule and no person at a form may lower a severity (hard constraint 3).
* The same case must have one number on both sides.

## Considered Options

* **A coordinator is the link, by telephone, with the records that Sauti already keeps.**
* Put callers straight through to the 912 desk. Rejected: 912 has not agreed to take them, and Sauti would lose the case.
* Put a red caller through after the closing message. Rejected: many callers ring off when they hear that help is coming.
* Let the coordinator ring a caller back instead. Rejected: a caller on a basic phone may have no battery or may not answer, and the line is open already.
* A separate page and tables for cases from 912. Rejected: a second way to classify, locate and dispatch a case would drift from the first, and tables need the DPO.
* Let 912 enter cases itself. Deferred. It needs accounts for 912 staff, and an agreement.

## Decision Outcome

Chosen: a coordinator is the link. Five changes, all off when they ship. **Neither the Ministry of Health nor 912 has agreed to any of this, and the PI has not yet approved the first two.** "Coordinator" below is Sauti's own.

**1. A red caller is put through** (`red_to_coordinator`). As soon as a red report has a place, Sauti records the escalation `red_report`, which rings the coordinator line. Dispatch begins as before. Neither depends on the other. If the store refuses the ring, the caller hears the next question or is put through all the same. If the store does not answer, the caller waits for it for at most half of the time that their step has left. The next step of the report tries the ring again. So does the abandonment sweeper, which asks the database every round for open cases with a red report of the last day whose ring is not recorded, also if that report has joined the case. The line rings once for each case, however many red reports join it, and also if the ring was acknowledged before its report joined. A report that is red only because another report joined it, such as a coordinator's own entry, rings nobody, and its caller is not put through. This holds for USSD and for the voice line. A red caller on the voice line is also put through at once. They are not asked which number to call back, because the call shows it, and they do not hear the closing message first. A caller who withholds their number is asked for one before. If no coordinator answers, the call comes back, and the caller hears that message with the reference and the first-aid line. If the store does not say in time whether the report is red, the call goes on as with the flag off, and the next step asks again. At the last step there is no next one: the caller hears the closing message, the call ends, and the coordinator line is rung all the same. A caller outside the area is not put through: Sauti has no place for them, and they hear which number to dial.

**2. A silent caller is put through** (`silent_to_coordinator`). Today a call that never brings a key ends after two repeats, as a pocket dial ([ADR-0029](ADR-0029-interaction-standards-for-voice-ussd-sms.md) rule 2). With the flag it goes to a coordinator, with the escalation `silent_caller`. If the store refuses that escalation, the caller is put through all the same, and ivr-controller tries again for 10 minutes. It keeps that only in memory. If it is killed in that time, and no coordinator answers the caller, nothing rings about them: a report without an answer looks like a pocket dial to the sweeper. If Asterisk says that the caller has left, nobody is rung.

**3. A coordinator is rung if nobody at the 912 desk has confirmed about 3 minutes after dispatch began.** By then the first call is over, if a line was free for it. If none was, or only late, the coordinator is rung at the same time, also while somebody at the desk is on the line. If the ward's centre has no usable number, a coordinator is rung at once. Sauti takes no more than the 50 oldest cases in one round. If 50 or more older ones are still due, because no line was free to ring the desk about them, such a case waits for the ring after about 3 minutes like any other. Those rings go out for 50 cases in a round too. After a stop of more than an hour Sauti no longer rings the desk about an old case, but a coordinator still hears of each one, up to a day after dispatch. The reason is `ems_desk_unconfirmed`. The calls to the desk and the ring to the coordinator do not wait for each other: each has a list and a loop of its own, so one that fails or hangs does not stop the other. There is no flag of its own: it is part of `ems_desk_notify`, which is off.

**4. A coordinator enters a case that 912 phones in** (`ems_phoned_cases`). The console's section "912" has a form with the questions of Tool 1. The console sends all answers at once, and intake takes them as it takes a caller's. The same signed rules classify the case, the same search finds the responders, and a case that is open already is joined. The coordinator reads the 10-digit reference to 912, and both sides use it.

**5. Sauti's own calls leave lines for callers** (`SAUTI_OUTBOUND_LINES`). While that many calls of Sauti are open, a new alert call or desk call waits. It is not recorded as attempted, so it is placed when a line is free. An alert call that still waits when its responder's time to answer is over is not placed: they had the SMS, and the search has gone on. Three kinds count but never wait. A person is waiting for a call to a coordinator and for a connection on the bridge, and a health centre has only a minute to acknowledge before the next one is asked. The number is therefore a threshold for alert calls and desk calls, and no guarantee: calls of the three kinds can go over it. Only the trunk can guarantee lines for callers, if some of its lines take incoming calls only. Unset, there is no limit.

### Details that a reader may not expect

* Each caller who was put through holds one call of the coordinator line, and Sauti rings that line only with the calls that are left, until an escalation has been due for 2 minutes. Then it rings the line as if no caller held it, with the gravest case first. The database keeps that time. So neither a long talk, nor one caller after another, nor a restart holds back another emergency for longer. If Sauti's call and the caller arrive in the same second, the call may win, and the caller hears the hold message and is tried again.
* If Asterisk refuses to mark a call for its return, the caller hears the closing message first and is put through after it. If it refuses to put them through, they hear the closing message and the call ends. In both cases they have the reference and the first-aid line. If Asterisk marked the call and only its answer was lost, a caller whom nobody answers hears the message a second time. That is better than an end without a word.
* The dialplan says with `sauti-return` that its fallback brings a call back. With an older one, the caller hears the closing message first and is put through after it.
* Before you go back to a version from before this record, switch the flags off. The runbook [ivr-controller-down](../runbooks/ivr-controller-down.md#going-back-to-a-version-without-adr-0073) says what else to do.
* If dispatch waits for the last screen (`dispatch.trigger_screen: 8`), two red reports of one emergency may each ring once, because Sauti joins them only at dispatch. The coordinator is then rung before responders are alerted.
* Sauti reads whether the line has rung for a case, and then records the ring. If a report joins or leaves the case between the two, the line can ring once more, or about the case that the report has just left. The sweeper then rings about the right one. To rule that out, a ring would have to be refused whenever the case changes, and it changes most while dispatch begins. A ring too many costs a coordinator a minute. A late one costs the caller more.
* The leg that the dialplan dials to the coordinator is not counted as an outgoing line. Plan one more line for each coordinator.
* If Asterisk does not say which calls are open, an alert call is placed, also over the threshold. One call too many costs a caller a second try. One too few costs a responder the alert.
* When `ems_desk_notify` is first switched on, a coordinator is also rung about each open red case of the last day that nobody at 912 has confirmed. When `red_to_coordinator` is, the same holds for each open red case of the last day. Switch them on when few cases are open.
* A case from 912 has `console` as its channel, and the flag `ems_phoned_in`. The audit ledger has the staff identifier of the person who entered it, and not their name. The answers are recorded as the caller's, because that is what they are. The database takes no answer, classification or place for such a case before the event that names a member of staff, whatever login asks. Only the console's login can write that event, and only for a case from the console: its flag keeps Sauti from ringing 912, so no caller's report can have it.
* Sauti does not ring the 912 desk about such a case. 912 reported it and has its reference. That stays so if a caller's report joins it later. If the case joins one that a caller reported, the desk is still rung about that one, because 912 may have been rung about it already and has not confirmed.
* T1 of such a case is when it was entered, not when the person rang 912. The reports therefore measure from the first person who called Sauti about the case, whichever report joined the other, and start no interval if nobody did. They do not count the entry as one more call about the case.
* 912's own case number is not stored. A field for it needs the DPO.
* Such a case never takes over an unfinished report by its number, because 912 may give the number of somebody who has reported to Sauti too. Nor does a caller go on with a case that 912 phoned in: they make a report of their own. The two are joined at dispatch if they are the same emergency.
* The number that 912 gives counts as the caller's for the masked bridge, in both directions. The responder's call goes to it and shows Sauti's number, so whoever missed that call rings Sauti back and is offered the connection. Once the case has joined a caller's report, the responder rings that caller, and the number that 912 gave reaches nobody. If 912 gave a wrong number, a stranger who rings Sauti while the case is open is offered the connection too. Neither sees the other's number, and any key but 1 reports a new emergency. If nobody has accepted the case yet, such a call rings the coordinator about it, but not a second time within the same ten minutes if the first ring was acknowledged. The DPO decides on this before the flag is switched on ([D-7](../reference/open-decisions.md#d-7-records-of-a-case-that-912-phones-in)).
* The form sends one request ID for a case. The same request again gives the same case, and one with anything else on the form is refused before it is recorded who sent it, also if both arrive at once. For that, the idempotency key of the case's first event has a keyed hash of the whole form. The hash covers the request ID, so it links no two cases. The console locks the form when it cannot tell whether the case was taken.
* The same request, sent again after dispatch was suspended, does not say that nobody was alerted if somebody was, and rings nobody.
* A caller whose report has joined another case, and whom no coordinator answers, hears the reference of their own report. Both references lead to the case.
* If an entry stops half-way and the sweeper finishes it, a red case rings the coordinator line like any other.
* With `ems_phoned_cases` on, `console-api` also signs in as `op_intake`. With the flag off it does not. That login can do all that intake can, not only enter a case: it reads open reports, and it can accept or decline an alert in the name of a responder. So whoever takes over `console-api`, or that login, could do the same. Production refuses the flag, for this reason too and because the keys of intake are not in OpenBao.
* A place that is not on the list of wards cannot be entered. The form says so, and that no case should be entered.

## Consequences

Changes 1 and 2 need a coordinator on duty day and night. Without one, a red caller hears ringing and hold messages for up to about two minutes before the reference.

A red caller whom nobody answers hears the reference and the first-aid line only if ivr-controller and the database work at that moment too. If one of them has failed since the caller was put through, they hear the recorded message of the fallback instead. Dispatch has been recorded by then and goes on, and so does the ring to the coordinator. If the store refused that ring, the abandonment sweeper makes it good. Saying the closing message first would avoid that, but many callers would ring off before they reach a person (see the options above).

Coordinators are rung about every red case, and not only about those that go wrong. How many that is must be watched from the first day.

Three codes and one value of `channel` are new. No table and no column is. The DPO should be told of them before change 4 is switched on.

A responder's alert call can now wait for a line. The SMS does not. `SautiOutboundLinesFull` warns when calls have waited for 2 minutes.

[ADR-0029](ADR-0029-interaction-standards-for-voice-ussd-sms.md), [ADR-0034](ADR-0034-every-failure-path-ends-with-a-person.md), [ADR-0063](ADR-0063-three-ways-to-work-with-912.md) and [ADR-0067](ADR-0067-one-code-and-one-number.md) still describe what happens today, because everything here is off.

## Confirmation

On PostgreSQL, with the login roles of the services: `tests/e2e/people_test.go::TestARedCallerIsPutThroughWhileRespondersAreAlerted`, `::TestARedCallerHearsTheClosingMessageToday`, `::TestASilentCallerIsPutThroughToACoordinator`; `internal/platform/wiring/cases_integration_test.go::TestACaseThat912PhonesIn`, `::TestACaseThat912PhonesInJoinsTheOpenOne`, `::TestTheSweeperRingsAboutRedReportsThatNobodyWasToldOf`, `::TestWhoMayRecordThat912PhonedACaseIn`, `::TestTheReportCountsFromTheFirstCaller`; `internal/platform/wiring/ems_integration_test.go::TestDeskCallsAreDueUntilSomebodyConfirms`, `::TestACoordinatorIsToldOfEachSilentDeskOnce`; `internal/platform/pg/opstore/coordinator_integration_test.go::TestHowLongTheCoordinatorLineOwesARing`; `internal/platform/pg/opstore/dedup_integration_test.go::TestARedReportTakesItsRingToTheCaseOnce`. Without a database: `internal/platform/ivr/people_test.go::TestARedCallerMissesNothingWhateverAsteriskRefuses`, `::TestARedCallerMissesNothingWithAnOlderDialplan`, `::TestAReturningCallIsServedAlsoAfterAnAdoption`, `::TestAReturningCallIsServedAlsoWhileTheTransferEnds`, `::TestAReturningCallWhoseStartWasLostIsServed`, `::TestAReturningCallWhoseStartWasLostIsServedAfterItsOldWorker`, `::TestAReturningCallIsServedOnce`, `::TestTheLineIsLeftToACallerWhoIsPutThrough`, `::TestOutgoingLinesAreCounted`, `::TestCallsWaitForALine`; `internal/platform/ivr/emsdesk_test.go::TestACoordinatorIsRungAfterTheFirstUnconfirmedDeskCall`, `::TestACoordinatorIsRungAlsoIfNoLineWasFree`, `::TestACoordinatorHearsOfACaseThatIsTooOldForACall`, `::TestOneFailingIncidentDoesNotStopTheDeskCalls`, `::TestACoordinatorIsToldWhileADeskCallHangs`, `::TestALateDeskCallPostponesNoCoordinator`; `internal/intake/ivr_test.go::TestARedCallerIsPutThroughOnceThePlaceIsKnown`, `::TestARedReportRingsTheCoordinatorOnce`, `::TestTheRingAndDispatchDoNotWaitForEachOther`, `::TestARingThatHangsLeavesTheCallerTime`, `::TestACallersReportThatAnEntryMadeRedRingsNobody`, `::TestAnEarlierVersionSaysTheClosingMessageOfACallThatComesBack`, `::TestTheCoordinatorIsRungBeforeTheLastQuestion`, `::TestARedReportRingsForTheRedCaseThatItJoins`, `::TestACallerWhoseReportHasJoinedHearsTheirOwnClosingMessage`; `internal/intake/entry_test.go::TestAnEntryThatFailedIsCompletedByItsRepeat`, `::TestTwoEntriesOfOneRequestAtOnce`, `::TestNoCaseMixesTwoEntries`, `::TestACallerDoesNotGoOnWithACaseThat912PhonedIn`, `::TestAnEntryIsNotChangedByItsRepeat`, `::TestARepeatedEntrySaysWhatBecameOfItsOwnCase`, `::TestARedCaseThatNobodyFinishedEnteringRingsTheCoordinator`; `internal/config/config_test.go::TestPeopleAndTelephonesShipOff`; `internal/reporting/report_test.go::TestACaseThat912PhonedInStartsNoIntervalAtItsEntry`; `cmd/console-api/main_test.go::TestRunRefusesToEnterCasesInProduction`; `web/console/src/components/cases.test.tsx`; `web/console/tests/ui/console-ui.spec.ts`.

No Asterisk has run the changed dialplan, and no telephone line has carried such a call. No coordinator has used the form.
