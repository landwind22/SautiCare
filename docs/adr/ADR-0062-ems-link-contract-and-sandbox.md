---
status: accepted
date: 2026-12-26
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0002; ADR-0020; ADR-0045; ADR-0058; ADR-0059; RFC 9457; OpenAPI 3.1; NIST SP 800-228; NENA EIDO overview
informed: Principal Investigator, Medical Director, Data Protection Officer
---
# ADR-0062: A draft contract for the link with 912, with a sandbox and no live connection

## Context and Problem Statement

Sauti covers the report, the triage, the community responder and the way to a facility. The 912 call and dispatch centre covers ambulances. Neither can see the other. How should the two exchange an incident, before anyone has agreed on the fields, without a new kind of record and without risk to dispatch?

## Decision Drivers

* 912 decides about ambulances. Sauti only asks.
* No telephone number, name or free text leaves Sauti (hard constraints 5 and 6).
* Personal data stays in Uganda (hard constraint 1).
* A new kind of record needs the DPO first (hard constraint 12).
* Dispatch never waits for another system (hard constraint 14).
* The partner may have no interface that Sauti can call.

## Considered Options

* **One message format, served by Sauti, that a partner reads and answers.**
* A call from Sauti to an interface at the partner. Rejected as the only way, because the partner may have none. The same messages can also be sent this way.
* HL7 FHIR R4 from the start. Deferred. No field is agreed yet, and a mapping can follow once they are.
* Reading and writing each other's database. Rejected. It shares far more than an incident record.

## Decision Outcome

Chosen: the draft contract `api/ems/v1/openapi.yaml`, with working code on Sauti's side and a sandbox. **Neither the Ministry of Health nor 912 has agreed to it.**

- **Messages.** `internal/emslink` defines ten message types in one envelope. A test compares the code with the contract, field by field and list by list.
- **Two ways to connect.** A partner reads with `GET /ems/v1/messages` and answers with `POST /ems/v1/messages`, so an HTTPS client is enough. A partner that has its own address can be sent the same messages by `internal/platform/emshttp`.
- **Derived, not stored.** `emslink.Builder` derives the messages from an incident's event log. The message ID is the event's ID, so the same events give the same messages. The gazetteer version that the event names and the list of shared severities belong to that: with others, the same ID would carry other content, and a receiver would refuse it. After an outage the messages are derived and sent again, and the receiver drops those it has.
- **One incident never holds up another.** Order matters within an incident only. `emslink.Delivery` holds back an incident whose message fails, goes on with the others, and drops nothing. It reads the feed before it sends, so that an erasure takes back what waits. An incident that fails goes to the end of the line, so that a few that fail cannot keep the rest from being tried. What a partner refuses goes to a person. If an event cannot be read, the messages before it are still sent.
- **Honest places.** If a landmark is not in the gazetteer version, 912 gets the zone marked as uncertain. If only the ward is known, 912 gets no zone, because the middle of a ward looks like an exact place and is not one.
- **Whole records.** Each incident message carries the whole shared record and a revision, so a later message repairs a lost one.
- **Closed content.** Every value is a code, a time, a number or a public place. An unknown field or a null is refused, in both directions. An identifier that reads as a telephone or national identification number is refused, also when separators split it. An identifier that starts with its date is safe. A name cannot be recognised, so only one form of a partner's identifiers is accepted. The sandbox enforces a placeholder. The form that 912 agrees to must replace it before use. An error names the field and never repeats the value.
- **Access.** The partners and what each may do are in `internal/emslink`. Both sides use TLS 1.3 with certificates, and each knows the other by the public key and not by the authority alone. Each partner reads and sends only its own message types, and writes only about what it could read. A facility system sees and confirms only the handovers addressed to the facilities that it serves. Each partner has its own limits. An expired certificate, or one taken off the list, is refused from the next request.
- **Meaning.** The contract defines every status. "Seen" and "taken over" are answers of a person and are never sent by a program. A time that cannot be right is refused, because one status from a wrong clock would count as the newest for ever.
- **A silent link is visible.** Each page of messages says when Sauti last read its records, so an old one differs from an empty one. Sauti measures how long the quietest partner has been silent.
- **Which incidents.** The caller of the builder names the severities to share. The sandbox shares red ones. An incident is shared from T2.

