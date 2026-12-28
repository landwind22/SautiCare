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

**1. A red caller is put through** (`red_to_coordinator`). When a red report has a place, Sauti records the escalation `red_report`, which rings the coordinator line, and then begins dispatch as before. This holds for USSD and for the voice line. A red caller on the voice line is also put through at once. They are not asked which number to call back, because the call shows it, and they do not hear the closing message first. A caller who withholds their number is asked for one before. If no coordinator answers, the call comes back, and the caller hears that message with the reference and the first-aid line. A caller outside the area is not put through: Sauti has no place for them, and they hear which number to dial.

**2. A silent caller is put through** (`silent_to_coordinator`). Today a call that never brings a key ends after two repeats, as a pocket dial ([ADR-0029](ADR-0029-interaction-standards-for-voice-ussd-sms.md) rule 2). With the flag it goes to a coordinator, with the escalation `silent_caller`. If Asterisk says that the caller has left, nobody is rung.

**3. A coordinator is rung after the first call that the 912 desk did not confirm**, about 3 minutes after dispatch, and at once if the ward's centre has no usable number. The reason is `ems_desk_unconfirmed`. Sauti goes on ringing the desk. There is no flag of its own: it is part of `ems_desk_notify`, which is off.

**4. A coordinator enters a case that 912 phones in** (`ems_phoned_cases`). The console's section "912" has a form with the questions of Tool 1. The console sends all answers at once, and intake takes them as it takes a caller's. The same signed rules classify the case, the same search finds the responders, and a case that is open already is joined. The coordinator reads the 10-digit reference to 912, and both sides use it.

**5. Lines are kept free for callers** (`SAUTI_OUTBOUND_LINES`). While that many calls of Sauti are open, a new alert, forwarding or desk call waits. It is not recorded as attempted, so it is placed when a line is free. Calls to a coordinator and connections on the bridge count but never wait, because a person is waiting for them. Unset, there is no limit.

### Details that a reader may not expect

* While a caller who was put through is on the coordinator line, Sauti does not ring that line itself, for 2 minutes at most. A longer talk does not hold back another emergency. If Sauti's call and the caller arrive in the same second, the call may win, and the caller hears the hold message and is tried again.
* The leg that the dialplan dials to the coordinator is not counted as an outgoing line. Plan one more line for each coordinator.
* If Asterisk does not say which calls are open, an alert call is placed. One call too many costs a caller a second try. One too few costs a responder the alert.
* The check for change 3 makes the incident newer, so the next desk call is placed one round later, about 2 seconds.
* A case from 912 has `console` as its channel, and the flag `ems_phoned_in` with the name of the member of staff in the audit ledger. The answers are recorded as the caller's, because that is what they are.
* Sauti does not ring the 912 desk about such a case. If the case joins one that a caller reported, the desk is still rung about that one.
* T1 of such a case is when it was entered, not when the person rang 912. The reports therefore start no interval at that T1.
* 912's own case number is not stored. A field for it needs the DPO.
* Such a case never takes over an unfinished report by its number, because 912 may give the number of somebody who has reported to Sauti too. The two are joined at dispatch if they are the same emergency.
* The form sends one request ID for a case. The same request again gives the same case, and one with other answers or another number is refused. A place in words cannot be compared, because it is sealed. The console therefore locks the form when it cannot tell whether the case was taken.
* If an entry stops half-way and its caller or the sweeper finishes it, a red case rings the coordinator line like any other.
* With `ems_phoned_cases` on, `console-api` also signs in as `op_intake`. With the flag off it does not. Production refuses the flag, because the keys of intake are not in OpenBao.
* A place that is not on the list of wards cannot be entered. The form says so, and that no case should be entered.

## Consequences

Changes 1 and 2 need a coordinator on duty day and night. Without one, a red caller hears ringing and hold messages for up to about two minutes before the reference.

Coordinators are rung about every red case, and not only about those that go wrong. How many that is must be watched from the first day.

Three codes and one value of `channel` are new. No table and no column is. The DPO should be told of them before change 4 is switched on.

A responder's alert call can now wait for a line. The SMS does not. `SautiOutboundLinesFull` warns when calls have waited for 2 minutes.

[ADR-0029](ADR-0029-interaction-standards-for-voice-ussd-sms.md), [ADR-0034](ADR-0034-every-failure-path-ends-with-a-person.md), [ADR-0063](ADR-0063-three-ways-to-work-with-912.md) and [ADR-0067](ADR-0067-one-code-and-one-number.md) still describe what happens today, because everything here is off.

## Confirmation

On PostgreSQL, with the login roles of the services: `tests/e2e/people_test.go::TestARedCallerIsPutThroughWhileRespondersAreAlerted`, `::TestARedCallerHearsTheClosingMessageToday`, `::TestASilentCallerIsPutThroughToACoordinator`; `internal/platform/wiring/cases_integration_test.go::TestACaseThat912PhonesIn`, `::TestACaseThat912PhonesInJoinsTheOpenOne`, `::TestWhoMayRecordThat912PhonedACaseIn`. Without a database: `internal/platform/ivr/people_test.go::TestARedCallerIsPutThroughWhateverAsteriskRefuses`, `::TestAReturningCallIsServedAlsoAfterAnAdoption`, `::TestTheLineIsLeftToACallerWhoIsPutThrough`, `::TestOutgoingLinesAreCounted`, `::TestCallsWaitForALineAndNoneIsLost`; `internal/platform/ivr/emsdesk_test.go::TestACoordinatorIsRungAfterTheFirstUnconfirmedDeskCall`; `internal/intake/ivr_test.go::TestARedCallerIsPutThroughOnceThePlaceIsKnown`, `::TestARedReportRingsTheCoordinatorOnce`, `::TestARedReportIsNotDispatchedWithoutItsRing`; `internal/intake/entry_test.go::TestAnEntryThatFailedIsCompletedByItsRepeat`, `::TestAnEntryIsNotChangedByItsRepeat`, `::TestARedCaseThatNobodyFinishedEnteringRingsTheCoordinator`; `internal/config/config_test.go::TestPeopleAndTelephonesShipOff`; `internal/reporting/report_test.go::TestACaseThat912PhonedInStartsNoIntervalAtItsEntry`; `cmd/console-api/main_test.go::TestRunRefusesToEnterCasesInProduction`; `web/console/src/components/cases.test.tsx`; `web/console/tests/ui/console-ui.spec.ts`.

No Asterisk has run the changed dialplan, and no telephone line has carried such a call. No coordinator has used the form.
