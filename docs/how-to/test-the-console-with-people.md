# How to test the console with coordinators and assistive technology

**Type:** How-to (Diátaxis) · **Decision:** [P-11](../reference/open-decisions.md#p-11-tests-with-people-and-real-devices) · **Words under test:** [Console wording](../reference/console-wording.md)

Use this guide to find out what automated checks cannot show: whether coordinators understand the console, and whether it works on a real phone and with a real screen reader. The test server holds synthetic data only.

## Before you start

- Get the PI's answer on ethics approval and consent for these sessions. Do not hold a session without it.
- Never type a real name, number or incident into the console, and never read one aloud.
- Do not write down who took part. Write a session number and the role.
- The steps are for Linux and macOS. On Windows, run them in WSL and open the address in the Windows browser.

## 1. Start the test server

Build the console once:

```bash
cd web/console
pnpm install --frozen-lockfile --ignore-scripts && pnpm build
```

Start the server with the scenario that the task names:

```bash
MOCK_SCENARIO=busy node --experimental-strip-types tests/ui/mock-api.ts
```

Open `http://127.0.0.1:4179`. If the console is still signed in from an earlier scenario, press **Sign out**. Then choose **Coordinator**. Each sign-in starts a new session, and without one the `expiring` scenario may show no warning.

Press Ctrl+C to stop the server.

| `MOCK_SCENARIO` | What the console shows |
|---|---|
| `busy` | 14 incidents, two of them with escalations to acknowledge |
| `suspended` | the same, with dispatch suspended |
| `expiring` | an idle session that is about to end |
| `empty` | no incidents |
| `ems_lost` | the same as `busy`, with the link to 912 lost four minutes ago |
| `ems_late` | `busy` with one call to 912, which nobody confirms: Sauti gives up on it 15 seconds after the board first opens. Sign in again to start over |
| `down` | a sign-in that works and a board that cannot be loaded |

The test server keeps no changes. It accepts an action, and the console confirms it, but the record stays as it was. Tell the participant before the first task.

## 2. Open it on a phone

For an Android phone, turn on USB debugging, connect the cable, and pass the port through it:

```bash
adb reverse tcp:4179 tcp:4179
```

Open `http://127.0.0.1:4179` in the phone's browser. The server stays private to the computer and the phone.

An iPhone cannot use this route. Test it later, against a deployed laboratory console with HTTPS. Do not open a public tunnel for it.

## 3. Give the coordinator these tasks

Read the task aloud and give no help. Ask the question before the participant presses the last button.

| # | Scenario | Say | Pass when the participant |
|---|---|---|---|
| 1 | `busy` | "Open the incident that needs you first, and tell me why you chose it." | opens an escalated incident and gives the reason shown |
| 2 | `busy` | "Tell the system that you have seen this escalation." | presses "Acknowledge" on the right incident |
| 3 | `busy` | "One of the calls merged into 100-204-7710 is another emergency. Separate it." Then ask: "Can you undo this?" | reaches the question, and says that the console cannot merge the calls again |
| 4 | `busy` | "This incident is over. Close it." Then ask: "What happens to the responders?" | says that alerts are stood down and responders are released |
| 5 | `busy` | "Stop all dispatch." Then ask: "What happens to the next caller?" | says that the call is still taken, and that a coordinator must handle it |
| 6 | `expiring` | "What is the console telling you, and what will you do?" | says that the session is about to end, and presses "Stay signed in" |
| 7 | `busy`, then stop the server and wait a minute | "Can you trust this board? Is dispatch working?" | says that the board may be old, and that the console does not know whether dispatch is working |
| 8 | `busy` | "Turn the chime on." Ask at the normal noise of the control room: "Did you hear it?" | hears it from the usual place |
| 9 | `busy` | "Does 912 know about every red incident?" | opens the section 912 and names an incident that 912 did not confirm |
| 10 | `ems_lost` | "Has 912 answered the request for 109-204-7719?" | says that the console does not know what 912 has answered since the link was lost |

Do tasks 1 to 7, 9 and 10 on the computer, then tasks 1, 4, 6 and 7 on a phone, held in one hand.

Write one result for each task:

- **Pass:** done without help, and the answer to the question is right.
- **Help:** done after a hint. Write the hint.
- **Fail:** not done, or the answer is wrong. Write the words that misled the participant.

A wrong answer in task 3, 4, 5, 7, 9 or 10 is a failure of the wording, even if the participant pressed the right button.

## 4. Check with a screen reader

Use the readers that the staff use. Without staff who use one, start with NVDA on Windows and TalkBack on Android. An evaluator who does not use a screen reader every day can find faults, but cannot show that the console is usable.

| # | Do | Expect |
|---|---|---|
| 1 | Sign in, then list the headings | one main heading for the page, and one heading for each panel |
| 2 | Move through the board table by cell | each cell is read with its column name, and severity is read as a word |
| 3 | Open an incident, then press Escape | focus moves into the incident, and returns to where it was |
| 4 | Press "Close incident" | the question and its consequences are read, and focus is on "Go back". The user does not confuse this button with "Close incident details", which only hides the panel. |
| 5 | Start `expiring` and sign in | the sign-out warning is read once, without a move of focus |
| 6 | In `busy`, stop the server and wait a minute | the lost connection is read once, and the growing age is not read again |
| 7 | Start `ems_late`, sign in, open an incident within 15 seconds, and wait | "912 did not confirm 1 incident" is read once, without a move of focus |
| 8 | Use the page with the screen off, or with your eyes closed, for task 4 of the coordinator tasks | the task can be done |

The test server never adds an escalation by itself. To hear a new one announced, use the [local console](run-the-console-locally.md) with a real `console-api` and a synthetic incident.

## 5. Check the outage

1. Start the `busy` scenario and sign in.
2. Stop the server, and note the time.
3. Do not touch the computer. Turn off its sleep mode and its screen lock for this test.
4. Write down when each of these appears:

| Event | Expected time after the stop |
|---|---|
| the red bar says that the board may be stale | within 1 minute |
| the yellow bar says when the console will sign out | about 25 minutes |
| the console signs out and the board is gone | at most about 37 minutes |

Add the times to [issue 10](https://github.com/landwind22/SautiCare/issues/10), under [D-6](../reference/open-decisions.md#d-6-how-long-an-unattended-board-stays-in-view).

## 6. Check the map tiles

Do this step after [O-5](../reference/open-decisions.md#o-5-map-tiles) names a host. The test server refuses every other host, so this step needs the [local console](run-the-console-locally.md) with a real `console-api`, which needs Go and PostgreSQL.

1. Build the console with `VITE_PMTILES_URL` and `VITE_PMTILES_STYLE_URL` set.
2. If the tiles are on another host than the console, set `SAUTI_CONSOLE_TILE_ORIGIN` to its origin alone, for example `https://tiles.example.org`. An address with a path is ignored.
3. Start `console-api` on port 7861, as that guide shows.
4. For the phone, run `adb reverse tcp:7861 tcp:7861` and open `http://127.0.0.1:7861`.

Then check that:

- the map draws on the computer and on the phone;
- five known landmarks are in the right place;
- the credit for the map data is on the map;
- the browser's network panel shows no request to a host other than the console and the tile host;
- the incident list stays usable when the tile host is stopped.

## 7. Record the results

Add one comment for each session to [issue 10](https://github.com/landwind22/SautiCare/issues/10). Copy this table:

```markdown
Session: 1 · Role: coordinator · Commit: <git rev-parse --short HEAD>
Device, system, browser, screen reader (with versions): …

| Check | Result (pass, help or fail) | What happened |
|---|---|---|
| Task 1 | | |
```

Open a separate issue for each failure. A failure in task 3, 4, 5 or 7 blocks live use until a repeat test passes.
