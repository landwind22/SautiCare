---
status: accepted
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: the November 2026 UX audit (F-15 to F-22); ADR-0004; ADR-0010; ADR-0023; ADR-0024; ADR-0027; the PostgreSQL 18 documentation
informed: PI, Medical Director, Data Protection Officer, technical operator
---
# ADR-0035: A leader that is gone, stuck or stopping frees its place

## Context and Problem Statement

Four Sauti processes do work that only one instance may do at a time: outbox-relay, the sweeper and watchdog in intake-gw, dispatch-worker, and the outbound calls of ivr-controller. The instance that holds a PostgreSQL session advisory lock is the leader ([ADR-0004](ADR-0004-outbox-and-relay.md)). A standby takes over when PostgreSQL frees the lock.

The November 2026 audit ([ux-audit-2026-11.md](../explanation/ux-audit-2026-11.md)) found cases in which the lock stays taken while nobody does the work, and other faults that show only when a machine or a provider is in trouble (F-15 to F-22):
- A host loses power. PostgreSQL waits about two hours before it closes the session.
- A process ends while its leader still runs. It closes the pool first, and then waits for ever with the lock held.
- A dispatch loop hangs. The lock has a connection of its own, which stays healthy.
- Two processes use the same port on one host, so the second one stops.
- A migration waits for a table, and every write to that table waits behind it.
- The Asterisk host loses power, and ivr-controller still counts itself as connected.
- A wrong value in `platform.yaml` shows only when a relay starts to lead.
- The SMS provider asks Sauti to slow down, and Sauti gives the message up.

How does a standby take over within seconds in each case, without a second leader and without a message sent twice?

## Decision Drivers

* Build Prompt §3 rule 14: dispatch comes first, and a failure ends with a person.
* Delivery is at most once ([ADR-0025](ADR-0025-dispatch-store-and-first-accept-wins.md)). A takeover must not weaken it.
* A slow leader that still works must keep its place. A needless change of leader costs time in a surge, when there is least of it.
* PostgreSQL stays the only coordinator (ADR-0004).

## Considered Options

For a lost host:
* **Sauti asks PostgreSQL to probe each session, in the connection's own start-up settings.**
* Only the server's configuration: rejected as the only measure. Nothing in the repository would show that it is missing.
* A leader lease in a table, renewed by the leader: rejected. It adds a second mechanism beside the lock, and every write would need a fencing check.

For a loop that hangs:
* **The leader watches its own loop and steps down.**
* The process exits, so that systemd restarts it: rejected. Its health page and its metrics go with it, and a stuck loop can also hold up the exit.
* Measure the last successful pass: rejected. A pass over 50 incidents in a surge can take longer than the limit, and one incident that keeps failing means that no pass succeeds. Both leaders are working.

## Decision Outcome

- **PostgreSQL probes every session (F-15).** `pg.Connect` and `pg.Dial` send `tcp_keepalives_idle=5`, `tcp_keepalives_interval=2`, `tcp_keepalives_count=3` and `tcp_user_timeout=10000` with the connection request. PostgreSQL takes them as the defaults of that session, and an ordinary role may set them. A host that disappears loses its sessions, and its locks, within about 11 seconds. A standby tries the lock every 5 seconds.
- **One shutdown for every process (F-16).** `lifecycle.Await` waits for a signal, a failed listener or a leader that ends. It stops the leaders and waits for them, at most 10 seconds. Only then is the pool closed, at most 5 seconds. If a leader does not stop, the process exits all the same: that closes its sessions, which frees the lock. ivr-controller also hands its live calls to a person on every way out, and it starts nothing until it has read all its settings. A second signal does nothing, so a repeated stop does not cut this short.
- **What a leader has claimed, it finishes.** An SMS is claimed once and is never sent by anybody else. If the term ends between the claim and the send, the message is still sent, within the 5 seconds for a send.
- **One name and one port for each process (F-17).** `SAUTI_ADMIN_ADDR` names the health and metrics address of every process. The defaults are 9100 (intake-gw), 9101 (ivr-controller), 9102 (dispatch-worker), 9103 (outbox-relay) and 9104 (console-api). outbox-relay still reads `SAUTI_HTTP_ADDR`, with a warning, if that is the only one set.
- **A migration gives way (F-18).** Each file runs with `lock_timeout` 3 s and `statement_timeout` 1 minute. On a refused lock the file rolls back and runs again after 1, 2 and 4 seconds. A file that PostgreSQL ends to break a deadlock runs again in the same way. Then it fails, and the error names the session in its way. A file that needs more time sets its own limit with `SET LOCAL`.
- **The Asterisk event stream is pinged (F-19).** ivr-controller pings every 10 seconds. A stream that does not answer within 5 seconds is closed, and the client connects again, as after any drop ([ADR-0034](ADR-0034-every-failure-path-ends-with-a-person.md)). While ivr-controller itself handles an event it reads no answer, so a ping during that time does not count, and the keys that wait in the stream are kept.
- **A dispatch leader that hangs steps down (F-20).**
  - The loop records its progress: each turn, each incident planned and each send made, whether it succeeded or failed. The longest step has a limit of 20 seconds.
  - After 2 minutes without progress, `lifecycle.StepDownOnStall` cancels the term. `pg.RunAsLeader` frees the lock, stays out for two tries of a standby, and then campaigns again. The process does not exit.
  - A loop may ignore the cancellation. It is then left behind after 10 seconds, and the lock is freed all the same. Its context is cancelled, so its later reads, plans and claims fail. No send can be made twice, because each one is claimed once in the store. The process does not campaign until that loop has returned. Until then, its `/readyz` check `dispatch_loop` fails and `SautiDispatchLoopStuck` pages: it needs a restart.
  - `sauti_dispatch_stalls_total` counts each stall and `SautiDispatchStalled` pages. The next leader looks healthy, so nothing else would tell.
