# Runbook: voice alerts, forwarding calls or coordinator calls failing

| Field | Value |
|---|---|
| Owner | technical operator on call |
| Severity | SEV-1 when coordinator calls fail (escalations do not reach a person by voice); SEV-2 otherwise |
| Alert / trigger | the page `SautiOutboundCallsDown`; the warnings `SautiOutboundCallsFailing` and `SautiOutboundLinesFull`; `ivr-controller` log "voice alert not placed", "forwarding call not placed", "coordinator call not placed", "desk call not placed" or "outbound calls failed"; attempts with `channel = 'voice'` settling `unknown`/`failed`; `op.coordinator_calls.calls` growing without acknowledgement |
| Last reviewed: | 2026-12-28 |
| Last drilled | not yet drilled |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary
ivr-controller places three kinds of outbound call on the `sauti-alerts` Stasis application ([ADR-0027](../adr/ADR-0027-channels-and-the-alert-ladder.md)):
- **Responder alerts:** an alert still pending at 20 s. An answered alert call with no key for 10 s after the options hears the alert once more, then a short closing prompt (PENDING copy), and is hung up ("alert call closed after no input"); nothing is recorded as an answer, and the alert stays pending for the rest of the ladder ([ADR-0034](../adr/ADR-0034-every-failure-path-ends-with-a-person.md)).
- **Forwarding calls:** to a health centre.
- **Coordinator calls:** every escalation, retried every 2 minutes until a coordinator presses 1. One call announces every reason not yet acknowledged, most urgent first. The line is never rung twice at once (`SAUTI_COORDINATOR_LINES`, default 1); the most severe escalation goes first, and a closed incident is not rung about. After `escalation.backup_after_calls` unanswered rings (3), the backup line (`SAUTI_COORDINATOR_BACKUP_DIAL`) rings as well; the first 1 on either acknowledges and the other call is hung up. Without a backup line, ivr-controller warns at start-up.
- A prompt Asterisk reports as `failed` (a missing recording) ends the outbound call as unanswered: nobody heard what to do.
- An answered forwarding, coordinator or 912 desk call says its message again after 10 s without a key, at most twice, and is then hung up ("coordinator call hung up after no input", "forwarding call hung up after no input", "912 desk call hung up after no input"), so an unattended answer cannot hold the line; the escalation rings again at its interval ([ADR-0069](../adr/ADR-0069-voice-calls-never-go-silent.md)). `SAUTI_OUTBOUND_NO_INPUT` (default 2 minutes) is the longest that a forwarding or coordinator call may last without a key. A desk call has its own limit, which no setting changes: 90 seconds in all.
- A responder who answers an alert that is already declined, accepted, taken or cancelled hears that, and the call ends. This is not a fault.

One leader (advisory lock 7347005) places the calls and alone holds the `sauti-alerts` application's websocket. Asterisk gives an application one websocket, and a newer connection takes it over. A failover therefore moves both. The new leader looks for answered calls that nobody serves, each time it connects, and begins them again from their message ("call found with nobody serving it; it begins again"); a key pressed during the change may be lost, and the person hears the keys again. "answered calls not looked for; trying again" means that Asterisk did not list its calls: Sauti asks again every 5 s. Until Asterisk answers, the coordinator line is not rung, for 15 s at most: a coordinator may be on it. The old leader learns at its next check of the lock, up to 10 s later, that it has lost its place. From then on its calls' timers do nothing, and the requests in flight for its alert calls are aborted; a request Asterisk had already received cannot be withdrawn. Four things still complete: an alert call that somebody had just answered is looked up, answered and begun, for up to 5 s (the new leader begins it again), a call to a responder or a health centre that was already claimed is placed, a hang-up that was begun ends, and a key that somebody had pressed is recorded for up to 5 s. An alert call's final hang-up that Asterisk refuses is tried again every 5 s for up to 2 minutes (`alert call hang-up refused; retrying`), then given up (`alert call hang-up refused; giving up`, with the alert ID): the call then ends when the responder hangs up.

## Triggers and detection
- `SautiOutboundCallsDown`: for 2 minutes no ivr-controller could place calls: `sauti_ivr_outbound_ready` was 0 everywhere, or missing. (It is 1 on the leader whose event stream is connected.) Nobody is rung: no coordinator, no responder, no health centre. A normal change of leader takes seconds. It also fires where neither `SAUTI_ARI_DIAL` nor `SAUTI_COORDINATOR_DIAL` is set.
- `SautiOutboundCallsFailing`: 3 or more calls in 10 minutes that Sauti wanted to place and could not (`sauti_ivr_calls_not_placed_total`). The log line says which kind: "voice alert not placed", "forwarding call not placed", "coordinator call not placed", or "desk call not placed" for 912. "outbound calls failed" is a whole round that failed, usually at the database. **If it is the coordinator line, treat it as SEV-1.** One coordinator line that refuses every ring sets the alert off after about 5 minutes. The alert sees only what Asterisk refuses at once: the trunk is not registered, or the endpoint does not exist. If the operator refuses a call after Asterisk has begun it, the call counts as placed and nobody answers: the next query shows that.
- As `op_readonly`: `SELECT status, count(*), count(answered_at) AS answered FROM op.alert_attempts WHERE channel = 'voice' AND claimed_at > now() - interval '30 minutes' GROUP BY 1;`. `sent` says only that the call was placed; `answered` counts the calls that Sauti knows somebody picked up. A call that was picked up and ended while the event stream was down counts as not answered, so look at the log lines above for such a time first. Nor does one whose row was locked for more than half a second when the person picked up: search PostgreSQL's own log for `the answer to voice attempt` before you conclude that nobody answered. `answered` does not say that the message was heard. Many `sent` and none answered: check with a test call that a phone really rings. For health centres: `SELECT status, count(*) FROM op.forward_attempts WHERE channel = 'voice' AND claimed_at > now() - interval '30 minutes' GROUP BY 1;`.
- Unacknowledged escalations: `SELECT incident_id, calls, last_call_at FROM op.coordinator_calls WHERE calls > 3 ORDER BY last_call_at;`.
- Startup warnings "SAUTI_ARI_DIAL is not set" (no voice alerts or forwarding calls) or "SAUTI_COORDINATOR_DIAL is not set" (no coordinator calls). Each works without the other.
- No coordinator call for a long time while escalations wait, with `SAUTI_COORDINATOR_LINES=1`: a line held by a call that ended unheard. Each new leadership term and each reconnection of the event stream asks Asterisk about every line held and frees those whose channel is gone; the log "coordinator line not checked against Asterisk; kept" means ARI could not answer, and the line stays held until it can.
- `/readyz` on the leader reports `outbound_events` failing while its `sauti-alerts` event stream is down. No outbound call is placed until it reconnects: an answer Sauti could not hear would waste a one-shot attempt. Every store and Asterisk operation of the call workers has its own deadline (3 s; 10 s to place a call), so a hung database costs one deadline, not the leadership term.
- The voice line's own runbook covers Asterisk or ARI being down: [ivr-controller-down.md](ivr-controller-down.md).

