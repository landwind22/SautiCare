---
status: accepted
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0019; ADR-0027; ADR-0028; ADR-0029; ADR-0034; ADR-0052
informed: Principal Investigator, Medical Director, Data Protection Officer, coordinators, technical operator
---
# ADR-0067: One USSD code and one toll-free number for everyone

## Context and Problem Statement

Sauti was built with two USSD codes and two toll-free numbers. Callers reported on one code and one number. Responders answered alerts on a second code, and a second number (the masked bridge) connected a responder and a caller.

Each code and each number must be rented, and each code set up on every mobile network. A responder on a motorbike must remember which one does what. A caller who rings back the number that rang them must reach something useful.

The owner also asked that triage be automatic, with people only in extreme cases.

Can one code and one number serve everyone, without slowing down a frightened caller?

## Decision Drivers

* A person who reports an emergency hears or sees the first question at once, as before.
* A failure of the new step never stops a report (Build Prompt §3 rule 14).
* The line tells nobody who is registered or who has reported (T-030).
* No alert is accepted on the word of a caller ID (T-029).

## Decision Outcome

Chosen: **one code and one number. Sauti recognises who is calling by the keyed hash of their number.** Anyone it does not recognise gets the emergency questions.

**The code** (`wiring.FrontDoor`, in intake-gw):

| Who dials | What they see |
|---|---|
| Anyone who is not a registered responder | Tool 1, screen 1, as before |
| A registered responder | their menu: 1 accept, 2 decline, 3 availability, and the new 4, which starts Tool 1 |

- The lookup has 250 ms, and a responder's first menu another 250 ms. If either fails on the first screen, the person gets Tool 1.
- Key 4 starts Tool 1 even while the lookup or the alerts cannot be read.
- A session that has begun Tool 1 stays in Tool 1. Its "1" for a language can never be read as "1 Accept".
- If the lookup fails in the middle of a responder's menu, the screen gives the free voice line. The keys are not taken as answers to Tool 1.
- Each such failure is counted, and `SautiResponderMenuFailing` pages, because the responder cannot accept on the code meanwhile.
- `SAUTI_USSD_RESPONDER_CODES` is gone. intake-gw refuses to start while it is set, so that no responder is left with a dead code.

**The number** (`internal/platform/ivr/frontdoor.go`, in ivr-controller):

| Who calls | What they hear first |
|---|---|
| Anyone with nothing waiting | the emergency questions, as before |
| A responder on an incident, or a caller whose helper is on the way | one prompt: press 1 to be connected, or any other key for a new emergency |
| A responder with an alert they can still answer | one prompt: dial the code to answer it, or press any key for a new emergency |

- Any other key, 15 seconds of silence, a failed lookup or a prompt that does not play leads to the emergency questions. The lookup has 1 second.
- A caller whose finished report nobody has accepted hears the emergency questions. Their number alone does not show that they reported. Off the call's path, their report rings the coordinator line, at most once in 10 minutes, as it does for a caller on the bridge.
- Key 1 sends the call to the `sauti-bridge` dialplan context, and so to the masked bridge. The dialplan names that context when it hands a call over. An older dialplan does not, and then nothing is offered. If Asterisk refuses the transfer, a coordinator takes the call, and the incident that it was about is escalated. The bridge looks the number up again and works as [ADR-0028](ADR-0028-masked-bridge-and-surge.md) says.
- **An incoming call accepts no alert.** Anyone can forge the number that a voice call shows. The mobile network vouches for the number of a USSD session, and Sauti itself dials the responder on an alert call. Those stay the only two ways to accept.
- `SAUTI_ARI_CALLER_ID`, the number that Sauti shows, is the same toll-free number. A person who rings back a missed call reaches this front door.

**Triage stays automatic, and stays a signed table of rules** ([ADR-0019](ADR-0019-signed-triage-decision-table.md)). No person takes part in it. The table gives the same answer to the same keys every time, in microseconds, without the internet, and a clinician can read and sign it. [What is automatic, and when a person steps in](../reference/automatic-and-human.md) lists the cases that reach a coordinator.

