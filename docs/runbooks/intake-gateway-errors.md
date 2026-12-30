# Runbook: Intake gateway errors

| Field | Value |
|---|---|
| Owner | Platform engineering on call, with the study coordinator |
| Severity | SEV-1 if callers cannot report; otherwise SEV-2 |
| Alert / trigger | `SautiUSSDVoiceFallbackHigh`, `SautiUSSDVoiceFallbackLowVolume`, `SautiUSSDCallbacksRefused`, `SautiUSSDWrongToken`, `SautiUSSDLatencyHigh`, `SautiResponderMenuFailing`, `SautiDispatchWatchdogFailing`, `SautiAbandonmentSweepFailing`, intake-gw logs `ussd intake failed`; `/readyz` fails; synthetic USSD monitor fails (M7); HTTP 404/403 spikes on the callback route |
| Last reviewed: | 2026-12-27 |
| Last drilled | Not yet drilled (M0, development only) |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary

intake-gw answers Africa's Talking USSD callbacks. On any internal error it still answers the caller with an END screen that gives the free voice line (rule 3.14). A burst of 404s means a wrong path token or probing; 403s mean an unknown service code.

Callers and responders dial the same code ([ADR-0067](../adr/ADR-0067-one-code-and-one-number.md)). intake-gw looks the number up first, for at most 250 ms. If that fails, or a responder's menu does not open, the person gets the emergency questions. No report is lost, but a responder cannot accept on the code.

## Triggers and detection

* `SautiUSSDVoiceFallbackHigh`: more than 5 percent of USSD callbacks (`sauti_ussd_voice_fallback_total` / `sauti_ussd_callbacks_total`) answered with the free voice line, and at least 3 fallbacks in 5 minutes, for 2 minutes.
* `SautiUSSDVoiceFallbackLowVolume`: at least 2 fallbacks in 30 minutes, and more than half of all callbacks. On a quiet night a broken intake sees only a caller or two, and the rule above needs three.
* `SautiUSSDCallbacksRefused`: 2 or more callbacks in 30 minutes (`sauti_ussd_rejected_total`) that carried the right path token were refused before intake: an unknown service code, a wrong media type or a body that is too large. They are the network's: **callers get no answer at all**, not even the voice line. The log line `ussd callback refused` names the check.
* `SautiUSSDWrongToken`: a warning. 3 or more requests in 30 minutes (`sauti_ussd_wrong_token_total`) without the right path token. Anybody on the internet can send one, and then nobody is harmed. After a change of the token or of the callback URL they can be the network's, and then **callers get no answer at all**.
* `SautiUSSDLatencyHigh`: USSD callback p95 (`sauti_ussd_callback_duration_seconds`) exceeded the 800 millisecond budget for 5 minutes.
* `SautiResponderMenuFailing`: 3 or more callbacks in 10 minutes (`sauti_ussd_menu_failures_total`) where the number could not be looked up, or a responder's menu did not open.
* `SautiDispatchWatchdogFailing`: a warning. 3 or more runs of the dispatch watchdog failed in 10 minutes (`sauti_dispatch_watchdog_failures_total`; log line `dispatch watchdog failed`, with the cause).
* `SautiAbandonmentSweepFailing`: a warning. The same for the abandonment sweeper (`sauti_abandonment_sweep_failures_total`; log line `abandonment sweep failed`). intake-gw's leader runs both every 15 seconds. A run that fails for one incident counts as failed, though the others were served.
* Log lines `ussd caller not looked up, or menu not opened`, with the cause.
* Log lines `ussd intake failed` (the session correlation value only, valid within one process lifetime; never the session ID, the number or the input). Request logs carry `trace_id` / `request_id` and never a caller number.
* `curl -sS --max-time 5 127.0.0.1:9100/readyz` reports `operational_db: fail`. The address is the instance's `SAUTI_ADMIN_ADDR`; 9100 is the default.
* `curl -sS --max-time 5 127.0.0.1:9100/metrics` shows `sauti_ussd_callbacks_total`, `sauti_ussd_voice_fallback_total` and `sauti_http_requests_total`. Those series have no phone-number or path-token labels.
* Synthetic monitors on MTN and Airtel every 5 minutes (M7).

## Impact

* Callers on USSD receive the voice-line message instead of the flow. The IVR line keeps answering.
* Incidents may not be created until the operational store is back.

* While `SautiResponderMenuFailing` fires, a responder who dials the code may see "1 English 2 Luganda" and not their menu. They can still accept on the voice call that rings them after 20 seconds, if voice alerts are set up.

* While `SautiDispatchWatchdogFailing` fires, nobody may be told of an incident that dispatch does not touch (`dispatch_stalled`). Callers and dispatch notice nothing.
* While `SautiAbandonmentSweepFailing` fires, nobody may be told of a caller who said that somebody is in danger, or gave a ward, and then dropped off ([abandoned danger call-back](abandoned-danger-callback.md)). With `red_to_coordinator` on, a red report that has not rung the coordinator line may not ring it either.