- `SautiOutboundLinesFull`: for 2 minutes, calls that Sauti wants to place have waited for a line (`sauti_ivr_outbound_lines_full`; log line `every line for outgoing calls is in use; calls wait`). `SAUTI_OUTBOUND_LINES` makes them wait, to leave the other lines for callers ([ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md)). Alert calls and 912 desk calls wait. An alert call whose responder's time is over by then is not placed: they had the SMS, and the search goes on. If the desk is not rung in time, a coordinator is. Calls to a coordinator and to a health centre do not wait.

## Impact
- Without alert calls, responders still get the SMS at 0 s and can use the USSD menu; the cascade moves on at 90 s.
- Without forwarding calls, health centres still get the SMS. Coordinators call the centre themselves. The console cannot record the centre's acknowledgement yet, so the search for a centre goes on, and the case may still escalate `no_facility_acknowledged`.
- **Without coordinator calls, escalations are only on the coordinator's list:** someone must watch it continuously until calls are restored.

## Diagnosis
1. Does a leader hold lock 7347005? As `op_readonly`: `SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND classid = 0 AND objid = 7347005 AND objsubid = 1;`
2. Can ARI originate? Check the Asterisk logs for the trunk in `SAUTI_ARI_DIAL` (registration, credit, the operator rejecting the caller ID).
3. Is the coordinator line reachable? Dial the `SAUTI_COORDINATOR_DIAL` endpoint from the Asterisk CLI with a test call. The coordinator lines, the health centres' numbers and the 912 desk's must have no voicemail and no forwarding: whoever answers hears what happened and where.
4. Do the prompts play? A missing recording plays silence. `telephony/prompts/catalogue.yaml` lists every recording the calls need, except those of landmarks that have left the menu ([gazetteer-update.md](gazetteer-update.md), step 2). A spoken reference also needs `silence/1`, from Asterisk's own core sounds: production does not start without it.

## Mitigation
1. **Coordinator calls failing:** tell the coordinator lead by voice. Assign someone to watch the escalation list until calls are restored.
2. Restart ivr-controller if no leader holds the lock, or after a trunk or ARI fix. A claimed attempt is never re-placed (no duplicate call); the next rung covers it. Coordinator calls retry on their own every 2 minutes. A restart also frees every coordinator line the old process held; check first that the coordinator line is not in a call (the Asterisk CLI `core show channels`), or a second call may ring it.
3. **Every line in use:** look at `core show channels concise` in the Asterisk CLI. Channels whose ID begins with `sauti-out-` or `ems-desk-` are Sauti's. If they belong to an emergency with many alerts, the calls end within a minute or two and the next ones follow; responders have the SMS already. If they do not end, treat it as calls that hang: step 2. Raise `SAUTI_OUTBOUND_LINES` only if the trunk has lines to spare, because callers then lose them.
4. Never reset attempts or `op.coordinator_calls` by hand.
5. **Going back to a release from before ADR-0069 while the 912 desk is called** (`ems_desk_notify` is on): that release neither serves nor ends a desk call that is still open. Stop every ivr-controller, wait 90 seconds, and look with `core show channels concise` in the Asterisk CLI. The last field of a desk call begins with `ems-desk-`. End each one with `channel request hangup <first field>`, then start the older release.

## Escalation
Technical operator lead by voice within 15 minutes for coordinator calls, 30 minutes otherwise. The telephony provider for trunk faults.

## Verification
- A test alert (development or test incident) rings at 20 s.
- A test escalation rings the coordinator line, and pressing 1 stops the retries (`op.coordinator_calls.calls` back to 0).

## References
[ADR-0027](../adr/ADR-0027-channels-and-the-alert-ladder.md), [ADR-0023](../adr/ADR-0023-ivr-through-in-house-ari-client.md), [ivr-controller-down.md](ivr-controller-down.md), [no-eligible-responders.md](no-eligible-responders.md), [ADR-0069](../adr/ADR-0069-voice-calls-never-go-silent.md), Build Prompt §10.4, rule 3.14.
