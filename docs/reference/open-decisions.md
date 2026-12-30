# Open decisions: coordinators and their console

**Type:** Reference (Diátaxis) · **Last updated:** 2026-12-30 · **Design:** [ADR-0061](../adr/ADR-0061-console-design-system-and-wcag-2-2-aa-baseline.md) · **Checks:** [Traceability matrix](../traceability.md)

These decisions need a person, not code. The numbers continue the lists of the [evaluation audit](../explanation/evaluation-audit-2026-11.md#recommendations-to-the-owners): P for the Principal Investigator (PI), D for the Data Protection Officer (DPO), and O for the owner or operator. The audit and [issue 9](https://github.com/landwind22/SautiCare/issues/9) hold the earlier ones.

| ID | Question | Proposed decider | Status | Needed before |
|---|---|---|---|---|
| [D-6](#d-6-how-long-an-unattended-board-stays-in-view) | How long may an unattended board stay in view? | DPO | Open | live data on the console |
| [P-10](#p-10-confirmation-wording-and-the-escalation-chime) | Are the confirmation words right, and is the chime on? | PI, with the Medical Director and the coordinators | Open | coordinators use the console on a live shift |
| [P-11](#p-11-tests-with-people-and-real-devices) | Who tests the console, and what result is good enough? | PI, with P-5 | Open | coordinators use the console on a live shift, and any claim of WCAG conformance |
| [P-12](#p-12-dispatch-by-hand-when-the-operational-store-is-down) | How do coordinators dispatch when the operational store is down? | PI and Medical Director, with the operator and the DPO | Open | the first live dispatch |
| [P-13](#p-13-callers-who-are-put-through-to-a-coordinator) | May red callers and silent callers be put through to a coordinator? | PI, with the Medical Director | Open | `red_to_coordinator` or `silent_to_coordinator` is switched on |
| [D-7](#d-7-records-of-a-case-that-912-phones-in) | May Sauti keep the records of a case that 912 phones in? | DPO | Open | `ems_phoned_cases` is switched on |
| [D-8](#d-8-what-a-reference-to-a-person-looks-like) | What does a reference to a person who makes a data-subject request look like? | DPO | Open | live data on the console |
| [O-5](#o-5-map-tiles) | Where do the map tiles come from? | operator, with the DPO | Open | the map is relied on for places finer than 500 m |

## How to record an answer

1. The decider writes the answer, with its date, on [issue 10](https://github.com/landwind22/SautiCare/issues/10). Name the role, not the person.
2. A pull request changes the status here to **Decided**, adds the date, and links the answer.
3. The same pull request makes the change that the answer asks for, and updates ADR-0061 if the design changes.

Only the decider's own answer changes a status. A merged pull request, a passing check or a review by a bot is not an answer.

## D-6: How long an unattended board stays in view

**What is on view.** The board shows the reference, severity, state, elapsed time, ward, landmark and category of each incident. An open incident adds its events and alerts. A caller's number is not on the board. It appears only after an audited reveal, and the console clears it after 60 seconds.

**What happens today,** with the default `SAUTI_SESSION_IDLE_TIMEOUT` of `30m`:

| Situation | The console signs out |
|---|---|
| Nobody uses the console, and the server answers | 30 minutes after its last use |
| Nobody uses the console, and contact with the server is lost | at most about 37 minutes after the loss, and at most about 62 minutes after the last use |
| The session reaches its fixed end, 12 hours after sign-in | at that time, or up to about 3 minutes later if contact is lost |

Judge the 62 minutes. They occur when contact is lost just before the idle session would have ended. The console then waits one more idle period, because another tab may have extended the session. The server itself ends the session on time in every case. Only the picture on the screen stays.

For another idle time, the limits are the idle time plus 7 minutes after the loss, and twice the idle time plus 2 minutes after the last use. `web/console/src/components/shell.test.tsx` checks both limits for the default. Issue 39 holds the times of a real-time run with synthetic data.

**Outside guidance.** [NIST SP 800-63B-4](https://pages.nist.gov/800-63-4/sp800-63b.html) recommends at most 1 hour of inactivity and 24 hours overall at assurance level 2. The session is inside both limits. The picture on the screen can pass the first one by about 2 minutes in an outage. The guidance does not know who can see the screen in the control room, so it does not settle the question.

**Options.**

| Option | Effect | Cost |
|---|---|---|
| A. Keep `30m`, and set a screen lock on every device outside a staffed, access-controlled room | The lock hides the board in an outage too | The operator needs a device policy. A lock also hides the board from someone who watches it without touching it. |
| B. Set a shorter idle time | In an outage, at most about 52 minutes after the last use with `25m`, and about 32 with `15m` | A coordinator who only watches the board must press "Stay signed in" more often. The warning comes 5 minutes ahead, so keep the value at `10m` or more. |
| C. Add a cover to the console that hides the board after a time without input | Works without a device policy | It must be designed, built and tested. It also hides the board from someone who watches it. |
| D. Let the tabs of one browser tell each other when they were used | In an outage, about 32 minutes after the last use with `30m` | It must be designed, built and tested. An error in it signs out a coordinator who is at work, during a fault that stops a new sign-in. |

**Recommendation: A.** A screen lock works when the console cannot reach its server, and it protects everything else on the device too. If the devices cannot lock, choose B with `25m` now and plan D.

**Decide it together with P-12.** When the operational store is down, an open console holds the only list of waiting incidents, and the sign-out removes it. A shorter idle time protects the data, but it also leaves less time to copy that list. A screen lock protects the data and leaves the list in place.

**What would settle it.** The DPO knows where the consoles will stand, who can see them, and whether those devices lock.

## P-10: Confirmation wording and the escalation chime

**What to review.** [Console wording for sign-off](console-wording.md) lists the exact words. Answer these questions:

1. Does each confirmation say what really happens in your operation?
2. Can a coordinator understand each one in a few seconds, in the middle of a shift?
3. When the board loses its connection, what should the coordinator do? The bar now says that the console cannot confirm that dispatch is working. It gives no instruction, because no procedure has been approved ([P-12](#p-12-dispatch-by-hand-when-the-operational-store-is-down)).
4. Is the chime on, off, or a choice for each control room?

**Facts about the chime.** It starts off. A browser plays sound only after someone presses something on the page, so no setting can promise a chime on a console that nobody has touched. It sounds once and does not repeat. It is a second cue: the voice call to the coordinator repeats until somebody acknowledges the escalation.

**Recommendation.** Approve or change the words after the tests of P-11, not before. Leave the chime as a choice that starts off until those tests show that staff can hear it in the control room.

**What would settle it.** A written answer that names the commit of the wording page.

## P-11: Tests with people and real devices

**Why it is open.** Automated checks cover contrast, target size, reflow, keyboard use and the rules that axe knows. They cannot show that a coordinator understands a warning, or that a screen reader user can work a shift. The W3C also advises [tests with users together with an evaluation against the standard](https://www.w3.org/WAI/test-evaluate/involving-users/), because neither replaces the other. P-5 plans usability work for callers and responders. This decision adds the console.

**What to decide.**
- Whether the sessions need ethics approval or written consent.
- Which devices, browsers and screen readers the staff will use.
- Who takes part, and how many.
- What result is good enough.

**Recommendation.** Use the guide [Test the console with coordinators and assistive technology](../how-to/test-the-console-with-people.md). Include coordinators from every shift, and at least one person who uses a screen reader every day. Fix every failure in a task that stops, closes or splits something before live use.

**What would settle it.** The completed result tables, as comments on [issue 10](https://github.com/landwind22/SautiCare/issues/10).

## P-12: Dispatch by hand when the operational store is down

**What happens today.** Intake, dispatch and the console share one database, the operational store. While it is down:

- A new caller reaches a coordinator by phone. USSD tells callers to ring the voice line, and the voice line puts them through.
- No responder is alerted.
- Incidents recorded before the fault are visible only on consoles that were already open, for at most about 37 minutes.
- Nothing gives coordinators the responders' phone numbers. The console never shows them, with or without a fault.
- The paper form and its reserved references do not exist yet (R-7), and nothing can enter a paper incident later (F-80).

The runbook [Dispatch worker down](../runbooks/dispatch-worker-down.md#if-the-operational-store-is-down) has the steps that work without the store. They keep the list of waiting incidents. They do not tell a coordinator how to reach a responder.

**What to decide.**
- Where coordinators get the responders' numbers, who keeps them current, and how they are protected.
- Who declares the outage, and who declares its end.
- How to mark an incident that was covered by hand, so that the worker does not alert a second responder.
- How paper incidents enter the record.

**Options.**

| Option | Effect | Cost |
|---|---|---|
| A. Paper: a contact list, the form of R-7, and a copy of the board from an open console | Works without any system | It needs a console that was open when the fault began. The contact list is staff personal data. |
| B. Also keep a regular copy of the waiting incidents outside the store | Works if every console was closed | It must be designed, built and tested. It is a new kind of record, so the DPO must approve it (hard constraint 12). |

**Recommendation: A before the first live dispatch,** with a drill that stops the store. Decide B from what the drill shows.

**What would settle it.** A procedure that the PI and the Medical Director approve, and the record of one drill.

## P-13: Callers who are put through to a coordinator

**What happens today.** A red caller answers a machine only. A coordinator is rung when a role is still open after 3 minutes, or when something fails. A caller to the voice line who never presses a key is cut off after two repeats.

**What is built, and off** ([ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md)). `red_to_coordinator` puts a red caller through as soon as the place is known, while responders are alerted. `silent_to_coordinator` puts a silent caller through.

**What to decide.**
- Whether each may be switched on. Each changes the study protocol.
- Who is on duty, day and night, and how many calls they can take at once.
- What a coordinator says to a red caller, and when they end the call.
- How often a silent call may turn out to be noise before the second switch is turned off again.

**Recommendation.** Switch on `red_to_coordinator` first, once a coordinator is on duty at all hours. Count the red calls of the first weeks, then decide about silent callers. Without somebody on duty, a red caller hears ringing and hold messages for up to about two minutes before the reference, which is worse than today.

**What would settle it.** The PI's answer through the amendment gate, and a duty roster.

## D-7: Records of a case that 912 phones in

**What is built, and off** ([ADR-0073](../adr/ADR-0073-people-and-telephones-before-messages.md)). A coordinator types what 912 says on the telephone. With `ems_phoned_cases` on, Sauti keeps these for such a case:

- the same answers as for any caller, with the call-back number and a place in words sealed
- the channel value `console`, and the flag `ems_phoned_in`
- who entered it, in the incident's log and in the audit ledger
- a keyed hash of the whole form in the log, which recognises the same form if it is sent twice. It does not say what the form had, and links no two cases

No table and no column is new. 912's own case number is not kept.

**What to decide.**
- Whether 912 may give Sauti a person's number by telephone, and on what basis.
- Whether whoever rings Sauti from that number may be connected to the responder of the case, as other callers are. It is built that way, because the responder's own call to that number shows Sauti's number, and a person who missed it rings back. It ends when the case joins a caller's report, because the responder then rings that caller. If 912 gave a wrong number, a stranger could be connected. Numbers stay hidden in both directions.
- Whether 912's own case number should be kept. It would be a new kind of record.

**Recommendation.** Agree to the records above, and leave 912's number out until the agreement with 912 says what it is needed for. Both sides use Sauti's reference.

**What would settle it.** The DPO's written answer, and an updated data protection impact assessment.

## D-8: What a reference to a person looks like

**What happens today.** Whoever opens a data-subject request types a reference to the person. Sauti takes any code of up to 64 letters, digits, dots, dashes, underscores and colons. It refuses 9 or more digits in a row, because that reads as a telephone number, unless the code is a UUID or a hash. It does not notice a shorter local number, or a name such as `Nakato.Sarah`. The page asks for "no phone/name".

**What to decide.** The form of the reference, who gives it out, and where the list that links it to the person is kept.

**Recommendation.** One fixed form that cannot hold a name, such as a year and a serial number. Sauti can then refuse everything else.

**What would settle it.** The DPO's written answer.

## O-5: Map tiles

**What happens today.** The console draws a grid of 500 m squares. It draws a street map only if both `VITE_PMTILES_URL` and `VITE_PMTILES_STYLE_URL` are set when the console is built. The [environment reference](environment.md) describes them. Tests draw the map with an empty style, so no real tiles have been checked.

**Options.**

| Option | Effect | Cost |
|---|---|---|
| A. Keep the grid | Works today and needs no outside data | Staff see a square and a landmark, not a street |
| B. Host one tile file, its style, fonts and icons in Uganda | Streets on the map, and requests stay in the country | The operator must host, update and credit the data |
| C. Use a public tile service | Least work | Each request tells a foreign host which area a coordinator is looking at. This breaks hard constraint 1. |

**Recommendation: B before field use, and A until then.** Refuse C. If the tiles are on another host than the console, name that host in `SAUTI_CONSOLE_TILE_ORIGIN`.

**What would settle it.** The host, the source of the map data and its licence, and the map checks in the test guide.

## Settled

| Question | Answer | Where |
|---|---|---|
| May the console split a call when it cannot read how the call was merged? | No. It offers "Retry". | [ADR-0061](../adr/ADR-0061-console-design-system-and-wcag-2-2-aa-baseline.md), Consequences |
| May the console sign out on an estimate while the server cannot be reached? | No. It signs out only when the session is certain to be over. | [ADR-0061](../adr/ADR-0061-console-design-system-and-wcag-2-2-aa-baseline.md), Session end |
| May the console say that dispatch is working while its own connection is down? | No. A fault in the database that they share stops both, and the console cannot tell. | [ADR-0061](../adr/ADR-0061-console-design-system-and-wcag-2-2-aa-baseline.md), Alerts |
