---
status: accepted
date: 2026-12-26
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0002; ADR-0020; ADR-0045; ADR-0058; ADR-0059; RFC 9457; OpenAPI 3.1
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

- **Messages.** `internal/emslink` defines nine message types in one envelope. A test compares the code with the contract, field by field and list by list.
- **Two ways to connect.** A partner reads with `GET /ems/v1/messages` and answers with `POST /ems/v1/messages`, so an HTTPS client is enough. A partner that has its own address can be sent the same messages by `internal/platform/emshttp`.
- **Derived, not stored.** `emslink.Builder` derives the messages from an incident's event log. The message ID is the event's ID, so the same events and the same gazetteer version give the same messages. With another version the same event would name a place differently under the same ID, and a receiver would refuse it. After an outage they are derived and sent again, and the receiver drops those it has. Sauti needs no new table to send.
- **Whole records.** Each incident message carries the whole shared record and a revision, so a later message repairs a lost one.
- **Closed content.** Every value is a code, a time, a number or a public place. An unknown field or a null is refused, in both directions. An identifier that reads as a telephone number is refused, also when separators split it. An error names the field and never repeats the value.
- **Access.** The partners and what each may do are in `internal/emslink`. Both sides use TLS 1.3 with certificates. Sauti keeps a list of accepted public keys. Each partner reads and sends only its own message types, and writes only about what it could read. A facility system sees and confirms only the handovers addressed to the facilities that it serves.
- **Which incidents.** The caller of the builder names the severities to share. The sandbox shares red ones. An incident is shared from T2.

Four things were added to the simplest exchange, because it does not work without them: a refusal by 912 (`declined`), a way to take back a request (`ambulance.request_withdrawn`), a pointer from a merged call to the incident that continues (`merged_into`), and a request to delete what was shared (`incident.erasure_requested`).

**What is not connected.** `cmd/ems-link` runs a demo and a sandbox with synthetic data on this computer only. It reads no Sauti database, contacts no other system, and refuses production. What a partner sends is kept in memory, because ambulance status and handover times would be a new kind of record.

## Consequences

A partner's developer can build and test against the sandbox now. A change to an agreed field shows up as a failed test, not as a surprise.

Before a live link, these are still needed: an agreed field map, a signed data-sharing agreement, the DPO's approval of the new records, certificates and hosts in Uganda, a rate limit, a reader of the operational store, and a page for coordinators that shows what 912 answered. [The interface reference](../reference/ems-link.md) lists what each field waits for.

Two parts of the exchange have no source in Sauti yet. No event says that a responder asks for an ambulance. No event names the destination before arrival, so a handover record cannot be addressed until one does.

If 912 does not answer, nothing in Sauti changes: responders are alerted as before, and the coordinator remains the safety net.

## Confirmation

`internal/emslink/contract_test.go::TestContractMatchesTheCode`, `::TestContractExamplesAreValidMessages`; `internal/emslink/message_test.go::TestDecodeRefusesWhatTheContractDoesNotName`; `internal/emslink/build_test.go::TestTheSameEventsGiveTheSameMessages`, `::TestNoInternalIdentifierLeavesInAMessage`; `internal/emslink/exchange_test.go::TestDeliverResumesInOrderAfterAFailure`; `internal/platform/emshttp/emshttp_test.go::TestOnlyAListedCertificateGetsIn`, `::TestEachPartnerReadsOnlyItsOwnMessages`, `::TestClientReachesOnlyAllowedHTTPSHosts`; `internal/emslink/exchange_test.go::TestAFacilityHasOnlyItsOwnHandovers`; `cmd/ems-link/main_test.go::TestRunRefusesProduction`, `::TestSandboxStaysOnThisComputer`.
