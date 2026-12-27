---
status: accepted
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0062; ADR-0063; ADR-0064
informed: Principal Investigator, Medical Director, Data Protection Officer
---
# ADR-0065: What shows that 912 has a request, and what the console says without it

## Context and Problem Statement

[ADR-0064](ADR-0064-coordinators-see-912s-answers-and-unconfirmed-calls.md) says "No answer yet" only with proof that 912 has the request. Without proof the console said "912 has not been given this request". A review of the merged code found two cases in which that is untrue:

- 912 read the page with the request, and its link failed before it asked for the next page. Or 912's own address took the message, and the answer was lost. 912 may then have the request.
- The responder asked while the incident was yellow, and it turned red later. Only then does Sauti publish the request. The console counted from the moment of asking, so it gave 912 no time.

What may the console say when there is no proof?

## Decision Outcome

Chosen: three states, decided by `ems-link` for each request, in memory only.

| What `ems-link` knows | What the console says |
|---|---|
| **Received.** 912 asked for what follows the request, its own address took it, or it answered it | "No answer yet", or the answer |
| **Given.** Sauti handed the request out, and nothing shows that it arrived | "The console cannot tell whether 912 has this request." |
| **Neither.** 912 has not asked for it, could not be reached, turned Sauti's certificate down, answered with an error, or refused it | "912 has not been given this request." in red |

A published request has 15 seconds from its publication, by the clock of the server, before the console says one of the last two. Until then it is "on its way". A request that `ems-link` published before it last started counts as unknown, because the proof is lost with a restart.

This replaces the row "912 does not have the request" and the paragraph about proof in ADR-0064. The rest of ADR-0064 stands.

## Considered Options

* **Three states** (chosen).
* **Two states, and a longer wait.** Rejected: a link that fails stays failed for longer than any wait, and the statement stays untrue.
* **Say "cannot tell" whenever there is no proof.** Rejected: it hides the case that needs a person most, a 912 address that is down or that refuses the request.

## Consequences

The red words now mean that 912 does not have the request. A coordinator can act on them.

"Cannot tell" can stay for as long as 912 is silent. The section then also says since when 912 has not been in contact.

A partner that never sends `after` never proves that it read anything. The contract asks for it.

No table, column, event or flag is added. The words are on the [list for sign-off](../reference/console-wording.md#912).

## Confirmation

`internal/emslink/threads_test.go::TestARequestIsReceivedOnlyWithProof`; `internal/platform/emshttp/emshttp_test.go::TestClientSortsAnswersIntoDoneRefusedAndLater`, `::TestReadingInPagesLosesAndRepeatsNothing`; `cmd/ems-link/main_test.go::TestARequestReachesOnly912`, `::TestAPushIsNotedAsItWent`; `cmd/ems-link/serve_integration_test.go::TestServeSharesARealIncidentBothWays`; `web/console/src/lib/ems.test.ts`, `web/console/src/components/ems.test.tsx`.
