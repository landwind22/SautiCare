# Link with 912: interface reference

**Type:** Reference (Diátaxis) · **Last updated:** 2026-12-28 · **Decisions:** [ADR-0062](../adr/ADR-0062-ems-link-contract-and-sandbox.md), [ADR-0063](../adr/ADR-0063-three-ways-to-work-with-912.md), [ADR-0064](../adr/ADR-0064-coordinators-see-912s-answers-and-unconfirmed-calls.md), [ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md) · **Contract:** `api/ems/v1/openapi.yaml`, version 1.0-draft.3 · **Owner:** Sauti engineering · **Status:** draft, not agreed by the Ministry of Health or 912, not live

This page says what each message carries, where Sauti gets it, and what it waits for. The contract file is the source for exact types and rules.

## The three options

All three are built. All are off, and none is agreed.

| Option | What happens | How it is switched on | What is missing before live use |
|---|---|---|---|
| **A.** The desk by telephone | Sauti rings the ward's 912 centre about each red incident. A person presses 1 | `ems_desk_notify: true`, and `SAUTI_ARI_DIAL` | the numbers of the centres, the script and its recordings, enough lines, and approval that Sauti's coordinator acts when nobody confirms |
| **B.** Messages | 912 reads each step of a red incident and answers | `ems-link serve`, on a development system only. `ems_ambulance_request: true` lets responders ask for an ambulance | everything under [Before a live link](#before-a-live-link) |
| **C.** The community layer | registered community users move to Sauti, and Sauti runs that layer | `sautictl responder import`, on a development system only | the list, each person's consent, a place to store that consent, and a date |

Sauti's gazetteer has placeholder numbers in a range that reaches nobody. Option A therefore cannot ring a real centre yet.

## People and telephones, until messages are agreed

These parts need telephones and people, and no message between computers ([ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md)). All are built, off, and not agreed with 912.

| Need | How | Switch |
|---|---|---|
| Sauti tells 912 about a red incident | Sauti rings the desk (Option A), at most three times. The person who answers presses 1 | `ems_desk_notify` |
| Somebody acts when the desk does not confirm | if nobody has confirmed about 3 minutes after dispatch began, Sauti rings its own coordinator, who telephones 912. The console shows it as well | part of `ems_desk_notify` |
| 912 asks Sauti for a responder | 912 telephones a Sauti coordinator, who enters the case in the console's section "912". Sauti triages it and alerts responders as for any other report | `ems_phoned_cases` |
| Both sides name the same case | the 10-digit reference that Sauti gives. The voice line and the desk call say it, a USSD caller sees it, and the console shows it to the coordinator in groups to read out | none |
| A coordinator speaks to a red caller | the caller is put through as soon as the place is known | `red_to_coordinator` |

Before you switch any of them on:

1. The PI approves `red_to_coordinator` and `silent_to_coordinator` through the amendment gate, and a coordinator is on duty day and night.
2. The DPO agrees to the records of `ems_phoned_cases`: a new channel value, a flag, and in the audit ledger who entered the case. 912's own case number is not kept.
3. The Ministry, 912 and the Medical Director approve `ems_desk_notify` ([ADR-0063](../adr/ADR-0063-three-ways-to-work-with-912.md)). 912 agrees who answers Sauti's calls, which number it telephones to hand over a case, and that both sides use Sauti's reference.
4. The operator sets `SAUTI_OUTBOUND_LINES` from the number of calls that the trunk carries at once, so that alert calls and desk calls leave lines for callers. To guarantee lines for them, the trunk reserves some for incoming calls.

## Try it

You need Go and this repository. The first three commands use no database, and all data is synthetic.

| Command, after `SAUTI_ENV=dev go run ./cmd/ems-link` | What it does |
|---|---|
| `demo` | plays two emergencies through every message and prints them |
| `sandbox` | serves the contract at `https://127.0.0.1:7870` for a partner's developer |
| `desk` | opens a page at `http://127.0.0.1:7871` on which staff practise the part of the 912 desk |
| `serve` | serves the red incidents of a development system from its database. It needs `SAUTI_OP_READONLY_DSN` |

All four listen on this computer only.

**The sandbox** starts an emergency at once and another one every two minutes. Each runs 10 times faster than in life; `-pace` and `-every` change that. Every second emergency is a second call about the one before it, as long as that one has not ended. It merges, is split off again, and its ambulance request and handover are withdrawn. Ten minutes after an emergency ends, in its own time, Sauti asks for its erasure.

The sandbox writes test certificates to `var/ems-sandbox` and prints a `curl` command that reads the messages for 912. Use `facility.pem` and `facility-key.pem` to read as a facility. The certificates are valid for one day. A new start uses them again while they are good for at least another hour. After that it writes a new set with a new authority, so load all the files again. A new start forgets everything else: an old read position gets `invalid_cursor`, and an old reference gets `unknown_reference`.

**The desk** shows the emergencies that wait for an answer first. It sends nothing by itself. "Practise a lost link" cuts the connection, so that staff can practise going back to the telephone. The page works on a phone, with a keyboard alone, and with a screen reader's announcements. No person who uses a screen reader has tested it.

**`serve`** reads the database once a second and changes nothing in it. Its certificates are in `var/ems-serve`, apart from those of the sandbox. Name the facilities whose handovers the facility system may read with `-facilities`; without it that system reads nothing. A new gazetteer version shows in the reference data within seconds. An incident whose latest state cannot be sent counts in `withheld`, and 912 should then telephone Sauti. It counts until it can be sent, or until it has not changed for 48 hours. Health, counters and what 912 has answered are at `http://127.0.0.1:7872` (`/readyz`, `/metrics`, `/answers`). [The console](#what-coordinators-see) shows the answers. With `-to`, `-to-ca` and `-to-pin` it also sends each message to a partner's own address on this computer. It shares incidents that changed in the last 48 hours.

## What coordinators see

The console's section "912" shows two things ([ADR-0064](../adr/ADR-0064-coordinators-see-912s-answers-and-unconfirmed-calls.md)). The board marks the same incidents, and an open incident has a part about 912.

| Part | Where it comes from | What it needs |
|---|---|---|
| Calls to the desk that nobody confirmed (Option A), and the responder's request | the incident's own events | nothing |
| What 912 has answered (Option B) | `ems-link serve`, read live | `SAUTI_EMS_ANSWERS_URL=http://127.0.0.1:7872/answers` for `console-api`, on a development system only |

The console says since when it could not read the answers, since when 912 has been silent, and whether 912 has a request, may have it, or was not given it ([ADR-0065](../adr/ADR-0065-what-shows-that-912-has-a-request.md), [ADR-0066](../adr/ADR-0066-only-a-clear-no-shows-that-912-has-nothing.md)). It never says "no answer" when it cannot tell, and it marks an answer to a request that was taken back "for an earlier request". Only incidents that are not over are shown, 500 at most and 20 reports on units for each, and the page says how many are left out. The answers are not stored: after a restart of `ems-link` the earlier ones are gone, and the page says so. A partner that only receives messages at its own address (`-to`) and never reads shows as silent in quiet times.

A coordinator cannot record that they telephoned 912. The incident stays on the list until it ends.

With `ems_phoned_cases` on, the section also has the form for a case that 912 phones in ([ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md)). An incident that came this way says so, and Sauti does not ring the desk about it.

## Messages

| Message | Direction | Carries | Source in Sauti today |
|---|---|---|---|
| `incident.created` | Sauti to 912 | the whole incident record, from T2 | event log |
| `incident.updated` | Sauti to 912 | the whole incident record again, when something in it changed | event log |
| `ambulance.requested` | Sauti to 912 | a request ID, a reason code and the location | the responder's menu, off by default. The reason is a placeholder |
| `ambulance.request_withdrawn` | Sauti to 912 | the request ID | the responder's menu; the arrival at a facility; the end of the incident |
| `incident.erasure_requested` | Sauti to both | the reason: withdrawn consent, or end of retention | none: not connected to the retention agent |
| `handover.record` | Sauti to the facility | facility, severity, category, age band | the arrival at a facility. Sauti does not know the destination earlier |
| `handover.withdrawn` | Sauti to the facility | facility | none |
| `incident.acknowledged` | 912 to Sauti | 912's own incident number, if it opened one | not kept yet |
| `ambulance.status` | 912 to Sauti | the answer to a request, or a unit's status, expected arrival and destination | not kept yet |
| `handover.confirmed` | facility to Sauti | facility, receiving unit; the time is `occurred_at` | not kept yet |

"Not kept yet" means that `ems-link` holds the message in memory. A table for it needs the DPO's approval first.

## What each field waits for

| Field | In the draft | Waits for |
|---|---|---|
| Reference, severity, category, age band, status, T1 to T7 | yes | agreement on the names, and a table that maps Sauti's five categories to the partner's incident types |
| Ward, landmark, 500 m zone | yes | the same places on both sides; `GET /ems/v1/reference-data` gives Sauti's wards and facilities, and the landmarks and the grid still need a way to be shared |
| Position of the landmark | yes | agreement that a public place's position may be sent |
| Position of the caller | no | Sauti does not collect it |
| Roles that have arrived | yes | agreement |
| Transport mode | no | the live system does not record it |
| Reason for an ambulance request | placeholder codes | the clinical team and the Ministry |
| Ambulance status | seven codes | 912's own list |
| Receiving unit | eight codes | the facilities' own list |
| Form of 912's incident numbers and call signs | a placeholder form | 912. Its own form must replace the placeholder before use |
| Sex, vital signs, consciousness, care given on scene | no | agreement, the clinical team, and the DPO: each is a new kind of record |
| Names, telephone numbers, national IDs, notes | never | there is no field for them |

**What the checks can and cannot do.** An unknown field is refused, and so is an identifier that reads as a telephone or national identification number. No check can tell a person's name from a code. Only the agreed form of a partner's identifiers keeps a name out, so agree it before use.

**Sensitivity.** Each field in the contract has an `x-data-class`. Severity, category, age band and the reason are about a person's health. Uganda's Data Protection and Privacy Act, 2019, treats health status as special personal data (section 9). The DPO decides on what basis it may be shared.

## What the draft does not cover

| Subject | Where it stands |
|---|---|
| A telephone call to the 912 desk for each red incident | Option A. It is not part of this contract |
| An SMS to the 912 desk | not built |
| Several 912 centres | the draft knows one 912 partner, which sees every shared incident. The gazetteer already ties each ward to a dispatch centre ([ADR-0045](../adr/ADR-0045-moh-reference-data-and-dispatch-hubs.md)), so incidents can be divided once that is agreed |
| Sending to a partner's own address | `serve -to`, to this computer only |
| Monthly indicators for the Ministry | not part of the link. Sauti has a separate DHIS2 export ([ADR-0046](../adr/ADR-0046-moh-sp2-kpi-mpdsr-hnap-reporting.md)) |
| Ambulance bases and parishes | no field. The reference data has Sauti's wards and facilities only |
| HL7 FHIR | deferred until the fields are agreed |
| Telling each other about a data breach | a term of the data-sharing agreement, and not a message |

## What has to be agreed

| Question | Who decides |
|---|---|
| How soon must 912 answer a request, and what does Sauti do when it does not? | the Medical Director and 912 |
| Which severities are shared? | the PI, the Medical Director and 912 |
| Who at 912 presses "seen", and what does Sauti do when nobody does? | 912 and the coordinators |
| What do both sides do while the link is down? This belongs to [P-12](open-decisions.md#p-12-dispatch-by-hand-when-the-operational-store-is-down). | the Medical Director and 912 |
| What must be erased, by when, and how is it confirmed? | the DPO and 912 |
| Which 912 centre receives which incidents? | the Ministry and 912 |
| Who telephones 912 when nobody at the desk confirms a call of Option A, and is that recorded? | the Medical Director, the coordinators and the DPO |
| When may a responder ask for an ambulance? | the clinical team and the Ministry |
| Which wards move to Sauti, when, and who asks each community user for consent? | the PI, the Ministry and the DPO |
| How does each side tell the other about a data breach, and how fast? | the DPO and 912 |
| How long does an old version go on working? | both engineering teams |

## Compared with published guidance

| Guidance | What Sauti does |
|---|---|
| [NIST SP 800-228](https://doi.org/10.6028/NIST.SP.800-228-upd1), a specification and an owner for each API (REC-API-1, 2, 4) | the contract file, checked against the code by a test |
| Sensitivity of each field (REC-API-6, 7) | `x-data-class`, and a test that no field lacks it |
| Authenticate, authorise, then validate (REC-API-14) | certificate, partner list and message type come before the content |
| Limits for each caller (REC-API-15, 16) | 10 requests a second, bursts of 60, 8 at a time, 16 KiB, and time limits |
| Block one caller at once (REC-API-17) | a partner that is taken off the list is refused from its next request |
| Watch use and refusals (REC-API-18) | counters, a log line without incident data for each message that arrives and each refusal, and the time that the quietest partner has been silent. An ordinary read is logged at debug level only, which the sandbox does not show. The sandbox keeps the counters and does not publish them. `serve` publishes them on this computer |
| NENA's [EIDO](https://kb.nena.org/wiki/EIDO_(Emergency_Incident_Data_Object)), the North American format for this purpose | the same idea: each message is a snapshot of the whole incident. The fields are not mapped. If 912's system reads EIDO, map them then |

EENA's [overview of 2024](https://eena.org/wp-content/uploads/2024_01_17_PSAPs-and-EROs-data-Exchange-PDF.pdf) finds no common European standard for this exchange. A small contract that can be mapped later is therefore a reasonable start.

## Before a live link

1. The field map and the questions above are agreed, line by line.
2. The data-sharing agreement is signed.
3. The DPO approves the records for what 912 and a facility send.
4. Both servers are in Uganda, and the hosts are on the egress allowlist.
5. Each side has issued certificates and given the pins of its servers, and names a contact for day and night.
6. Sauti adds storage for the read positions and the messages that wait, and alerts on a silent partner and on messages that wait. The console's view of 912 then reads the stored answers, and not those in memory.
7. Both sides test together with synthetic data, including a lost link, and 912 staff have practised.

`cmd/ems-link` refuses production until this work is done.
