---
status: accepted
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0062; ADR-0063; ADR-0065
informed: Principal Investigator, Medical Director, Data Protection Officer
---
# ADR-0066: Only a clear "no" shows that 912 has nothing

## Context and Problem Statement

[ADR-0065](ADR-0065-what-shows-that-912-has-a-request.md) lets the console say in red "912 has not been given this request" only when `ems-link` states it. A review of the merged code found that `ems-link` stated it too easily, and in two cases not when it should:

- While 912 was taking the request, `ems-link` had not noted yet that it went out. 912 can take 10 seconds to answer.
- An answer of 503 counted as a "no". A proxy can send it after 912 kept the message. Sauti's own interface answers 503 for any unexpected failure.
- Each TLS alert from 912 counted as a certificate that 912 turned down.
- If an old connection had just closed and 912 was down, the request counted as handed out, although nothing was sent.
- A `HEAD` request to the feed, which a health check may send, counted as handing out the messages. Its answer carries none.

What shows that 912 has nothing?

## Decision Outcome

Chosen: each result means "nobody can tell", unless it is one of these.

| Result | Meaning |
|---|---|
| 912 asks for what follows the request, answers it, or answers the push with a 2xx | 912 has it |
| No connection was made | 912 has nothing |
| 912's TLS turns Sauti's certificate or access down | 912 has nothing |
| 912 answers the push with a 4xx, or sends it elsewhere with a 3xx other than 303 | 912 has nothing |
| 912 asked for no page with the request, and nothing was pushed | 912 has nothing |

"912 has nothing" holds only if no earlier copy may have arrived.

`ems-link` notes that a message goes out before it goes out, on the connection that carries it. It takes the note back only after one of the results in the table that mean "nothing".

This replaces the paragraph "Not every error means that 912 has nothing" in ADR-0065. The rest of ADR-0065 stands.

## Considered Options

* **List what proves a "no"** (chosen). A result that nobody thought of then gives "cannot tell".
* **List what leaves it open**, as before. Rejected: the review found three results that were missing from that list.
* **Agree with 912 that a 503 means that nothing was kept.** Rejected for now: 912 has no published interface, and a proxy in front of it would not know the rule.

## Consequences

A coordinator sees "cannot tell", and not the red words, while 912's own address answers 503. The section still says when 912 was last in contact.

The red words stay for the case that needs a person most: an address that cannot be reached or that refuses the request.

No table, column, event or flag is added, and no words on the screen change.

## Confirmation

`internal/emslink/threads_test.go::TestARequestIsReceivedOnlyWithProof`; `internal/platform/emshttp/emshttp_test.go::TestClientIsCertainOnlyWithProof`, `::TestClientSortsAnswersIntoDoneRefusedAndLater`, `::TestReadingInPagesLosesAndRepeatsNothing`; `cmd/ems-link/serve_integration_test.go::TestServeSharesARealIncidentBothWays`.
