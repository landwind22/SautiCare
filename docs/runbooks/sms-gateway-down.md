# Runbook: SMS gateway down or failing

| Field | Value |
|---|---|
| Owner | technical operator on call |
| Severity | SEV-2 (voice and the USSD menu still reach responders); SEV-1 if voice is down too |
| Alert / trigger | the page `SautiSMSFailing`; alert attempts with `channel = 'sms'` settling `unknown` or `failed`; final delivery reports `Failed`/`Rejected`/`Expired` rising; `dispatch-worker` log "simulated delivery" in production (never expected) |
| Last reviewed: | 2026-12-27 |
| Last drilled | not yet drilled |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary
dispatch-worker sends alerts, stand-downs, caller notices, facility SMS and expiry reminders through Africa's Talking ([ADR-0027](../adr/ADR-0027-channels-and-the-alert-ladder.md)). When SMS fails, the ladder still rings responders at 20 s by voice, and responders can always use the USSD menu. Callers and health centres lose their SMS until it is back.

## Triggers and detection
- `SautiSMSFailing`: in 10 minutes, at least 3 messages failed, and more failed than the provider took. It reads three counters of dispatch-worker: `sauti_sms_sent_total` (the provider took it), `sauti_sms_refused_total` (the provider refused it) and `sauti_sms_unknown_total` (no answer, or Sauti could not prepare it). A number that Sauti cannot use is logged and moves no counter.
- dispatch-worker's log has one line for each message that did not go: `alert SMS not sent`, `caller SMS not sent`, `facility SMS not sent` or `availability reminder failed`. The line names the incident and the provider's reason, never the number.
- As `op_readonly`: `SELECT status, count(*) FROM op.alert_attempts WHERE channel = 'sms' AND claimed_at > now() - interval '30 minutes' GROUP BY status;` (also `op.notice_attempts` and `op.forward_attempts`).
- Delivery reports: `SELECT delivery_status, delivery_failure, count(*) FROM op.alert_attempts WHERE delivery_at > now() - interval '30 minutes' GROUP BY 1, 2;` (also `op.notice_attempts` and `op.forward_attempts`).
- Callers whose SMS is not known to have arrived, for the coordinators' call-backs (as `op_readonly`; the console shows the caller's number to a coordinator). Set `2 hours` to the time since the outage began. Run the query every few minutes, and for the last time 15 minutes after SMS works again:

  ```sql
  SELECT i.reference, n.kind, n.status, n.delivery_status, n.claimed_at
    FROM op.notice_attempts n JOIN op.incidents i ON i.id = n.incident_id
   WHERE greatest(n.claimed_at, n.delivery_at) > now() - interval '2 hours'
     AND (n.status IN ('failed', 'unknown')
          OR (n.status = 'claimed' AND n.claimed_at < now() - interval '1 minute')
          OR (n.status = 'sent' AND n.delivery_status IS DISTINCT FROM 'Success'
              AND (n.delivery_final OR n.claimed_at < now() - interval '10 minutes')))
   ORDER BY n.claimed_at;
  ```

  - **`claimed` for more than a minute:** nobody settled the message. dispatch-worker stopped, or it could not write the result. The message may have gone out or not, and it is not sent again.
  - **`sent` with a final report other than `Success`:** the message did not reach the telephone, for example because it was off (`AbsentSubscriber`).
  - **`sent` for more than ten minutes without a final report:** the provider took the message, and nothing says that it arrived. If the provider sends no reports at all, the list has every caller.

  The list has only messages that Sauti tried to send. If a health centre took the case by phone after another one, or after the patient left the scene, there is as a rule no SMS that names it, and so nothing here. The coordinator who records it tells the caller.
- intake-gw's delivery-report callback answers 503 when it cannot store a report; the provider then retries.

## Impact
**The dispatch path degrades but does not stop.** Alerts are still issued on time: planning never waits for a send, and an incident's messages go out as soon as it is planned, whatever the incidents after it are doing. A provider that hangs costs each message at most 5 s, with 16 sent at once. An alert attempt that failed is not re-sent. The responder's phone rings at 20 s, but **only if voice alerts are on** (`SAUTI_ARI_DIAL` set, no "SAUTI_ARI_DIAL is not set" warning at ivr-controller start, and `outbound_events` ready on the outbound leader). Otherwise the responder has only the USSD menu, and the coordinators must phone them. Either way the cascade moves on at 90 s. Callers miss "help is on the way" and the forwarding SMS, so coordinators call them back. Health centres still get the forwarding call.

