---
status: accepted; superseded in part by ADR-0065 (2026-12-27)
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0051; ADR-0056; ADR-0061; ADR-0062; ADR-0063
informed: Principal Investigator, Medical Director, Data Protection Officer
---
# ADR-0064: Coordinators see what 912 has answered, and the calls that nobody confirmed

## Context and Problem Statement

[ADR-0063](ADR-0063-three-ways-to-work-with-912.md) built three ways to work with 912. The console showed none of it. A call to the 912 desk that nobody confirmed was recorded and seen by nobody. What 912 answered could be read only with a command on the computer that runs `ems-link`. How can coordinators see both without a new kind of record, and without a console that says more than it knows?

## Decision Drivers

* What 912 sends is a new kind of record. Storing it needs the DPO first (hard constraint 12).
* "No answer" and "we cannot tell" lead to different actions. A coordinator must never read one for the other ([ADR-0061](ADR-0061-console-design-system-and-wcag-2-2-aa-baseline.md): unknown is not zero).
* Dispatch never waits for another system (hard constraint 14).
* 912 decides about ambulances. The console shows and does not instruct.

## Considered Options

* **Read the recorded calls from the store, and the answers live from `ems-link`.**
* Store the answers and read both from the store. Deferred until the DPO approves the record.
* Let the browser read `ems-link`. Rejected. It would open a second way in, past sign-in and roles.
* Work out the open request in the console from the incident's events. Rejected. When a state could not be sent at first, the request that 912 has carries another ID, and 912's answers would not match.

## Decision Outcome

Chosen: two sources, each shown for what it is.

**The calls and the responder's request** come from the `incident.flagged` events of ADR-0063. The board, the incident and a new section, "912", show them. The section lists the calls that nobody confirmed, first those that Sauti has given up on. The board marks the incident. The section's badge turns red and a screen reader hears "912 did not confirm 1 incident", whichever section is open and also over an open incident. A call counts as given up on too when it is more than five minutes old and nothing followed, because the next one is due after three. The database judges that, so a wrong clock on a computer changes nothing. The section also says how many red incidents 912 was not rung about, and whether Sauti is set to make calls at all. That is the setting. Whether `ivr-controller` can dial shows only in the calls themselves, so the section counts the red incidents without one.

**What 912 has answered** comes from `ems-link serve`. `console-api` reads its loopback address (`SAUTI_EMS_ANSWERS_URL`) when a coordinator looks, at most every two seconds for all of them together, and stores nothing. The new call `GetEMSLink` has the roles of `GetIncident`. For each incident that is not over, `ems-link` gives the request that 912 has and the answers that still count: the newest one to that request, and the newest status of each unit, by 912's own times, as the contract says. News of a unit about an earlier request is listed beside its status, because 912 may free the unit from the old request after it sent it for the new one. It gives 20 reports on units for one incident at most: first those on the request that stands, then the newest. `ems-link` also says whether 912 has answered that request, because it has every answer and the shortened list may not show it.

It gives the 500 open incidents that were shared first. The board lists the 200 oldest. The console says how many reports and incidents are left out, and says "cannot tell" about those incidents. So a fault at 912 on one incident cannot crowd out the others, and the largest reply can still be read.

**"No answer yet" needs proof that 912 has the request.** Sauti publishing it is no proof. `ems-link` counts three things: 912 asked for what follows it in the feed, 912's own address took it, or 912 answered it. It keeps this in memory. After a restart 912 reads from the beginning, and the proof comes again. Until then the console says that it cannot tell about an earlier request.

912 may still have a request that the responder has taken back since, when the feed has stopped. The console compares the times of the two requests, both from the database. An answer to the older one is marked "for an earlier request" and never counts for the new one.

**The console says what it cannot know:**

| State | What it says |
|---|---|
| no connection to the link | it cannot show what 912 has answered |
| connected, never read | the link does not answer, and nothing is known |
| read before, not now | since when it was not read; "No answer when last read" |
| 912 silent for two minutes, or never in contact | since when; it may not know of later incidents |
| Sauti's own feed has stopped for 30 seconds | since when 912 was given nothing new |
| 912 does not have the request: Sauti has not published it, or 912 has not read it, not taken it, or refused it | 912 has not been given it |
| `ems-link` started after the request, or after the incident was shared | an earlier answer would not show |
| more than 500 incidents are open | for how many it cannot tell |

`console-api` refuses `SAUTI_EMS_ANSWERS_URL` in production. The address must be a loopback IP. No table, column, event or flag is added.

## Consequences

An unconfirmed call can no longer pass unseen. Who then telephones 912 is still not agreed, so the console gives no instruction.

A coordinator cannot record that they telephoned 912. The incident stays on the list until it ends, and a second coordinator may telephone again. Recording it would be a sixth code, which is for the Medical Director, the coordinators and the DPO to decide.

The answers are lost when `ems-link` restarts, and the page says so. Another program on the same computer could answer in place of `ems-link`. That is acceptable on a development system. Before live use, the answers must be stored, or the two programs must prove to each other who they are.

A partner that only receives messages at its own address, and never reads, is shown as silent in quiet times.

The words are new. They are on the [list for sign-off](../reference/console-wording.md#912), and nobody has approved them.

## Confirmation

`internal/platform/consoleapi/consoleapi_test.go::TestTheConsoleSaysHowFar912sAnswersCanBeTrusted`, `::TestWhoMaySee912sAnswers`; `internal/platform/emshttp/answers_test.go::TestALostLinkKeepsTheLastAnswersAndSaysSo`, `::TestAnswersAreReadOnlyFromThisComputer`, `::TestAConsoleThatGoesAwaySaysNothingAboutTheLink`, `::TestTheLargestReplyCanBeRead`; `internal/emslink/threads_test.go::TestAThreadHasTheRequestThatStandsAndTheAnswersOf912`, `::TestThreadsHoldOnlyIncidentsThatAreOpen`, `::TestOneIncidentCannotFillTheReply`, `::TestAnAnswerToTheRequestThatStandsIsNeverLost`, `::TestARequestIsReceivedOnlyWithProof`; `cmd/ems-link/main_test.go::TestARequestReachesOnly912`; `cmd/console-api/main_test.go::TestRunRefusesTheDraftLinkWith912InProduction`. On PostgreSQL, with the console's own login role: `internal/platform/wiring/ems_integration_test.go::TestDeskCallsAreDueUntilSomebodyConfirms`, `::TestTheLastWordAboutAnAmbulanceCounts`, `::TestAResponderOnTheMenuReaches912`; `cmd/ems-link/serve_integration_test.go::TestServeSharesARealIncidentBothWays`. In the browser: `web/console/src/lib/ems.test.ts`, `web/console/src/components/ems.test.tsx`, `web/console/tests/ui/console-ui.spec.ts`.
