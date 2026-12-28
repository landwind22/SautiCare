# What is automatic, and when a person steps in

**Type:** Reference (Diátaxis) · **Last updated:** 2026-12-28 · **Code:** `internal/incident/reasons.go`, `internal/dispatch/plan.go`, `internal/intake/sweeper.go`, `internal/intake/watchdog.go` · **ADRs:** [ADR-0019](../adr/ADR-0019-signed-triage-decision-table.md), [ADR-0034](../adr/ADR-0034-every-failure-path-ends-with-a-person.md), [ADR-0067](../adr/ADR-0067-one-code-and-one-number.md), [ADR-0068](../adr/ADR-0068-nothing-is-lost-unseen.md), [ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md)

Sauti triages and dispatches without a person. A coordinator is rung when an automatic step fails, or when nobody has come. The times below are the values in `config/gated/`.

## What Sauti does by itself

| Step | How it decides |
|---|---|
| Who is calling | the keyed hash of the number: a responder gets their menu, everyone else the emergency questions |
| How severe it is: red, yellow or green | a signed table of rules, read on the caller's keys. No model takes part |
| Where it is | the ward and landmark that the caller chose, or the centre of the ward |
| Whether it is a repeat of another call | same category, neighbouring zone, within 15 minutes, and the patient of the first call has not left yet |
| Who is asked to go | the nearest available responders for each role. Red: the 3 nearest at once. Yellow and green: one after another |
| How they are asked | SMS at once, then a voice call after 20 seconds. The code answers at any time |
| Who gets the job | the first to accept, for each role. The others are told that they are no longer needed |
| What the caller is told | "help is on the way", after the first acceptance |

## When a coordinator is rung

The coordinator line rings every 2 minutes until somebody presses 1. After 3 unanswered rings the backup line rings too. The most dangerous case comes first: red, or a reported danger sign. An escalation that has waited over 10 minutes pages the engineer on call, once the paging service is set up (P0).

| What happened | When | Reason code |
|---|---|---|
| The rules could not run. The case is treated as red | at once | `triage_rule_error` |
| A red case has a role that nobody has accepted | 3 minutes after dispatch began | `red_no_acceptance` |
| Nobody is left to ask for a role | at once | `no_eligible_responder` |
| Dispatch has done nothing for a case whose patient still waits, or could not process it | after 2 minutes, or at once | `dispatch_stalled`, `dispatch_error` |
| The caller stopped answering after a danger sign, after a red result, or after giving a ward | after 120 seconds of silence | `abandoned_after_danger_yes`, `abandoned_red_before_dispatch`, `dispatch_not_started` |
| The voice line could not go on: three wrong keys, silence after an answer, or a fault. The caller is also put through | at once | `voice_handed_over` |
| The caller rang their helper and nobody answered. The caller is also put through | at once | `bridge_unanswered` |
| The caller rang the free number again, and nobody has accepted their report. A report that they can still go on with does not count: it has a question left, and the caller answered or rang less than 10 minutes ago (`resume_window`; 9 minutes if they are offered an alert or a connection, which takes time). If several of their reports wait, each one counts, 20 at most, also if a helper is on the way for another one. On the bridge, if the helper is gone since the offer, every open report counts, 20 at most | at once, at most once in 10 minutes for each report | `bridge_unanswered` |
| The responder reports that they cannot find the patient, or that the place is unsafe | at once | `assigned_follow_up` |
| Dispatch is suspended, by staff or by the stopping rule | at once, and again at each later suspension | `dispatch_suspended` |
| Somebody accepted, but the patient has not left the scene and the case is still open | 20 minutes after the first acceptance | `assigned_follow_up` |

With `mode: amended`, three more reasons apply: `no_responder_nearby`, `forwarded_to_facility` and `no_facility_acknowledged`.

Three more are built and switched off ([ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md)):

| What happened | When | Reason code | Switch |
|---|---|---|---|
| A red report has a place. A red caller on the voice line is also put through | at once. Responders are alerted at the same time, or after the last question if dispatch waits for it | `red_report` | `red_to_coordinator` |
| A caller to the voice line never pressed a key. The caller is also put through | after the first question and two repeats | `silent_caller` | `silent_to_coordinator` |
| Nobody at the 912 desk has confirmed | about 3 minutes after dispatch began, whether or not a line was free for a call, or at once if the desk has no usable number | `ems_desk_unconfirmed` | `ems_desk_notify` |

The first two need a coordinator on duty day and night.

The [runbook](../runbooks/no-eligible-responders.md) says what to do for each, and lists the codes that only a flag or an old record can give.

A person also closes each finished case on the console. Nothing waits for that: a responder is free as soon as their part is recorded as done.

## Cases that reach nobody today

All three are known, and all are decisions for the Medical Director or the PI.

- A caller who answers no danger sign, or does not know, and whose call drops before they give a ward ([finding V-07](../explanation/evaluation-audit-2026-11.md)).
- A caller to the voice line who never presses a key, unless `silent_to_coordinator` is on. The call ends after two repeats.
- A caller who reports a danger sign and then chooses "somewhere else" as the ward, unless `out_of_area_escalate_after_danger` is on.

## What would leave less for people to do

None of these is a fault to fix. Each changes the study protocol, so the Principal Investigator (PI) or the Medical Director decides, through the amendment gate.

| Change | Effect | State |
|---|---|---|
| `mode: amended` in `config/gated/dispatch.yaml` | When nobody close by can go, Sauti widens the search to 2.5 km by itself and then calls the nearest health centre. The coordinator is still told, but no longer has to find the helper | built, off |
| Ask the caller whether help came, before ringing a coordinator about it | Replaces the ring at 20 minutes in most cases | planned in M3 |

No setting lets a model decide or lower the severity. That is a rule in `governance/ai_risk_manifest.yaml`.