Some things were added to the simplest exchange, because it does not work without them: `accepted` and `declined`, a way to take back a request or a handover, a pointer from a merged call to the incident that continues (`merged_into`), and a request to delete what was shared (`incident.erasure_requested`).

**A practice desk.** `cmd/ems-link desk` is a page on which staff play the 912 desk with synthetic data. The public ambulance demo lets the platform send the ambulance. This page shows the proposed rule: Sauti asks, and a person at 912 decides. Dispatchers can try it before any field is agreed.

**What is not connected.** This was so on 2026-12-26. [ADR-0063](ADR-0063-three-ways-to-work-with-912.md) adds `ems-link serve` for a development system. `cmd/ems-link` runs a demo, a sandbox and the practice desk with synthetic data on this computer only. It reads no Sauti database, contacts no other system, and refuses production. What a partner sends is kept in memory, because ambulance status and handover times would be a new kind of record.

## Consequences

A partner's developer can build and test against the sandbox now. A change to an agreed field shows up as a failed test, not as a surprise.

Before a live link, these are still needed: an agreed field map, a signed data-sharing agreement, the DPO's approval of the new records, certificates and hosts in Uganda, a reader of the operational store, storage for what waits to be sent, alerts, and a page for coordinators that shows what 912 answered. [The interface reference](../reference/ems-link.md) lists what each field waits for.

Two parts of the exchange had no source in Sauti when this was written. ADR-0063 adds both, switched off. No event says that a responder asks for an ambulance. No event names the destination before arrival, so a handover record cannot be addressed until one does.

The draft has one 912 partner that sees every shared incident. [ADR-0045](ADR-0045-moh-reference-data-and-dispatch-hubs.md) expects several regional centres. Before a second one joins, a partner's scope must name its wards or its centre, as a facility's scope names its facilities. The interface reference lists what else the draft does not cover.

If 912 does not answer, nothing in Sauti changes: responders are alerted as before, and the coordinator remains the safety net.

Two independent reviews of the first draft led to the second. One reviewer built a client from the contract alone and found where it had to guess. The other attacked the running code. The rules on delivery, places, meaning, clocks and erasure come from them.

## Confirmation

`internal/emslink/contract_test.go::TestContractMatchesTheCode`, `::TestTheContractStatesTheTimeLimits`, `::TestContractExamplesAreValidMessages`, `::TestEveryFieldHasADataClass`; `internal/emslink/message_test.go::TestDecodeRefusesWhatTheContractDoesNotName`, `::TestDatedIncidentNumbersPassEveryDay`, `::TestOnlyTheAgreedFormOfAnIdentifierPasses`; `internal/emslink/build_test.go::TestTheSameEventsGiveTheSameMessages`, `::TestNoInternalIdentifierLeavesInAMessage`, `::TestAnUnknownPlaceIsNeverSentAsALandmark`; `internal/emslink/delivery_test.go::TestOneIncidentThatFailsDoesNotHoldUpAnother`, `::TestFailingIncidentsDoNotStarveTheOthers`, `::TestNothingErasedIsSentWhenThePartnerRecovers`, `::TestALinkThatIsDownLosesNothingAndIsNotFlooded`; `internal/emslink/exchange_test.go::TestAFacilityHasOnlyItsOwnHandovers`, `::TestAnErasureRemovesWhatTheJournalHeld`; `internal/platform/emshttp/emshttp_test.go::TestOnlyAListedCertificateGetsIn`, `::TestEachPartnerReadsOnlyItsOwnMessages`, `::TestClientReachesOnlyAllowedHTTPSHosts`; `internal/platform/emshttp/guard_test.go::TestEachPartnerHasItsOwnLimit`; `internal/platform/emshttp/contract_test.go::TestTheContractStatesTheLimitsAndEveryError`; `cmd/ems-link/main_test.go::TestRunRefusesProduction`, `::TestNothingListensForOthers`. `web/console/tests/desk/desk.spec.ts` checks the practice desk in a browser.