## Diagnosis
1. Read the provider's answer. Africa's Talking answers on two levels, and the same number means different things on each.
   - **Where to see it:** the attempt tables record only `sent`, `failed` or `unknown`. The provider's answer is in dispatch-worker's log as `HTTP <code>` or `status <code> <name>`, on the line of each message that did not go; delivery reports carry `delivery_failure` (query above).
   - **HTTP status of the request** (`HTTP <code>`):

     | HTTP status | Meaning | Sauti settles | Action |
     |---|---|---|---|
     | 2xx | the request was taken; read the per-recipient code below | — | — |
     | 408, 429 | the provider is too busy. Sauti waits as it asks (`Retry-After`, at most 2 s) and sends the message once more, if the 5 s for the send allow it ([ADR-0035](../adr/ADR-0035-leader-liveness-and-shutdown.md)). | `unknown`, if it is still not taken | wait. If it lasts, ask Africa's Talking support for the account's rate limit |
     | 401, other 4xx | the request was refused, usually the credentials ("The supplied authentication is invalid": API key or application username) | `failed` | Mitigation step 2 (credentials) |
     | 5xx, timeout, no answer | the provider is down or unreachable | `unknown` | wait; step 3 below |

   - **Per-recipient `statusCode`** in a 2xx answer (`status <code> <name>`), from Africa's Talking's "Messaging error codes" help article:

     | statusCode | Name | Sauti settles | Action |
     |---|---|---|---|
     | 100, 101, 102 | Processed, Sent, Queued | `sent` | none: the delivery report follows |
     | 401 | RiskHold | `failed` | Africa's Talking holds the message for risk review: contact their support. **Not** a credential problem |
     | 402 | InvalidSenderId | `failed` | `SAUTI_AT_SENDER_ID` is not approved for this account: correct it, or have it registered. Production does not start without one, so do not unset it |
     | 403 | InvalidPhoneNumber | `failed` | the stored number is not a valid mobile number: the coordinators check the responder's registration or call the caller back through the console's audited reveal (a caller's number is seen only there). If the caller gave a call-back number on screen 8, the reveal offers that one first, and also the number that the case was reported from. Sauti texted the call-back number, so if nobody answers there, reveal the other one. If nobody answers at all, the caller gets no message. Dispatch does not wait for it. Do not look for the number elsewhere |
     | 404 | UnsupportedNumberType | `failed` | the number's type cannot receive this SMS: contact support |
     | 405 | InsufficientBalance | `failed` | top up (Mitigation step 2) |
     | 406 | UserInBlacklist | `failed` | the recipient blocked the sender: coordinators reach them by phone |
     | 407 | CouldNotRoute | `failed` | the provider cannot reach that network: contact support |
     | 409 | DoNotDisturbRejection | `failed` | the recipient is on a do-not-disturb list. Not on the help article's list: name unverified |
     | 500, 501 | InternalServerError, GatewayError | `unknown` | provider fault: wait, contact support if it lasts |
     | 502 | RejectedByGateway | `failed` | the sender ID or short code is not mapped to the account: correct `SAUTI_AT_SENDER_ID` or contact support |

     Sauti also settles an undocumented 408 as `failed`, and any other code as `unknown`.
2. Egress: dispatch-worker reaches only the host of `SAUTI_AT_SMS_URL`. Check `egress: host not in allowlist` in the logs after a URL change.
3. Is the outage general? Check the provider's status page from the operations network.

## Mitigation
1. Tell the coordinators by voice that SMS is down. If voice alerts are on (see Impact), responders are still rung at 20 s; otherwise coordinators phone the alerted responders. Coordinators call callers back from the list above, using their incident number.
2. Credentials (HTTP 401 or another 4xx only): rotate the API key in OpenBao (P0) or the environment, and restart dispatch-worker. Balance (per-recipient 405): top up through the account owner. Sender ID (402, 502): correct `SAUTI_AT_SENDER_ID` and restart. Risk hold (401) and routing (404, 407): Africa's Talking support, through the account owner.
3. Never re-send attempts by hand or reset their status: an `unknown` attempt may have been delivered. The ladder covers it.
4. Once fixed, new attempts go out on the next pass. Nothing is replayed.

## Escalation
Technical operator lead by voice within 30 minutes. The account owner for balance, credentials, sender ID, or a risk hold to raise with Africa's Talking support. The PI if callers missed SMS for more than an hour (reportable for the study).

## Verification
New SMS attempts settle `sent`, `sauti_sms_sent_total` rises, and final delivery reports read `Success`.

## References
[ADR-0027](../adr/ADR-0027-channels-and-the-alert-ladder.md), [ADR-0025](../adr/ADR-0025-dispatch-store-and-first-accept-wins.md), [environment.md](../reference/environment.md), Build Prompt §10.4.