This replaces, and only this:
- in [ADR-0027](ADR-0027-channels-and-the-alert-ladder.md), the responder menu's own service code;
- in [ADR-0028](ADR-0028-masked-bridge-and-surge.md), the bridge's own number;
- in [ADR-0029](ADR-0029-interaction-standards-for-voice-ussd-sms.md), the texts' separate names for the responder code and the bridge number.

## Considered Options

* **One code and one number, recognised by the caller's number** (chosen).
* **Keep two codes and two numbers.** Rejected: more rent, more set-up on each network and more to remember, for a split that the caller's number already makes.
* **One code with a first screen for everyone, "1 Emergency, 2 Responder".** Rejected: every caller would pay for it with one more screen.
* **Let a responder accept an alert when they ring back.** Rejected: a forged caller ID could take a role that nobody then fills.
* **Let a language model decide how severe a case is.** Rejected: the same words can give different answers, a clinician cannot sign it off, and a fault can lower the severity of a dying patient. A model may later help to capture a spoken place name, with a read-back ([ADR-0053](ADR-0053-speech-assist-air004-controls-and-gated-capture.md)). That is off until an ethics amendment.

## Consequences

* Good: one code and one number to rent, print and teach.
* Good: a responder who sees a missed call from Sauti rings back and is told what to do.
* Bad: a registered responder who reports an emergency presses one more key. So does a caller who already has a helper on the way. T1 is recorded after that key.
* Bad: the emergency questions wait for the lookup, up to 250 ms on USSD and 1 second on voice when the database is slow.
* Bad: a person who forges a number can learn, from the first prompt, that this number has a helper on the way, or belongs to a responder with an alert waiting. The bridge number already gave the first away. The second is new, lasts while the alert can be answered, up to an hour, and gives no name, place or number. An attacker who files a false report can cause such an alert, and so test whether a number is a registered responder's. The prompt stays because a responder who sees a missed call rings back, and would otherwise hear only the emergency questions. The Data Protection Officer should review this.
* Bad: a caller whose report nobody has accepted, and who answers the questions again, makes a second report. It is merged with the first only within 15 minutes, for the same kind of emergency and a known landmark ([ADR-0022](ADR-0022-deduplication-merge-and-split.md)). Otherwise responders are alerted twice, which is the safe error.
* Bad: if ivr-controller crashes while a caller hears the choice, the caller still goes to a coordinator, live, but no escalation is recorded. A normal stop records one for the incident that the choice was about.
* Neutral: a responder who dials the code and a key in one go (`*384*1*1#`) accepts at once, on networks that pass the key on. The next screen names the place.
* Neutral: two more recordings are needed, `sauti/connect-or-report` and `sauti/alert-waiting`. Each is in both languages, because the caller's language is not known yet.

Not tested here: a call on a real telephone line, and a code on a real network.

## Confirmation

- USSD: `internal/platform/wiring/frontdoor_test.go::TestFrontDoor`, `::TestFrontDoorShowsNoMenuWhenTheSessionIsUnknown`, `::TestASlowLookupLeavesTimeForTheQuestions`, `::TestAFailedMenuNeverBlocksAReport`; `internal/respond/ussd_test.go::TestRecogniseOnlyRegisteredNumbers`, `::TestResponderCanReportFromTheMenu`; `tests/e2e/frontdoor_test.go::TestAResponderReportsOnTheOneCode`; `cmd/intake-gw/main_test.go::TestTheRetiredResponderCodeIsRefused`.
- Voice: `internal/platform/ivr/frontdoor_test.go::TestTheEmergencyQuestionsComeFirst`, `::TestASlowLookupDoesNotHoldTheQuestionsBack`, `::TestTheFrontDoorOffers`, `::TestARefusedOfferIsAReport`, `::TestAnUnansweredFrontDoorIsAReport`, `::TestARefusedConnectionGoesToACoordinator`, `::TestACallDroppedAtTheDoorIsCounted`, `::TestACallerWhoRingsBackUnhelpedIsEscalated`, `::TestOffers`; `internal/platform/ivr/dialplan_test.go::TestOneInboundContext`; `internal/platform/wiring/scenarios_integration_test.go::TestScenario1RedTraumaThroughTheChannels`, `::TestAResponderRingsBackAboutAnAlert`.
- Texts: `internal/config/sms_test.go::TestTextsNameOneCode`.
