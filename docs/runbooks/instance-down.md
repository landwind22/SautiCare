# Runbook: One instance of a service is down

| Field | Value |
|---|---|
| Owner | Technical operator on call |
| Severity | SEV-3 while the other instance serves. If that one fails too, the runbook of the service gives the severity |
| Alert / trigger | the warning `SautiInstanceDown` (`up` is 0 for 10 minutes, or a job has no target) |
| Last reviewed: | 2026-12-30 |
| Last drilled | not yet drilled |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary
Each service runs two instances, so that one can fail. When one does, the other goes on alone and every other alert stays quiet. This runbook brings the lost instance back before the second one fails.

## Triggers and detection
`SautiInstanceDown` names the service (`job`) and the instance. It fires after 10 minutes, so a restart or a release does not set it off. It has three causes:
- **`up` is 0.** Prometheus has the instance as a target and gets no answer from its `/metrics`. The process is stopped or frozen, its host is gone, or the network between them is broken.
- **The job has one target and not two.** The alert then names a service and no instance. The other instance was taken out of the scrape configuration, or never added. `up{job="<service>"}` shows the one that is left.
- **The job has no target.** This also names a service and no instance. The scrape configuration does not have the job, or has it under another name.

The scrape configuration must use exactly these job names: `intake-gw`, `ivr-controller`, `dispatch-worker`, `outbox-relay` and `console-api`. `SautiConsoleAPIDown`, `SautiConsoleAPIRequestsFailing` and `SautiConsoleAPILatencyHigh` rely on the name `console-api` too.

Each process listens for Prometheus on `SAUTI_ADMIN_ADDR`. The default is loopback, which only a Prometheus on the same host can reach. For any other, set a private address. Never set one that the internet can reach.

## Impact
Nothing has stopped yet, and dispatch goes on. But there is no second instance, and an instance that cannot be scraped sends no other alert about itself.

| Service | Default port of `SAUTI_ADMIN_ADDR` | If the second instance fails too | Runbook then |
|---|---|---|---|
| `intake-gw` | 9100 | the USSD code gives no answer, and an escalation that waits pages nobody | [Intake gateway errors](intake-gateway-errors.md), [Escalation signal stale](escalation-signal-stale.md) |
| `ivr-controller` | 9101 | voice callers reach only the coordinators, and Sauti rings nobody | [Voice line down](ivr-controller-down.md) |
| `dispatch-worker` | 9102 | no responder is alerted | [Dispatch worker down](dispatch-worker-down.md) |
| `outbox-relay` | 9103 | the audit ledger falls behind; dispatch goes on | [Outbox relay lag](outbox-relay-lag.md) |
| `console-api` | 9104 | coordinators have no console | [Console API operations](console-api-operations.md) |

## Diagnosis
1. Does the other instance serve? In Prometheus: `up{job="<service>"}`. If it is 0 everywhere, go to the runbook in the table at once.
2. On the host of the lost instance, ask it directly, on the address that its `SAUTI_ADMIN_ADDR` sets: `curl -sS --max-time 5 127.0.0.1:<port>/livez`.
   - It answers: the process is well, and Prometheus cannot reach it. Look at the address, the firewall and the scrape configuration.
   - "Connection refused": nothing listens there. The process has stopped, or it uses another address.
   - No answer within 5 seconds: the process is frozen.
3. If the process has stopped, read its last lines in the journal of its unit. A refusal at start-up names its cause.
4. If the host does not answer, check its power and its network.

## Mitigation
1. Fix the cause that step 3 or 4 of the diagnosis found, and start the instance again.
2. If it is frozen, restart it. On `outbox-relay`, `dispatch-worker`, `intake-gw` and `ivr-controller`, a frozen leader can still hold the lock, and then the standby does not take over. The runbook of the service says how to check that.
3. Do not restart the instance that still serves before the lost one is back.
4. If the job has no target, correct the scrape configuration and reload Prometheus.

## Escalation
Technical operator lead by voice if the instance is not back within 4 hours, or at once if its host is lost.

## Verification
- In Prometheus, `count by (job) (up == 1)` shows 2 for each of the five jobs, and the alert has resolved.
- `/readyz` of the instance is `ok`.

## References
[ADR-0035](../adr/ADR-0035-leader-liveness-and-shutdown.md); [Environment](../reference/environment.md); `build/prometheus/sauti-rules.yml` and its tests.
