# Runbook: Abandoned session after a danger "yes" or a red classification

| Field | Value |
|---|---|
| Owner | Coordinator on duty (clinical call-back) with the Medical Director |
| Severity | SEV-1 (a person may be in danger with no location) |
| Alert / trigger | `incident.escalated` with reason `abandoned_after_danger_yes` or `abandoned_red_before_dispatch` |
| Last reviewed: | 2026-12-28 |
| Last drilled | not yet drilled |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary
A caller answered yes at screen 2 (heavy bleeding, unconscious or not breathing normally), or was classified red by the category's danger question at screen 5 whatever they said at screen 2, then the session went silent for `abandon_after` before dispatch began (no T2). The Guide (§4) calls this the most dangerous partial record. The coordinator calls the caller back at once.

## Triggers and detection
intake-gw's abandonment sweeper (one leader across instances) flags the incident `abandoned` and escalates it, in one transaction. A caller who resumed an incident flagged `abandoned` earlier, then gave a danger `yes` (or was classified red) and dropped again before T2, is swept again and escalated, unless the incident is already escalated. The escalation rings the coordinator line until a coordinator presses 1. A call located to its ward whose dispatch never started is escalated `dispatch_not_started` the same way ([ADR-0034](../adr/ADR-0034-every-failure-path-ends-with-a-person.md)). If the line does not ring (ivr-controller down), list the open escalations with `sautictl escalations`.

## Impact
No dispatch has started: no location was given, or (rarely) the request that would have recorded T2 failed and the caller did not redial. Every minute counts.

## Diagnosis
1. Find the incident (read-only role): `SELECT id, reference, t1 FROM op.incidents WHERE escalated AND 'abandoned' = ANY (flags) AND t2 IS NULL ORDER BY t1 DESC;`
2. If the caller redialled within the resume window, the same incident continues and reaches dispatch on its own (a redial first records any T2 a failed request missed). Check whether `last_screen` has advanced or `t2` is set.
3. `last_screen = 8` with `t2` empty means Tool 1 finished but T2 was not recorded: the ward and landmark are on the incident; dispatch from them.

## Mitigation
Calling back needs the caller's number, and only the console's audited reveal may show it. No other tool may open a sealed identifier: that would bypass the identifier access controls. Sauti takes no live calls yet. Production refuses to start while clinical copy is PENDING and the key provider (P0) is absent.

1. On the console, open the case and use the audited reveal, with the reason **Caller callback**. A coordinator or the DPO can do this, after a recent sign-in. The reveal shows the newest number that this case was reported from, not a call-back number that the caller gave on screen 8. Then ring them. Never copy a number into chat or a messaging app (rule 3.6).
2. Get the location by voice. **The console cannot add a location to a case yet**, so this alone starts no dispatch. Ask the caller to dial again from the same phone.
   - **Within `resume_window`** (10 minutes after their last answer), the report goes on where it stopped. Dispatch starts once they give the place.
   - **Later**, the call opens a new case, and nobody will be sent to this one. Sauti gives the caller the new incident number at the end. Ring them again, ask for it, and open that case. If the board does not show it, look it up as `op_readonly`: `SELECT state, merged_into FROM op.incidents WHERE reference = '<incident number>';`. If `merged_into` is set, it joined a case nearby: [split it off](split-wrong-merge.md) if it is another emergency. Close the old case only when the caller has confirmed the new number, because a closed case cannot be opened again. A caller who chose a place outside the six wards is given no number: keep the old case open and escalate as below.
3. If the caller cannot dial again, find help by phone, as in steps 2 and 3 of [no eligible responders](no-eligible-responders.md#mitigation). An escalation that you have acknowledged does not ring again, so if you find no help, escalate as below.
4. If the caller is unreachable, the incident stays flagged. The console records each reveal, but not the attempts to call. Write down the reference and the time of each attempt, without the number, for whoever takes over.

## Escalation
Medical Director by voice if the caller is unreachable within 5 minutes, or if a caller in danger still has no help after 10 minutes, as for any red incident [without a responder](no-eligible-responders.md#escalation).

## Verification
Look at the case that the caller's report is in now, which is the new one after a late call. A responder has accepted it (T4), or somebody has arranged other help. T2 alone does not show that: it is also set while dispatch is suspended. If not, the Medical Director has the case. After a late call, the old case is closed. An entry in the reveal log proves neither: it is written before the number is opened, and it does not say that anybody was called.

## References
ADR-0018; `docs/reference/tool1-flow.md`; `internal/intake/sweeper.go`; Build Prompt §10.3; Engineering Guide §4.
