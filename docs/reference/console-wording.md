# Console wording for sign-off

**Type:** Reference (Diátaxis) · **Last updated:** 2026-12-26 · **Decision:** [P-10](open-decisions.md#p-10-confirmation-wording-and-the-escalation-chime) · **Status:** not yet approved

This page lists the words that a coordinator reads before an action that cannot be undone, and when the console, its connection or a session has a problem. Engineers wrote them. The people who run dispatch have not approved them.

Each line that starts with a bar is the exact text on the screen. Braces mark a value that the console fills in, such as `{reference}`. `web/console/src/ui/wording.test.ts` fails when a line here is no longer in the console, or when the console asks a question that this page does not list. An approval covers this page at one commit, so a later change to it needs a new approval.

"Go back" is the other button on every question, and it has the first focus.

## Close an incident

Asked by the coordinator and the Medical Director's role, from an open incident.

> Close incident {reference}?

> Pending responder alerts are stood down.

> Assigned responders are released ({number} shown here).

> Any responder who has accepted is released.

> A closed incident cannot be reopened.

The console shows the third line when it knows of assigned responders, and the fourth when it does not. The button reads:

> Close incident

## Split a merged call

> Split {merged call} from {reference}?

> It becomes its own incident again. The console cannot merge the two calls afterwards.

The button reads:

> Split {merged call}

When the console cannot read how the call was merged, the button is off and this line appears with "Retry":

> Unable to check how this call was merged, so it cannot be split yet.

## Suspend dispatch

> Suspend dispatch for every incident?

> Intake continues and records are kept, but no responder is alerted and nothing new is forwarded to a facility. Every incident is escalated to a coordinator, who must handle it.

> Alerts already sent may still be accepted. Only a person can resume dispatch.

> Recorded reason: {reason}

The button reads:

> Suspend dispatch now

## Take a responder off active duty

> Set {responder} to {status}?

> Only active responders are eligible, so this responder gets no new alerts until the status is set back to active.

The button reads:

> Set to {status}

## Move a breach to its next stage

> Move breach {breach code} to {stage}?

> The register records you as the person who made this change. Stages only move forward, so it cannot be undone.

> Form 7 reference: {form 7 reference}. Subject notice: {directive}.

The button reads one of these:

> Close breach

> Move to {stage}

## Complete or reject a data-subject request

> {Complete or Reject} request {subject reference}?

> The {type} request closes as {status}, with resolution code {code}. A closed request cannot be reopened.

The button reads one of these:

> Complete request

> Reject request

## Close a follow-up

> Close follow-up for {reference}?

> This records attempt {number} of {limit} and closes the follow-up as {outcome}.

> It opens again only if consent is recorded later.

> No further attempt can be recorded.

The console shows the third line after a refusal while attempts remain, and the fourth in every other case. The button reads:

> Close as {outcome}

## Record withdrawn consent

> Record withdrawn consent for {reference}?

> Withdrawal is final. No other consent status and no further attempt can be recorded for this incident.

The button reads:

> Record withdrawal

## Warnings that nobody asked for

**The board has lost its connection.** The bar gives the age of the data between the two lines.

> Live stream unavailable: board data may be stale

> Dispatch runs separately, and this console cannot confirm that it is working.

A screen reader announces it once, without the age:

> Live stream unavailable. Board data may be stale. Dispatch runs separately, and this console cannot confirm that it is working.

**Dispatch is suspended.**

> Dispatch is suspended: {reason}

**A new escalation has arrived.** A screen reader announces the line, and an open incident shows it.

> New escalation on {incident and reasons}.

> {number} new escalations. One is {incident and reasons}.

**The session is about to end.** The first line is for an idle session, the second for an idle session while the server cannot be reached, and the third for the fixed end.

> You will be signed out at {time} because the console has been idle. Watching the board does not count as activity.

> Your idle time runs out at {time}, but the console cannot reach the server to check. If it still cannot by {time}, it signs you out.

> Your session ends at {time}. Finish what you are doing, then sign in again.

**The session has ended.**

> Your session ended, so the console signed you out. Sign in again to continue. Signing out does not stop dispatch.

**A part of a page has failed.**

> This part of the page could not be shown ({fault}). This message does not show whether dispatch is working.

**The server did not say whether an action took effect.**

> {action} was not confirmed.

> It may or may not have been recorded. Refresh and check the record before you try again.

## The chime

The chime starts off. A button in the header turns it on for that browser until the page is reloaded, and sounds it once so that staff can hear it. It sounds once when new escalations arrive and does not repeat. It is two short tones, 880 Hz then 660 Hz, in a third of a second. `web/console/src/lib/chime.ts` makes the sound.