## Diagnosis

1. `/readyz` on each intake-gw instance, then the operational database and Patroni leader.
2. Logs for `ussd intake failed`: database errors, timeouts (the 800 ms budget), or `reference collisions`.
3. For `SautiResponderMenuFailing`: the cause is in the log line. `context deadline exceeded` means that the database is slow, not down: look for locks on `op.responders`, `op.alerts` and `op.responder_menu_pins`, and for exhausted connections.
4. For `SautiUSSDCallbacksRefused` and `SautiUSSDWrongToken`: ask first whether callers get through. Dial every code in `SAUTI_USSD_SERVICE_CODES`, on each mobile network. If all of them answer, and the alert is `SautiUSSDWrongToken`, somebody is probing: note the time and go on. If one does not answer, the network's callbacks are the refused ones: go to step 5.
5. For 404s: confirm the callback URL registered with Africa's Talking uses the current `SAUTI_AT_PATH_TOKEN`. For 403s: compare `SAUTI_USSD_SERVICE_CODES` with every code that Africa's Talking sends to this callback URL.
6. For `SautiDispatchWatchdogFailing` and `SautiAbandonmentSweepFailing`: read the cause on the leader: `journalctl -u sauti-intake-gw@* --since -15min | grep -E 'dispatch watchdog failed|abandonment sweep failed'`. If callbacks fail as well, the store is the cause. If only these runs fail, look for a permission that `op_intake` lost, a migration that was not applied, or one incident that the line names.

## Mitigation

1. Restore the operational store (Patroni failover is automatic).
2. Token mismatch: update the callback URL at Africa's Talking, or roll back the token change. Rotate the token if it may have leaked.
3. While responders have no menu, tell the coordinator lead by voice. Until it clears, the coordinators call the responders they need.
4. While the watchdog or the sweeper fails, somebody must look in their place. As `op_readonly`, every 5 minutes: the backlog query of [dispatch-worker-down.md](dispatch-worker-down.md#diagnosis) (step 2) for the watchdog, and for the sweeper `SELECT reference, severity, danger, ward, updated_at FROM op.incidents WHERE t2 IS NULL AND state NOT IN ('closed', 'merged') AND NOT escalated AND (danger = 'yes' OR severity = 'red' OR ward IS NOT NULL) AND ward IS DISTINCT FROM 'elsewhere' AND updated_at < now() - interval '2 minutes' ORDER BY updated_at;`. Hand every line to the coordinator on duty.

   With `red_to_coordinator` on, the sweeper also rings about each red report that the coordinator line has not rung about yet. The query above does not find them all, because dispatch may already be under way. Run this one too, as `op_readonly`, and tell the coordinator on duty of every line:

   ```sql
   SELECT i.reference, i.ward, i.landmark, i.created_at FROM op.incidents i
    WHERE i.state NOT IN ('closed', 'merged')
      AND NOT EXISTS (SELECT FROM op.incident_events e
                       WHERE e.incident_id = ANY (array_append(ARRAY(SELECT k::uuid FROM jsonb_object_keys(i.absorbed) AS k), i.id))
                         AND e.type = 'incident.escalated' AND e.payload ->> 'reason' = 'red_report')
      AND EXISTS (SELECT FROM op.incidents r
                   WHERE r.id = ANY (array_append(ARRAY(SELECT k::uuid FROM jsonb_object_keys(i.absorbed) AS k), i.id))
                     AND r.landmark IS NOT NULL AND r.created_at >= now() - interval '1 day'
                     AND (r.channel <> 'console'
                          OR r.last_screen < 8
                             AND NOT EXISTS (SELECT FROM op.incident_events h
                                              WHERE h.incident_id = r.id AND h.actor_kind = 'caller'
                                                AND h.recorded_at >= now() - interval '2 minutes'))
                     AND EXISTS (SELECT FROM op.incident_events c
                                  WHERE c.incident_id = r.id AND c.type = 'incident.classified' AND c.payload ->> 'severity' = 'red'))
    ORDER BY i.created_at;
   ```

   The query goes on naming a case that you have passed on, because only the ring is recorded. Keep a list of the references that the coordinator has.
5. If USSD stays down, tell the coordinator to rely on the IVR line and the fallback procedure.

## Escalation

Study coordinator immediately, by voice. Platform lead for SEV-1. Both-sites-down procedure: carrier forwarding to on-call coordinators (Build Prompt §14).

## Verification

A simulated dial returns the expected screen. `/readyz` reports ok. No `ussd intake failed`, `dispatch watchdog failed` or `abandonment sweep failed` lines for 15 minutes.

## References

`internal/platform/africastalking/ussd.go`; `docs/reference/ussd-at-adapter.md`; Build Prompt §14 degradation table.
