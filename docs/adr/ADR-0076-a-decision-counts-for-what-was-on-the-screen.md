---
status: accepted
date: 2026-12-30
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0051; ADR-0060; ADR-0070; the audit of 30 December 2026
informed: Principal Investigator, Medical Director, Data Protection Officer
---
# ADR-0076: A decision on the console counts for what was on the screen

## Context and Problem Statement

A coordinator decides from what the console shows. The audit found five ways in which the screen and the system could differ at that moment:

- **Somebody else had decided first.** Two people could suspend and resume dispatch within seconds, and the later press undid a decision that its author had never seen.
- **The live stream was silent.** A connection that dies without closing left an old board on the screen.
- **The computer was offline.** The browser held a press and sent it when the network came back, minutes later.
- **A request had no answer.** The button waited without end, and nothing said whether the action was recorded.
- **The session ended with the identity provider's token.** Many providers give a token a life of 5 to 60 minutes, so a coordinator was signed out in the middle of a case, and came back to an empty board.

What must be true for an action to count?

## Decision Outcome

**The person saw the state that the action changes, and the action is sent at once or not at all.**

- **To suspend or resume dispatch, the console sends the time of the decision that it showed.** If another one came later, the server changes nothing and says what stands.
- **A stream that is silent for 40 seconds is replaced,** and the console says that it is connecting again. The server sends the board at least every 15 seconds, changed or not. The console judges the age of a board by when the server began to read it from the database, not by when it arrived. An older board never replaces a newer one. Which one is older is not told by a time, because a clock can be set back. Each board has a number, `sequence`: how many transactions the database had finished when the board was read. Each read takes a transaction number itself, so a later board has a larger number also when nothing was written in between. Two boards have the same number only if the database was reading both at the same time, and then either may be shown. The answer to a request replaces a board with a smaller number, and every board that was on the screen before the request. The answer to an earlier request never replaces the answer to a later one. So the console also goes on when the database counts from a lower number, because it was restored from a copy or lost its last reads in a crash. A board of the stream that was on its way during the restore has a larger number and an earlier time. If the number and the time disagree, the console shows the board with the larger number and asks for a fresh one at once, or as soon as a request that is on its way has its answer. If a board comes late, or its time is 20 seconds or more away from the server's clock, the console asks for a fresh one. It also asks at the start and after the computer slept, because only the answer to a request shows what time it is on the server.
- **An action pressed offline is refused at once** and is never sent later.
- **Every action has a time limit** of 20 seconds. After it the console says that the action may have been recorded, and reads the state again. Revealing a number changes no state on the screen, so there the console says where the log lists each attempt. Signing out has 15 seconds. After them the console says that the person may still be signed in and must try again. The live stream has no such limit. For it, the rule of 40 seconds above holds.
- **A session has its own limits:** 12 hours after the sign-in, and 30 minutes without use unless `SAUTI_SESSION_IDLE_TIMEOUT` sets another time. The life of the ID token does not change them. A new sign-in ends the session that the browser had before, or it fails. A link on another site cannot begin a sign-in, because the browser then does not say which session it has. Such a link opens the console, which offers the sign-in. A sign-out that the identity provider sends also ends a sign-in that is still on its way back, which can take five minutes. For this it is kept for an hour. If it names a session, it refuses that session. If it names only the person, it refuses the sign-ins that they began before it, and lets a later one through. It does the same with a sign-in whose ID token had no session ID, also when it names another session of that person, because no sign-out could name that one. The start of a sign-in comes from the clock of console-api, and the time of the sign-out from the clock of the database. So a sign-in is refused if its start is earlier than the sign-out plus five seconds. That is enough while the two clocks differ by less than five seconds. A console-api from before migration 0059 does not say when a sign-in began, so during the upgrade it refuses that person for about five minutes.
- **After a sign-in, the console opens the case that was open.** The browser tab keeps the tab name and the case ID, and no name, number or reason. The console reads them once, and does not use them after 10 minutes. If nobody comes back to the console in that tab, they stay until the tab is closed.

## Considered Options

* **Bind the decision to what was shown** (chosen).
* **The last press wins, with a clear log.** Rejected: the log explains afterwards why dispatch ran when somebody had stopped it. It does not stop it from running.
* **Hold a press until the network is back.** Rejected: the case has moved on by then.
* **End the session with the ID token, and renew it with a refresh token.** Rejected: the console would have to store a long-lived secret of the provider for each session, to learn what a back-channel sign-out says at once.

## Consequences

* Good: nobody undoes a decision without having seen it.
* Good: a coordinator is not signed out in the middle of a case because of a setting at the provider.
* Neutral: a console page that was open before an upgrade sends no time, so it is told to reload before it can suspend or resume dispatch.
* Bad: a person whose account the provider closes keeps an open session until the provider sends the back-channel sign-out ([ADR-0051](ADR-0051-console-m5-enterprise-hardening-and-boardhub.md)). The how-to for the [identity provider](../how-to/prepare-production-oidc-idp.md) requires it before go-live.
* Open: the DPO has not yet accepted the 12 hours and the 30 minutes ([D-6](../reference/open-decisions.md#d-6-how-long-an-unattended-board-stays-in-view)).

## Confirmation

`internal/platform/wiring/console_integration_test.go::TestTheConsoleDecidesOnlyOnWhatWasShown` decides twice from the same screen on a real database. `internal/platform/consoleapi/signin_test.go::TestTheSessionOutlivesTheIDToken`, `::TestASignInEndsTheSessionBeforeIt`, `::TestASignInThatCannotEndTheSessionBeforeItFails` and `::TestASignInDoesNotBeginFromAnotherSite` prove the session's limits. `internal/platform/pg/opstore/console_gaps_integration_test.go::TestASignOutAlsoEndsASignInThatIsOnItsWay` stores the sign-out before the sign-in and at the same moment, and `::TestABoardHasTheTimeOfWhatItShows` changes a case while a board is being read. `web/console/src/lib/stream.test.tsx` proves that a silent stream is replaced, that a board that comes late shows its true age, also when the first one did, and that an older board replaces no newer one. `web/console/src/components/network.test.tsx` proves the offline press and the time limit. `web/console/src/App.test.tsx` proves that the case opens again once, and not long after.