- **outbox-relay does not start with values that no relay can run with (F-21):** `checkpoint_interval` outside 1 minute to 1 hour, `outbox_batch_size` outside 1 to 10,000, and `relay_poll_interval` of 0 or above 1 minute. The other processes read the same file and do start: a wrong value for the audit ledger must not stop the emergency lines.
- **A throttled SMS is sent once more (F-22).** After an HTTP 408 or 429, Sauti waits for the time in `Retry-After` (at most 2 seconds; half a second without it) and sends the message once more, if the 5 seconds for the send allow it. If it is still not taken, the attempt settles `unknown`. An `unknown` attempt is never sent again: the next rung of the ladder covers it ([ADR-0027](ADR-0027-channels-and-the-alert-ladder.md)). Nothing else is retried.

This record supersedes in part [ADR-0024](ADR-0024-dispatch-planners-and-postgresql-scheduler.md): a stalled leader does not only report itself not ready, it also steps down, and the wait for a leader at shutdown has a limit.

### Consequences

* Good: a lost host costs a takeover of at most about 16 seconds, not two hours. In a drill with two network namespaces, the lock was free 7 to 8 seconds after the host was cut off, and the standby led a second later. With the old code the lost host still held the lock when the drill ended, after 60 seconds.
* Good: every way out of a process frees its lock, and a supervisor sees a failure as a failure.
* Good: a forgotten database session holds intake up for about 3 seconds at a time, not until somebody ends it.
* Bad: probes cross the network every 5 seconds for each idle session. That is less than 2 kB a minute.
* Bad: a network cut of more than 10 seconds between a process and PostgreSQL now ends its sessions. The process connects again and campaigns again.
* Bad: a throttled message holds one of the 16 senders for up to 2 seconds longer.
* Limit: **HAProxy (P0, R-13).** The probes reach the machine at the other end of the TCP connection. If HAProxy stands between Sauti and PostgreSQL, that is HAProxy. Its client and server timeouts must be 30 seconds or less, and it must close the session to PostgreSQL when it loses the client. A lost host then costs up to that timeout and 5 seconds more, so 35 seconds and not 16. Pull a server's power as a drill.
* Limit: **`sautictl migrate` connects to PostgreSQL itself, not through HAProxy.** It holds its lock on one session, and a file may be quiet for up to a minute, which is longer than HAProxy's 30 seconds.
* Limit: **the supervisor must give a process at least 30 seconds to stop (P0, R-16).** The leaders, the pool and the listener can take about 20 seconds together. A shorter `TimeoutStopSec` ends the process while it hands its calls to a person.
* Limit: a process that is frozen as a whole (stopped by a debugger or a signal) cannot watch itself, and its machine still answers the probes. So it keeps its PostgreSQL session and its lock, and no standby can take over. Only an alert tells of it, and a person must restart the process:
  - dispatch-worker: `SautiDispatchLeaderMissing` pages after 1 minute ([dispatch-worker-down.md](../runbooks/dispatch-worker-down.md)). Meanwhile the watchdog in intake-gw escalates each incident that waits.
  - intake-gw: `SautiEscalationSignalStale` pages after 2 minutes ([escalation-signal-stale.md](../runbooks/escalation-signal-stale.md), mitigation step 4). Until the restart, that watchdog does not run, and nothing escalates an incident that waits.
  - `WatchdogSec` in the systemd unit could restart such a process. It is not in place (P0, R-16), and must not be set as things are: Sauti's programs do not send the notification that systemd waits for, so systemd would stop healthy ones.
