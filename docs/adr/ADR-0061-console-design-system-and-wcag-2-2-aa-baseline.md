---
status: accepted
date: 2026-12-26
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0013; ADR-0050; ADR-0051; WCAG 2.2; EN 301 549 v3.2.1 and v4.1.1; WAI-ARIA Authoring Practices; GOV.UK Design System
informed: Principal Investigator, Data Protection Officer
---
# ADR-0061: One design system for the coordinator console, held to WCAG 2.2 AA by tests

## Context and Problem Statement

The console grew one view at a time. Each view styled its own buttons, fields, tables, dialogs and messages, so the same action looked and behaved differently from tab to tab. An audit in December 2026 measured field borders at 1.6:1 against a required 3:1, no page heading on any view, scrolling tables that a keyboard could not reach, and errors shown as raw server text. Actions that cannot be undone (close an incident, split a call, close a breach, withdraw consent) and the dispatch stop ran on one press. A session could end without warning. The tile map never drew in a production build, because the bundler did not emit MapLibre's worker.

WCAG 2.2 is the current W3C Recommendation. WCAG 3.0 is a Working Draft. EN 301 549 v4.1.1 (2026) adopts WCAG 2.2, while the harmonised reference in the EU is still v3.2.1.

## Decision Outcome

The console targets WCAG 2.2 level AA. WCAG 3.0 is not a target until it is a Recommendation.

- **Tokens.** Colours, type and focus are CSS custom properties in `web/console/src/index.css`, with a light and a dark set, a `prefers-contrast` set and forced-colours support. There is no separate token file, because nothing else would read it.
- **Components.** `web/console/src/ui/` holds the only buttons, fields, tables, dialogs, notices and query states. Views compose them and do not style raw controls. Text is 16 px or larger and targets are 44 px or taller.
- **Actions that cannot be undone**, and the dispatch stop, open an alert dialog that states the consequence, with first focus on "Go back". Acknowledging an escalation stays one press, because delay there is the greater risk.
- **Nothing moves under a press.** The first paint waits up to 3 s for the first board, because banners and escalations push the page down. "Acknowledge" ignores presses for 0.6 s after the list of escalations changes, after its own place on the page changes, or, in a drawer, after its event number changes. A press on its way cannot then acknowledge an escalation that nobody has read. Results appear below the cards for the same reason.
- **Details follow the board.** An open drawer and the task lists reload when the live board shows a change, and at intervals while the board cannot confirm them.
- **Unknown is not zero.** A figure that has not been received reads "Not known". An error says whether the action failed, or may have been recorded, and what to do next.
- **Alerts** use more than one cue: text, shape, colour, the document title and an optional chime that starts off. A screen reader hears new escalations only. An open drawer repeats those still waiting, with the suspended-dispatch, stale-data and sign-out warnings, because a modal dialog makes the page behind it unreachable. No alert says that dispatch is working while the console has lost its own connection. The console, intake and dispatch share the operational store, so a fault there can stop all three, and the console cannot tell which one it is.
- **Session end** is announced five minutes ahead. The live stream still does not extend an idle session (ADR-0051), and neither do reloads that the console makes by itself: it marks them `Sauti-Unattended`. Time left is measured on the server's clock. A session store that cannot answer returns 503, not 401, so a short database fault refuses access without signing everyone out. During a fault the console cannot know the idle end, because another tab may have moved it. It therefore warns from its best estimate, but signs out by itself only when the session is certain to be over: at the fixed end of the session, or after one whole idle period in which no check got through. The console checks every five minutes, and the period runs from the first check that fails, or from when the computer was last awake if it slept before that check. Time asleep counts, because no other tab can extend the session then. An answered call that counts as activity starts the period again; the live stream and calls marked `Sauti-Unattended` do not. A check that gets through ends the countdown. At either limit, checks must still fail for 90 seconds, so that a computer that wakes, or has its clock corrected, asks the server first. An unwatched board can so stay in view for about 37 minutes after contact is lost, with the default idle period of 30, which is up to about 62 minutes after its last use, and for up to about three minutes past the fixed end; the alternative, a sign-out on an estimate, would lock out a coordinator who is at work, with no way to sign in again until the fault clears. A confirmation shows the sign-out warning too, and no other alert. It never turns into a question about another record when data reloads behind it. A split also names the merge that it undoes: the console reads the number of that merge from the merged call and sends it, so the server refuses the split if the call was merged again since.
- **Navigation** uses links and hash routes, so Back, bookmarks and new tabs work.
- **Themes** follow the operating system unless staff choose one. The choice is kept in `localStorage` and holds no personal data.

## Consequences

A new view gets its accessibility from the components, and a raw control or colour in a view fails a unit test. Coordinators confirm one more step before an irreversible action. `scripts/ci/a11y.sh` now also runs the console against fixtures, which adds about half a minute.

Automated checks find only part of what WCAG asks for. No conformance claim is made: that needs a test with real assistive technology and with coordinators, on the devices they will use. The confirmation wording and the chime need sign-off from the people who run dispatch. The base map still needs its tiles and style (`VITE_PMTILES_URL`, `VITE_PMTILES_STYLE_URL`); without them the 500 m grid is shown. [Open decisions](../reference/open-decisions.md) holds each of these questions, with its options and the role that decides: D-6 (how long an unattended board stays in view), P-10 (wording and chime), P-11 (tests with people), P-12 (dispatch by hand when the store is down) and O-5 (map tiles).

A split needs one more read to work: if the console cannot read the merged call, it does not offer the split, and shows "Retry". Two alternatives were rejected. A split without the merge number could undo a later merge. A field for staff to type the number would not show which merge they had seen, and showing that is the reason for the check.

## Confirmation

`web/console/src/ui/tokens.test.ts` checks token contrast in both themes and that views hold no raw controls or colours. `web/console/src/components/console.test.tsx`, `web/console/src/components/shell.test.tsx` and `web/console/src/lib/ux.test.ts` cover confirmations, alerts, session warnings, errors, identifiers and Kampala dates. `web/console/src/ui/wording.test.ts` keeps the [wording page](../reference/console-wording.md) and the screens the same. `web/console/tests/ui/console-ui.spec.ts` runs axe on every view at 320, 768 and 1440 px in both themes, and checks reflow, 200% text, target size, keyboard use and failure states. `web/console/tests/ui/tile-map.spec.ts` builds with tiles on and opens an incident from the map. `internal/platform/consoleapi/consoleapi_test.go::TestSessionStoreFailureIsNotASignOut` covers the 503, and `::TestUnattendedCallsDoNotExtendTheSession` the marked reloads. `web/console/tests/console.spec.ts` runs the same screens against a real `console-api`.
