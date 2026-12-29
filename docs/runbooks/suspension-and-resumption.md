# Runbook: suspending and resuming dispatch

| Field | Value |
|---|---|
| Owner | coordinator lead, with the Medical Director and PI |
| Severity | SEV-1 when the stopping rule fires; SEV-2 for a planned suspension |
| Alert / trigger | the page `SautiDispatchSuspended`; log line `DISPATCH SUSPENDED by the stopping rule`; a `stopping_rule_breached` row in the register; `sautictl dispatch status` shows `SUSPENDED` |
| Last reviewed: | 2026-12-30 |
| Last drilled | not yet drilled |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary
While dispatch is suspended, intake continues and records are kept, but no responder is alerted and every incident is escalated to a coordinator (O6, [ADR-0026](../adr/ADR-0026-dispatch-suspension-and-stopping-rule.md)). Dispatch is suspended either by the stopping rule (red dispatch failure above 15% across 30 consecutive red incidents, Guide §14) or by a coordinator's decision. Only a person resumes it, and that decision is logged.

## Triggers and detection
- `SautiDispatchSuspended`: `max(sauti_dispatch_suspended) >= 1` for 1 minute. It fires for a planned suspension too, and stays until dispatch is resumed: it is the reminder that no responder is being alerted.
- Automatic suspension: dispatch-worker logs `DISPATCH SUSPENDED by the stopping rule`, and the register gains a `stopping_rule_breached` row with its numbers, followed by `suspended stopping_rule`.
- Manual suspension: a coordinator ran `sautictl dispatch suspend`, or pressed "Suspend dispatch" on the console's "Audit & Control" tab.
- Check with `sautictl dispatch status --dsn <op_readonly DSN>`. It shows the state and the last ten register rows, each dated, with the staff identity or "automatic".

## Impact
**The dispatch path is deliberately stopped.** Callers hear the suspended message with their incident number (pending the Medical Director's and PI's approval of its wording) instead of "help is coming". Every incident is escalated (`dispatch_suspended`), and again at each later suspension while it is open ([ADR-0068](../adr/ADR-0068-nothing-is-lost-unseen.md)). Coordinators must handle each one: call a responder or a health centre, and call the caller back through the console's audited reveal ([which number it shows](no-eligible-responders.md#mitigation)). Alerts sent before the suspension may still be accepted. Nothing new is forwarded to a health centre (the database refuses it); a forward already made still times out, and a centre's acknowledgement still reaches the caller.

A caller whose call ended while the suspension was being committed may have heard "help is coming": their closing screen was decided before the suspension. Their incident is in dispatch, so it is escalated like every other incident in flight, and the coordinator line rings about it. If ivr-controller is down and the line does not ring, list the open escalations with `sautictl escalations` ([no-eligible-responders.md](no-eligible-responders.md)).

## Diagnosis
1. `sautictl dispatch status --dsn <op_readonly DSN>` (keep passwords off the command line: [cli-sautictl.md](../reference/cli-sautictl.md)): who suspended dispatch, when, and why.
2. For a stopping-rule breach, list the red incidents behind it as `op_readonly`. The register row carries the failure count. For each recent red incident, check its T2 and T4 and whether it was escalated for lack of acceptance (`no_eligible_responder`, `red_no_acceptance`, `forwarded_to_facility` or `no_facility_acknowledged`).
3. Look for a common cause: responders unavailable in an area or at certain hours, an SMS outage (Part B), wrong gazetteer zones, or a dispatch-worker fault ([dispatch-worker-down.md](dispatch-worker-down.md)).

## Mitigation
1. **Tell the coordinators by voice** that dispatch is suspended and that every new incident is theirs. Brief the Medical Director and PI the same hour.
2. Record the event in the study's reportable-events process. The register row is the system's record of it; the study's report is separate.
3. Fix the cause. After you resume, the rule judges only red incidents dispatched since your resumption (a red incident fails when nobody accepts within 3 minutes of T2), so it cannot fire again on the old evidence — but it will on 30 new red incidents if the cause persists.
4. To suspend by hand (development and test only until the message is approved):

   ```sh
   sautictl dispatch suspend --dsn <op_console DSN> --reason coordinator_decision --staff <your staff subject UUID>
   ```

   It asks you to type `suspend`. If dispatch is already suspended, it says so and records nothing: note your own decision in the study's record.

   In production this is refused while `messages.dispatch_suspended` carries `PENDING-MD-PI` or `PENDING-TRANSLATION`. `sautictl` also refuses a configuration that has a fault. It then names the fault and records nothing. Run it again with `--config` and the configuration that the running services use, and the `sautictl` of their release.
5. To resume, after review with the Medical Director and PI:

   ```sh
   sautictl dispatch resume --dsn <op_console DSN> --reason <code, e.g. reviewed_with_md_pi> --staff <your staff subject UUID>
   ```

   It shows the suspension that you are about to end, and asks you to type `resume`. If another decision comes while you type, nothing changes: read the new reason first, then decide again. A resumption always carries the staff identity. Incidents still open are re-planned at once.

   The console's "Audit & Control" tab has the same two actions. It asks for a reason as a code, such as `network_outage`, and then asks you to confirm. If another decision came after the one that your page showed, it says "another decision came first", names the decision that stands, and changes nothing: read it, then decide again.
6. Never update `op.dispatch_control` or the register by hand: the register is append-only and the database refuses edits.

## Escalation
Medical Director and PI by voice within 1 hour of an automatic suspension. The Data Protection Officer is informed if the cause involves personal data, such as a messaging fault.

## Verification
- `sautictl dispatch status` shows `active` and the `resumed` row with your staff identity.
- New incidents are alerted again; check the first alert after resumption on the console.
- The audit ledger holds `dispatch.suspended` and `dispatch.resumed` entries (the outbox relay delivers them).

## References
[ADR-0026](../adr/ADR-0026-dispatch-suspension-and-stopping-rule.md), [ADR-0024](../adr/ADR-0024-dispatch-planners-and-postgresql-scheduler.md), [cli-sautictl.md](../reference/cli-sautictl.md), Guide §14, spec O6.
