# Runbook: Voice line not served (ivr-controller or ARI down)

| Field | Value |
|---|---|
| Owner | On-call engineer |
| Severity | SEV-1 (a basic-phone intake channel is down; callers reach a coordinator instead) |
| Alert / trigger | the pages `SautiVoiceLineDown`, `SautiVoiceHandoverHigh`, `SautiIVRHandoverUnrecorded` and `SautiIVRHandoverLost`; the warnings `SautiVoiceLookupFailing` and `SautiAsteriskUnsupported`; synthetic IVR call fails (M7); ivr-controller `/readyz` failing (`operational_db` or `ari_events`); no `ivr-controller running` after a restart; `ivr call handed to the coordinator fallback`, `ivr answer failed`, `ivr intake failed`, `ivr play failed` or `ivr prompt failed to play` log lines; `voice_handed_over` escalations; tier 3: the page `SautiEscalationUnacknowledged` (intake-gw), and `SautiEscalationSignalStale` on its own when that signal is stale |
| Last reviewed: | 2026-12-28 |
| Last drilled | not yet drilled |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary
The toll-free line is answered by Asterisk, which hands each call to the `sauti-ivr` Stasis application that ivr-controller serves over ARI. A call is never simply hung up because Sauti cannot serve it (hard constraint 14):
- If the Stasis application is not registered (ivr-controller down, ARI event stream disconnected), `Stasis()` fails at once and the dialplan sends the call to the `sauti-ivr-fallback` context (`telephony/asterisk/extensions.conf`): the bilingual recording `sauti/fallback`, then a dial to the on-call coordinators (`${SAUTI_COORDINATOR_DIAL}`, provisioned in P0).
- If ivr-controller is up but cannot serve a call, it hands that call to the same context with ARI `continue`: Asterisk refuses to answer it, intake fails or does not answer within its 3 s deadline, a question cannot be played or its playback fails, the caller presses three wrong keys on one question, or the caller goes silent after answering a screen ([ADR-0034](../adr/ADR-0034-every-failure-path-ends-with-a-person.md)). A call silent from the very first prompt is still hung up, as a pocket dial. Other calls are unaffected: each call runs on its own worker with its own deadlines.
- A caller with a helper on the way, or a responder with an alert or an incident, first hears one choice ([ADR-0067](../adr/ADR-0067-one-code-and-one-number.md)). If that prompt is refused, fails or gets no answer, the emergency questions follow: this is the one failed prompt that does not hand the call over. A failed lookup of the number skips the choice.
- Every hand-over of a call that belongs to an incident first records an escalation (`voice_handed_over`), so the coordinator line keeps ringing about the incident even if the transfer fails. A refused escalation is retried every 5 s for up to 10 minutes (log `ivr hand-over escalation failed; retrying`, then `ivr hand-over escalation lost`); the caller is put through at once.
- The fallback masks the caller ID before it answers or dials, on every path into it (a hand-over, the bridge, a Stasis failure): the coordinator's phone shows Sauti's number (`SAUTI_CALLER_ID` in the dialplan's globals) and "SAUTI" with the incident number (`SAUTI_REF`, set by ivr-controller), never the caller's number. With `SAUTI_CALLER_ID` empty (before P0) it shows no number.
- The fallback tries the coordinators up to 3 times, 30 s each, with a hold message between tries, then plays a closing message and hangs up. The closing message promises no call-back (R-3; its wording is PENDING the PI).
- A call that another instance or the dialplan has already moved on is never hung up by this one: Asterisk answers 404 or 409 for it, and the controller lets it go (`ivr call already left the application; not hung up`). Only one adoption runs at a time. A call whose transfer and hang-up were both refused stays in the application with no worker: the controller adopts again 5 s later, and every 5 s while that keeps failing, without waiting for the stream to drop; it stops when the controller stops.
- With `ems_desk_notify` on (it is off), a stop of more than an hour means that 912 is not rung about the older red cases. After the start a coordinator is rung about each one of the last day that nobody at 912 confirmed (`ems_desk_unconfirmed`), whether or not a line is free for calls to 912.
- With `red_to_coordinator` or `silent_to_coordinator` on ([ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md); both are off), some calls go to the same context as intended: a red caller once the place is known (`red_report`), and a caller who never pressed a key (`silent_caller`). They count in `sauti_ivr_put_through_total` and not as handed over. If no coordinator answers a red caller, the dialplan gives the call back to ivr-controller, which says the reference and the first-aid line. If ivr-controller is gone by then, the recorded closing message plays. If Asterisk refuses to mark the call for its return, or the dialplan is older and does not say `sauti-return` (log `ivr call will not come back if nobody answers`, with the cause), the caller hears the reference and the first-aid line first, and is put through after them. If it refuses the transfer (log `ivr red caller not put through`), they hear them and the call ends.
- When ivr-controller stops, it hands every live call over before it exits; when it restarts or its event stream reconnects, it hands over every call left in the application with no worker, escalating it under its call ID.
- A call on the masked bridge outlives the process that served it. The next leader leaves two people who are talking alone, and puts a caller whom nobody serves through to a coordinator ([ADR-0068](../adr/ADR-0068-nothing-is-lost-unseen.md); log lines `bridge call found with nobody serving it; to a coordinator`, and `bridge calls not adopted; trying again` while Asterisk does not answer). A hand-over that Asterisk does not take is tried three times, 5 s apart (`bridge hand-over to a coordinator failed; trying again`, then `…; hanging up`). The incident of a call that had been placed is on the coordinator line with the reason `bridge_unanswered`; a caller who had not yet chosen must dial again.
- If even the hand-over fails, the call is hung up; the incident and every answer given so far are persisted, the escalation still rings, and a redial within 10 minutes resumes it on either channel.

## Triggers and detection
- `SautiVoiceLineDown`: for 1 minute no ivr-controller received Asterisk's events (`sauti_ivr_events_connected`). Voice callers reach only the fallback line. Start with Diagnosis steps 1 to 3.
- `SautiVoiceHandoverHigh`: in 10 minutes, at least 3 calls and more than half of all calls were put through to the coordinators (`sauti_ivr_handed_over_total` of `sauti_ivr_calls_total`). Either the line cannot serve, and the cause is on the `ivr intake failed`, `ivr play failed` or `ivr prompt failed to play` lines. Or there are none of these lines, and the callers pressed three wrong keys or went silent: ring the number yourself, and listen for a question that people cannot understand or hear.
- `SautiIVRHandoverUnrecorded`: for 1 minute the escalation of a hand-over has not been stored (`sauti_ivr_handovers_unrecorded`). **Do not restart ivr-controller while this fires:** it holds the only copy, and tries again every 5 seconds. Restore the database first. If the process has already stopped, see "A lost hand-over escalation" below.
- `SautiAsteriskUnsupported`: Asterisk is not a 22 release from 22.10.1 on (`sauti_ivr_asterisk_unsupported`; log line `Asterisk is not a release that Sauti supports`, with the version), or it did not tell its version 5 times in a row (log line `Asterisk does not tell its version`, with the cause). See "An unsupported Asterisk" below.
- The synthetic monitor's IVR call fails, or reaches the coordinator line instead of the language prompt (M7).
- `curl -sS --max-time 5 127.0.0.1:9101/readyz` is not `ok`. `ari_events` fails while the WebSocket to Asterisk is down, and within about 15 seconds after the Asterisk host is lost ([ADR-0035](../adr/ADR-0035-leader-liveness-and-shutdown.md)); `operational_db` fails while the database is unreachable.
- Log lines `ivr call handed to the coordinator fallback` (one per call handed over), `ivr hand-over to the fallback failed; hanging up`, `ivr answer failed`, `ivr intake failed`, `ivr play failed`, `ivr prompt failed to play`, `ivr call found without a worker; handing over`, `ivr hand-over reference not set`, `ivr hand-over escalation failed; retrying`, `ivr hand-over escalation lost`, `ivr re-adoption failed; trying again`. These lines carry the channel ID and never a number.
- `SautiVoiceLookupFailing`: 3 or more failed lookups in 10 minutes (`sauti_ivr_lookup_failures_total`; log line `ivr caller not looked up in full`, with the cause). It also counts a caller who rang back unhelped and whose report could not ring the coordinator line (`ivr repeat call not escalated`, with the incident if it was found). Reports go on as normal. Callers with a helper on the way are not offered the connection. An alert that was found is still offered. Treat it as a slow or failing database.
- `sauti_ivr_dropped_at_door_total` counts calls that ended, or went to a coordinator, while the caller was offered the choice. They opened no report of their own.
- Nobody is ever offered the choice, though lookups work: the dialplan is older than the controller. `asterisk -rx "dialplan show sauti-ivr-inbound"` must show `sauti-bridge` among the arguments of `Stasis`. Load the current `extensions.conf`. The argument `sauti-return` has nothing to do with the choice: without it, a red caller hears the closing message before they are put through, and not after ([ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md)).
- Coordinators report calls arriving on the fallback line.

## Impact
Voice intake falls back to people: callers hear the fallback message and are put through to an on-call coordinator, who takes the details by voice. **USSD intake is unaffected** and remains the primary channel. Calls already in progress keep every answer given so far, and a redial within 10 minutes resumes the incident on either channel (a redial also records any classification or T2 a failed request missed).

Also stopped: coordinator escalation calls, responder voice alerts (SMS still goes), forwarding calls and the masked bridge. ivr-controller places all of them. **The dispatch path continues** (dispatch-worker issues alerts by SMS), but nobody is rung about an escalation: escalations are still recorded, and intake-gw still exports the age of the oldest unacknowledged one. That age is tier 3: `SautiEscalationUnacknowledged` pages the on-call engineer when an escalation has waited over 10 minutes. If intake-gw stops exporting a fresh age, `SautiEscalationSignalStale` pages on its own after 2 minutes ([escalation-signal-stale.md](escalation-signal-stale.md)). A call that reaches the fallback while ivr-controller is down is not recorded and not escalated; only the live dial reaches a coordinator, and the caller's open incident stays covered by intake-gw's sweeper, watchdog and dead-man gauge.

## Diagnosis
1. Process: `systemctl status ivr-controller` (Quadlet unit, P0).
2. Readiness, on the address that `SAUTI_ADMIN_ADDR` sets (9101 is the default): `curl -sS --max-time 5 127.0.0.1:9101/readyz` names the failing check (`operational_db` or `ari_events`).
3. ARI: `curl -sS --max-time 5 -u sauti:<password> http://127.0.0.1:8088/ari/asterisk/info`, run on the Asterisk host. A 401 means the credential is out of sync with OpenBao.
4. Dialplan: `asterisk -rx "dialplan show sauti-ivr-fallback"` shows the fallback; `asterisk -rx "dialplan show globals"` shows `SAUTI_COORDINATOR_DIAL` (it must not be the placeholder in production).
5. Start-up refusals: a triage bundle, gazetteer or screen check failing is the same as for intake-gw (runbooks `triage-rule-error.md` and `gazetteer-update.md`).

## Mitigation
1. Tell the coordinator lead by voice that escalation calls are not ringing. Until ivr-controller is back, run `sautictl escalations` (as `op_readonly`, on Sauti's servers) every minute and act on each line as [no-eligible-responders.md](no-eligible-responders.md) says.
2. Restart ivr-controller. It reconnects to ARI by itself after Asterisk restarts; `/readyz` turns `ok` when the event stream is back.
3. If intake keeps timing out, follow the database runbooks; until then every voice call is handed to the coordinators.
4. If Asterisk itself is down, fail over to the second SIP carrier and IVR at Site B (M7 switchover runbook).
5. If the outage lasts, the carrier forwards the IVR number to the on-call coordinators (Build Prompt §14). The carrier must present Sauti's number, not the caller's, on the forwarded call (rule 5): confirm it with the carrier in P0 before relying on this step. Staff log on paper with pre-issued incident IDs, entered later with the `manual_entry` flag.


### A lost hand-over escalation
Alert: `SautiIVRHandoverLost` (`increase(sauti_ivr_handover_escalation_lost_total[15m]) >= 1` for 1 minute; log line `ivr hand-over escalation lost`, with the call and incident IDs only). The database refused the escalation of a call handed to the coordinators for 10 minutes, or ivr-controller stopped before it was recorded, so that incident may not be ringing. Recording it again is a no-op if it was in fact written.
1. Once the database takes writes again, take the call ID from the log line and run, on Sauti's servers, as `op_ivr`: `sautictl incident escalate-handover --dsn <op_ivr DSN> --call <call ID> --reason <reason>`. The reason is in the log line too: `voice_handed_over`, or `silent_caller` for a caller who never pressed a key. It records the same escalation under the same key, so the coordinator line rings until someone acknowledges it. Running it twice, or for an escalation that was in fact written, changes nothing.
2. "no voice session has that call ID": the call never opened an incident (intake failed first). Nothing to escalate; the live dial was its only path.
3. Check with `sautictl escalations` that the incident is listed, and tell the coordinator lead by voice.

### Going back to a version without ADR-0073
The flags of [ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md) ship off. If none was ever on, there is nothing to do. The database keeps migration 0056, which an older version can use. If one was on:
1. Switch `red_to_coordinator`, `silent_to_coordinator` and `ems_phoned_cases` off, and start the current version with them off.
2. Wait for the resume window (`resume_window`, 10 minutes) after the last case was entered. Within it, an older version lets a caller go on with a case that a coordinator did not finish entering, if 912 gave that caller's number.
3. Wait until every caller who was put through has left: `asterisk -rx "core show channels"` shows no call on the coordinator line and none that came back to `Stasis`. An older ivr-controller serves a call that comes back like any other, so the caller still hears the reference and the first-aid line. But if it finds the call already waiting when it starts, it puts the caller through again, and they may hear the recorded closing message only. A caller whose call comes back while no ivr-controller runs hears that message too.
4. If `ems_desk_notify` is on, switch it off before the older version starts, and leave it off for as long as the older version runs. An older ivr-controller does not know that 912 reported these cases, and rings 912 about a red one for an hour after its dispatch began. No fixed wait is long enough: a case that was not entered to its end can be dispatched much later, when intake-gw comes back after a stop. While the flag is off, Sauti does not ring 912 by itself.
   There is one more difference, for which there is nothing to do. If 912 gave a number for a case that has since joined a caller's report, and somebody rings Sauti from that number before a responder accepts, an older ivr-controller rings the coordinator about the case. It does so at most once in 10 minutes.
5. Load the dialplan and start ivr-controller in any order. Each works with an older version of the other.

### An unsupported Asterisk
The voice line works, so this can wait for a quiet hour, but not for weeks. Releases before 22.10.1 let a user of ARI run functions that write files or start programs ([release notes of 22.10.1](https://github.com/asterisk/asterisk/releases/tag/22.10.1)). ARI listens on loopback only, which limits who could.
1. Read the version: `asterisk -rx "core show version"`.
2. Check `asterisk -rx "core show settings"`: live dangerously must be off (`telephony/asterisk/asterisk.conf.example`).
3. Upgrade one site at a time, after the other site has taken the calls. Make a test call before you go on to the next.

## Escalation
Coordinator on duty at once, by voice: they are taking the voice calls. Technical operator if Asterisk or the SIP trunk is down.

## Verification
A test call from a known number reaches the language prompt, the incident appears with channel `ivr`, and `/readyz` is `ok` with `ari_events` `ok`. With ivr-controller stopped, a test call hears the fallback message and rings the coordinator line.

## References
ADR-0023; `docs/reference/tool1-flow.md`; `telephony/asterisk/extensions.conf`; `internal/platform/ivr/controller.go`; Build Prompt §10.2, §14.
