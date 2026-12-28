# People and telephones, before messages with 912: design

**Date:** 2026-12-28 · **Status:** approved by the repository owner, built and off · **Decision:** [ADR-0073](../../adr/ADR-0073-people-and-telephones-before-messages.md)

## Intent

Messages between Sauti and 912 wait for an agreement. Emergencies do not. Until there is an agreement, a Sauti coordinator is the link between the two, by telephone.

## Goals

1. A coordinator speaks to a red caller, while responders are alerted.
2. A caller who presses no key reaches a person.
3. A coordinator is rung about 3 minutes after dispatch if nobody at the 912 desk has confirmed.
4. 912 can hand Sauti a case by telephone, and both sides use one reference.
5. Sauti's own calls leave lines for callers.

## Not in this design

- Accounts for 912 staff, and storage for what 912 says.
- A record that a coordinator telephoned 912.
- Any change to what happens today. Every part ships off.

## Constraints

Dispatch never waits. A protocol change has a flag. No new table or column without the DPO. A caller's number is never shown.

## Approaches

| Approach | For | Against |
|---|---|---|
| **A. A coordinator is the link, and existing records are used** (chosen) | Works with telephones only. One way to classify, locate and dispatch. Nothing new for the DPO to approve except codes | Needs a coordinator day and night |
| B. Callers go straight to 912 | Least work for Sauti | 912 has not agreed to take them, and Sauti loses the case and its times |
| C. A separate module for cases from 912, with its own tables | Room for 912's own number and notes | A second set of rules that drifts from the first, and records that need the DPO |

The owner chose A.

## Parts

| Part | Where |
|---|---|
| Red and silent callers | `internal/intake/ivr.go`, `internal/platform/ivr/controller.go`, `telephony/asterisk/extensions.conf` |
| Ring after the first unconfirmed call | `internal/platform/ivr/emsdesk.go` |
| Case form | `internal/intake/entry.go`, `internal/platform/consoleapi/cases.go`, `web/console/src/components/PhonedCases.tsx`, migration 0056 |
| Free lines | `internal/platform/ivr/lines.go` |

## Before it is switched on

The people and the order are in the [912 reference](../../reference/ems-link.md#people-and-telephones-until-messages-are-agreed).
