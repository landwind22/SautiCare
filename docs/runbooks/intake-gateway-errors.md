# Runbook: Intake gateway errors

| Field | Value |
|---|---|
| Owner | Platform engineering on call, with the study coordinator |
| Severity | SEV-1 if callers cannot report; otherwise SEV-2 |
| Alert / trigger | `SautiUSSDVoiceFallbackHigh`, `SautiUSSDVoiceFallbackLowVolume`, `SautiUSSDCallbacksRefused`, `SautiUSSDWrongToken`, `SautiUSSDLatencyHigh`, `SautiResponderMenuFailing`, intake-gw logs `ussd intake failed`; `/readyz` fails; synthetic USSD monitor fails (M7); HTTP 404/403 spikes on the callback route |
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
* Log lines `ussd caller not looked up, or menu not opened`, with the cause.
* Log lines `ussd intake failed` (the session correlation value only, valid within one process lifetime; never the session ID, the number or the input). Request logs carry `trace_id` / `request_id` and never a caller number.
* `curl -sS --max-time 5 127.0.0.1:9100/readyz` reports `operational_db: fail`. The address is the instance's `SAUTI_ADMIN_ADDR`; 9100 is the default.
* `curl -sS --max-time 5 127.0.0.1:9100/metrics` shows `sauti_ussd_callbacks_total`, `sauti_ussd_voice_fallback_total` and `sauti_http_requests_total`. Those series have no phone-number or path-token labels.
* Synthetic monitors on MTN and Airtel every 5 minutes (M7).

## Impact

* Callers on USSD receive the voice-line message instead of the flow. The IVR line keeps answering.
* Incidents may not be created until the operational store is back.

* While `SautiResponderMenuFailing` fires, a responder who dials the code may see "1 English 2 Luganda" and not their menu. They can still accept on the voice call that rings them after 20 seconds, if voice alerts are set up.

## Diagnosis

1. `/readyz` on each intake-gw instance, then the operational database and Patroni leader.
2. Logs for `ussd intake failed`: database errors, timeouts (the 800 ms budget), or `reference collisions`.
3. For `SautiResponderMenuFailing`: the cause is in the log line. `context deadline exceeded` means that the database is slow, not down: look for locks on `op.responders`, `op.alerts` and `op.responder_menu_pins`, and for exhausted connections.
4. For `SautiUSSDCallbacksRefused` and `SautiUSSDWrongToken`: ask first whether callers get through. Dial every code in `SAUTI_USSD_SERVICE_CODES`, on each mobile network. If all of them answer, and the alert is `SautiUSSDWrongToken`, somebody is probing: note the time and go on. If one does not answer, the network's callbacks are the refused ones: go to step 5.
5. For 404s: confirm the callback URL registered with Africa's Talking uses the current `SAUTI_AT_PATH_TOKEN`. For 403s: compare `SAUTI_USSD_SERVICE_CODES` with every code that Africa's Talking sends to this callback URL.

## Mitigation

1. Restore the operational store (Patroni failover is automatic).
2. Token mismatch: update the callback URL at Africa's Talking, or roll back the token change. Rotate the token if it may have leaked.
3. While responders have no menu, tell the coordinator lead by voice. Until it clears, the coordinators call the responders they need.
4. If USSD stays down, tell the coordinator to rely on the IVR line and the fallback procedure.

## Escalation

Study coordinator immediately, by voice. Platform lead for SEV-1. Both-sites-down procedure: carrier forwarding to on-call coordinators (Build Prompt §14).

## Verification

A simulated dial returns the expected screen. `/readyz` reports ok. No `ussd intake failed` lines for 15 minutes.

## References

`internal/platform/africastalking/ussd.go`; `docs/reference/ussd-at-adapter.md`; Build Prompt §14 degradation table.
