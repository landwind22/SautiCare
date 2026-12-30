# Console wording for sign-off

**Type:** Reference (Diátaxis) · **Last updated:** 2026-12-30 · **Decision:** [P-10](open-decisions.md#p-10-confirmation-wording-and-the-escalation-chime) · **Status:** not yet approved

This page lists the words that a coordinator reads before an action that cannot be undone, when the console, its connection or a session has a problem, and about [912](#912). Engineers wrote them. The people who run dispatch have not approved them.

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

## Record that a health centre took the case

Asked by the coordinator and the Medical Director's role, from an open incident, for each health centre that has the request and has not acknowledged it. The coordinator presses "Took the case by phone" when somebody at the centre has said so on the telephone.

> Did {health centre} say by phone that it takes {reference}?

> Sauti calls no other health centre for this case, and tries to tell the caller by SMS that this one has the request. The search for a responder goes on. This cannot be undone.

If another health centre took the case before, or the patient has left the scene, the second paragraph reads:

> Sauti calls no other health centre for this case. It sends the caller no SMS about this one, so tell them yourself. This cannot be undone.

The button reads:

> Record that it takes the case

## Suspend dispatch

> Suspend dispatch for every incident?

> Intake continues and records are kept, but no responder is alerted and nothing new is forwarded to a facility. Every incident is escalated to a coordinator, who must handle it.

> Alerts already sent may still be accepted. Only a person can resume dispatch.

> Recorded reason: {reason}

The button reads:

> Suspend dispatch now

## Resume dispatch

> Resume dispatch for every incident?

> Responders are alerted at once about every incident that is still open.

> Dispatch was suspended at {time}: {reason}. Check first that the cause is gone.

> Recorded reason: {reason}

The button reads:

> Resume dispatch now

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

**The server did not say whether an action took effect.** The console reads the record again by itself. The second line shows when no answer came in 20 seconds.

> {action} was not confirmed.

> The server did not answer in time.

> It may or may not have been recorded. Refresh and check the record before you try again.

**An action needs a fresh sign-in.** The console leaves for the sign-in page and comes back. The first line shows when an incident is open, and the second when none is.

> You come back to this incident. The console does not keep what you entered.

> You come back to this section. The console does not keep what you entered.

**An action was pressed while the device is offline.** The console does not keep it to send later.

> {action} was not sent, because this device is offline. Try again when the connection is back.

**A press on "Refresh" could not read the board.** It follows "Board refresh failed."

> The board shows the last data received.

## Incidents without an exact place

"Tasks & Tool 4" lists the incidents that Sauti placed only by their ward. Dispatch has started on every one of them ([source](../../internal/intake/service.go)).

> Sauti knows only the ward of these incidents. Dispatch does not wait for the exact place: it searches the whole ward. Call the caller back to ask for a landmark.

## 912

The section "912", the board and an open incident show these ([ADR-0064](../adr/ADR-0064-coordinators-see-912s-answers-and-unconfirmed-calls.md)). None tells the coordinator what to do, because it is not agreed who telephones 912.

**A call to the 912 desk.** The last line is for a ward whose centre has no number.

> Nobody has confirmed yet.

> Nobody confirmed, and Sauti has stopped ringing.

> Sauti rang nobody, because it has no number for the 912 centre of this ward.

On the board the same incidents read:

> 912 has not confirmed yet

> 912 did not confirm

> 912 was not rung

A screen reader hears this on every page when Sauti has given up on a call:

> 912 did not confirm {number of incidents}.

**A request for an ambulance.**

> No answer yet

> No answer when last read

> 912 has not been given this request.

An answer to a request that was taken back ends with:

> for an earlier request

> 912 has not confirmed that it has seen this incident.

> When last read, 912 had not confirmed that it had seen this incident.

> An answer from before {time} would not show here.

> And {number of more reports} on units, not shown here.

When the page lists no incident, it says one of these. The second is for an old reading, and the third for a reading that is not complete.

> Sauti has shared no incident on the board with 912.

> When last read, Sauti had shared no incident on the board with 912.

> The console cannot tell whether Sauti has shared an incident on the board with 912.

**What the console cannot know.**

> The console cannot tell what 912 has answered.

> The console cannot tell whether 912 has this request.

> The 912 link does not answer, and nothing has been read from it. The console cannot tell what 912 has answered.

> The 912 link has not been read since {time}. What 912 has answered since then is missing here.

> Sauti has given 912 nothing new since {time}. 912 does not know of later incidents.

> 912's system has not been in contact since {time}. It may not know of later incidents.

> 912's system has not been in contact yet. It may not know of any incident.

> Too many incidents are open to read them all. For {number} of them the console cannot tell what 912 has answered.

**Switched off or not connected.**

> Calls to the 912 desk are switched off. Sauti does not ring 912 about any incident.

> This console is not connected to the 912 link, so it cannot show what 912 has answered.

## A case that 912 phones in

The section "912" shows these when `ems_phoned_cases` is on ([ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md)). The questions themselves are those of Tool 1, in the words of `config/gated/tool1.yaml`, so this page does not list them.

> When 912 phones a case in

> Take it down here. Sauti alerts responders at once, as for a caller.

> Ask the person at 912 these questions while they are on the line.

> If the place is in none of these, Sauti cannot send anybody. Say so to 912, and enter no case.

> Ask 912 for the number of the person who rang them. Sauti cannot take the case without one. It is stored sealed, and does not show on the board.

The button reads:

> Enter the case

**The case is entered.** The second line shows only when the case was open already, and the third only while dispatch is suspended.

> Read this number to 912, and ask them to write it down. Both sides use it from now on.

> Sauti already had this case, so the two are now one. This is its number.

> Dispatch is suspended, so no responder has been alerted. A coordinator must handle this case.

**The server did not say whether it has the case.** The answers can then no longer be changed.

> Sauti may already have this case. Press the button again: Sauti does not enter it twice.

**The coordinator closes a form that has answers.** The second line shows when the server did not say whether it has the case.

> Leave this case?

> The answers are lost, and Sauti alerts nobody.

> Sauti may or may not have it. Look for it on the board.

The button reads:

> Leave the case

**The questions could not be loaded.**

> The console cannot tell whether a case that 912 phones in can be entered here.

On the board and in an open incident, such a case reads:

> Phoned in by 912

> 912 phoned this case in, {time}.

## The chime

The chime starts off. A button in the header turns it on for that browser until the page is reloaded, and sounds it once so that staff can hear it. It sounds once when new escalations arrive and does not repeat. It is two short tones, 880 Hz then 660 Hz, in a third of a second. `web/console/src/lib/chime.ts` makes the sound.
