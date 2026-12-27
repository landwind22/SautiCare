---
status: accepted; superseded in part by ADR-0066 (2026-12-27)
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
| **Not given.** 912 has not asked for it, could not be reached, or turned away the only copies that Sauti sent | "912 has not been given this request." in red |
| **Neither.** Sauti handed the request out, and nothing shows whether it arrived | "The console cannot tell whether 912 has this request." |

**The red words need a positive statement.** `ems-link` says `not_given`. If that is absent for a request in the feed, the console cannot tell. An older `ems-link` or `console-api` does not send it.

**A later refusal does not take back an earlier copy.** If 912 did not answer the first try and refuses the second, it may have kept the first.

**Not every error means that 912 has nothing.** A 500, 502 or 504 can follow after 912 kept the message, so nobody can tell. A 503, a refusal, a refused connection and a certificate that 912 turns down mean that it did not take the message.

**The 15 seconds start when 912 can first read the request.** That is `published_at`, the moment at which `ems-link` puts the request in the feed. It can be later than the event, when the incident turns red late or when the feed is behind. For those 15 seconds the request is "on its way".

**A restart loses the proof.** A request that is older than the last start of `ems-link` counts as unknown until 912 shows that it has it.

This replaces the row "912 does not have the request" and the paragraph about proof in ADR-0064. The rest of ADR-0064 stands.

## Considered Options

* **Three states, with "not given" as the one that must be stated** (chosen).
* **Three states, with "given" as the one that must be stated.** Rejected: a service that does not know the field then causes the red words.
* **Two states, and a longer wait.** Rejected: a link that fails stays failed for longer than any wait, and the statement stays untrue.
* **Say "cannot tell" whenever there is no proof.** Rejected: it hides the case that needs a person most, a 912 address that is down or that refuses the request.

## Consequences

The red words now mean that 912 does not have the request. A coordinator can act on them.

"Cannot tell" can stay for as long as 912 is silent. The section then also says since when 912 has not been in contact.

A partner that never sends `after` never proves that it read anything. The contract asks for it.

No table, column, event or flag is added. The words are on the [list for sign-off](../reference/console-wording.md#912).

## Confirmation

`internal/emslink/threads_test.go::TestARequestIsReceivedOnlyWithProof`, `::TestARequestIsTimedFromWhenItCanBeRead`; `internal/platform/emshttp/emshttp_test.go::TestClientSortsAnswersIntoDoneRefusedAndLater`, `::TestReadingInPagesLosesAndRepeatsNothing`; `cmd/ems-link/main_test.go::TestARequestReachesOnly912`, `::TestAPushIsNotedAsItWent`; `cmd/ems-link/serve_integration_test.go::TestServeSharesARealIncidentBothWays`; `web/console/src/lib/ems.test.ts`, `web/console/src/components/ems.test.tsx`.
