# Link with 912: interface reference

**Type:** Reference (Diátaxis) · **Last updated:** 2026-12-26 · **Decision:** [ADR-0062](../adr/ADR-0062-ems-link-contract-and-sandbox.md) · **Contract:** `api/ems/v1/openapi.yaml` · **Status:** draft, not agreed by the Ministry of Health or 912, not live

This page says what each message carries, where Sauti gets it, and what it waits for. The contract file is the source for exact types.

## Try it

You need Go and this repository. No database is used.

```bash
SAUTI_ENV=dev go run ./cmd/ems-link demo      # one synthetic incident through every message
SAUTI_ENV=dev go run ./cmd/ems-link sandbox   # serves the contract at https://127.0.0.1:7870
```

The sandbox writes test certificates to `var/ems-sandbox` and prints a `curl` command that reads the messages for 912. Use `facility.pem` and `facility-key.pem` to read as a facility. The certificates are valid for one day. The sandbox listens on this computer only.

## Messages

| Message | Direction | Carries | Source in Sauti today |
|---|---|---|---|
| `incident.created` | Sauti to 912 | the whole incident record, from T2 | event log |
| `incident.updated` | Sauti to 912 | the whole incident record again, when something in it changed | event log |
| `ambulance.requested` | Sauti to 912 | a request ID, a reason code and the location | none: no event asks for an ambulance |
| `ambulance.request_withdrawn` | Sauti to 912 | the request ID | none |
| `incident.erasure_requested` | Sauti to both | the reason: withdrawal, or end of retention | none: not connected to the retention agent |
| `handover.record` | Sauti to the facility | facility, severity, category, age band | none: the destination is unknown before arrival |
| `incident.acknowledged` | 912 to Sauti | 912's own incident ID, if it opened one | not kept yet |
| `ambulance.status` | 912 to Sauti | status, unit, expected arrival | not kept yet |
| `handover.confirmed` | facility to Sauti | facility, receiving unit; the time is `occurred_at` | not kept yet |

"Not kept yet" means that the sandbox holds the message in memory. A table for it needs the DPO's approval first.

## Fields and what they wait for

| Field | In the draft | Waits for |
|---|---|---|
| Reference, severity, category, age band, status, T1 to T7 | yes | agreement on the names, and a table that maps Sauti's five categories to the partner's incident types |
| Ward, landmark, 500 m zone | yes | the same places on both sides; `GET /ems/v1/reference-data` gives Sauti's wards and facilities, and the landmarks and the grid still need a way to be shared |
| Position of the landmark | yes | agreement that a public place's position may be sent |
| Position of the caller | no | Sauti does not collect it |
| Roles that have arrived | yes | agreement |
| Transport mode | no | the live system does not record it |
| Reason for an ambulance request | placeholder codes | the clinical team and the Ministry |
| Ambulance status | six codes | 912's own list |
| Sex, vital signs, consciousness, care given on scene | no | agreement, the clinical team, and the DPO: each is a new kind of record |
| Names, telephone numbers, national IDs, notes | never | they are refused in both directions |

## Rules for both sides

- **Sending again.** After no answer, or an answer in the 5xx range, send the same message with the same `message_id`. The first answer is 201 and a repeat is 200. The same ID with other content is 409.
- **Order.** The feed gives messages in the order in which Sauti published them. A read position belongs to one feed. After `invalid_cursor`, read again from the beginning. Ignore an incident record whose `revision` is lower than the one you hold. Order ambulance messages by `occurred_at`.
- **Merged calls.** Two calls about one emergency become one incident. The record that ends has the status `merged` and names the other in `merged_into`. A coordinator can split them again, and the status then goes back to `dispatching`.
- **Identifiers.** Agree the format of incident IDs and unit names before use. One that reads as a Ugandan telephone number is refused, even if it is not one.
- **Facilities.** A facility system sees and confirms only the handovers addressed to the facilities that it serves. If the patient goes to another facility, Sauti sends that one its own record.
- **Errors.** Each error has a `code` that does not change and a `detail` for people. The contract lists the codes.
- **Versions.** Every message names `schema_version`. While it says `draft`, any field may change.

## Before a live link

1. The field map is agreed, line by line.
2. The data-sharing agreement is signed.
3. The DPO approves the records for what 912 and a facility send.
4. Both servers are in Uganda, and the hosts are on the egress allowlist.
5. Each side has issued certificates, and names a contact for day and night.
6. Sauti adds a reader of the operational store that uses the gazetteer version in force for each incident, a rate limit, monitoring, and a view for coordinators.
7. Both sides test together with synthetic data, including a lost connection.

`cmd/ems-link` refuses production until this work is done.