* Limit: **whether a responder may be alerted is asked when their SMS is claimed, and not again.** If they are suspended, or the alert is withdrawn, in the 5 seconds for the send, the SMS can still go out. So can the SMS to a health centre whose turn ends in that time. It holds the colour, the category, the ward and the landmark, and no name or number of the caller. This is so with the second try and at the end of a term, and it was so before. One more question before each request would make the time shorter, not end it. An SMS that comes too late leads to the menu, which asks the store again: an alert that is over cannot be accepted. The SMS that tells the caller that help is on the way follows the same rule. A helper cannot give a report back, so it is wrong only if the report is closed in those seconds.
* Limit: only dispatch-worker watches its loop. The relay's calls have limits of their own (ADR-0004), and its lag is alerted on. The sweeper's loop and the loops of the outbound calls have no such watch.
* Limit: Africa's Talking does not document when it answers 408 or 429 (R-17). RFC 9110 says that a 408 means that the server did not get the whole request. A gateway that used 408 for something else could make Sauti send a message twice.

### Confirmation

- F-15: `internal/platform/pg/connect_integration_test.go::TestTheServerProbesEveryConnection`.
- F-16: `internal/platform/lifecycle/await_test.go::TestAwaitStopsThenWaitsForEveryLoop`, `::TestAwaitGivesUpOnALoopThatDoesNotStop`, `::TestCloseIsBounded`; `cmd/intake-gw/main_integration_test.go::TestIntakeGatewayReleasesItsLockWhenTheListenerFails`, `cmd/ivr-controller/main_integration_test.go::TestIVRControllerReleasesItsLockWhenTheListenerFails`, `cmd/dispatch-worker/main_integration_test.go::TestDispatchWorkerReleasesItsLockWhenTheListenerFails`, `cmd/outbox-relay/main_integration_test.go::TestOutboxRelayReleasesItsLockWhenTheListenerFails`.
- A second signal, and a claimed message: `internal/platform/lifecycle/await_test.go::TestASecondSignalDoesNotCutTheShutdownOff`; `internal/dispatch/deliver_test.go::TestAClaimedAlertIsSentWhenTheTermEnds`.
- F-17: `cmd/ports_test.go::TestDefaultPortsAreUniqueAndDocumented`, `cmd/outbox-relay/main_test.go::TestTheRelayStillReadsItsOldAddressVariable`.
- F-18: `internal/platform/pg/migrate/migrate_integration_test.go::TestMigrationGivesUpOnALockInsteadOfQueueingWrites`, `::TestAStalledWatcherDoesNotHoldTheMigrationUp`, `::TestMigrationAppliesOnceTheLockIsFree`, `::TestMigrationsRunUnderTheirLimits`, `::TestMigrationSurvivesADeadlock`.
- F-19: `internal/platform/ari/keepalive_test.go::TestHalfOpenEventStreamIsDetected`, `::TestASlowHandlerDoesNotCostTheEventStream`.
- F-20: `internal/platform/lifecycle/stall_test.go::TestABlockedLoopLosesLeadership`, `::TestAStalledLoopThatCannotBeStoppedIsAbandoned`, `::TestASlowLoopKeepsLeadership`, `::TestShutdownIsNotAStall`; `internal/dispatch/engine_test.go::TestASlowPassMakesProgress`, `::TestAHungPlanMakesNoProgress`; `internal/platform/pg/relay_integration_test.go::TestAStalledLeaderGivesWayAndCampaignsAgain`; `cmd/dispatch-worker/main_test.go::TestAStalledLoopEndsTheTerm`; `build/prometheus/sauti-rules.test.yml`.
- F-21: `internal/config/config_test.go::TestPlatformValuesAreValidated`.
- F-22: `internal/platform/africastalking/sms_test.go::TestThrottledSendRetriesOnce`, `::TestAThrottledSendIsNotARejection`, `::TestOnlyAThrottledSendIsRetried`; `cmd/dispatch-worker/smsresults_test.go::TestEveryMessageIsCountedByItsResult`.
