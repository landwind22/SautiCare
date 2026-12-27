---
status: accepted
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0027; ADR-0028; ADR-0029; ADR-0034; ADR-0067; the November 2026 UX audit
informed: Principal Investigator, Medical Director, Data Protection Officer, coordinators, technical operator, translators
---
# ADR-0069: A voice call never goes silent, and says what the listener needs

## Context and Problem Statement

[ADR-0029](ADR-0029-interaction-standards-for-voice-ussd-sms.md) settled how Sauti's voice calls behave. The [November 2026 audit](../explanation/ux-audit-2026-11.md) had found these faults, and the code still had them:

- A coordinator or a health centre heard their call once, then nothing for 2 minutes. The only coordinator line stayed busy (F-29). A database error on key 1 also left silence (F-28).
- A coordinator heard ten digits and a reason: no colour, no category and no place (F-25). A health centre did not hear where the patient is (F-32).
- A responder who picked up late heard a live alert, also after a stand-down. Key 1 overturned their own decline (F-24).
- Nobody could see whether a voice alert was answered (F-30).
- A caller with a hidden number lost the digits she had typed if she did not press `#` (F-33).
- The bridge began with silence and spoke only one language (F-35).

How much of ADR-0029 can be built with the recordings that are already listed?

## Decision Drivers

* An answered call never leaves a person in silence, and never holds a line for nothing.
* Nobody acts on a call that is out of date.
* No new clinical wording. No change to triage or to the protocol's times.
* The bridge never tells who has reported (T-030).

## Decision Outcome

Chosen: **build all that the listed recordings can say, and name what waits for a recording or a person.**

**Coordinator, health-centre and 912 desk calls** (`internal/platform/ivr/menu.go`, one type for all three; the desk is off by default, [ADR-0063](ADR-0063-three-ways-to-work-with-912.md)):

- After 10 seconds without a key, the call says its message again, at most twice. Then Sauti hangs up. Nothing is acknowledged, so the escalation rings again, or the next health centre is tried. A key that was pressed before the hang-up still counts, also when it waits behind slow work for other calls. If Asterisk reports that a message failed to play, Sauti hangs up at once: a missing recording does not come back. From then on only key 1 counts. If Asterisk does not take the request to play it, the message is tried again after 10 seconds.
- `SAUTI_OUTBOUND_NO_INPUT` stays, with the same default. It is the longest that a coordinator or health-centre call may last without a key, however long its message is. It does not apply to the 912 desk: a desk call lasts 90 seconds at most, whatever is pressed, because the next one relies on it. After a change of leader, the next one begins the call and its 90 seconds again, and ends a call only when they are over. No second call is placed while Asterisk still holds the first.
- If the database does not take key 1, the message is said again at once, and the key can be pressed again. If the incident ended while the call was open, the key can never be recorded and the message is no longer true: the call ends.
- The coordinator hears the reference, the colour, the category, the ward and the landmark, and then the reasons. If the database does not answer within 1 second, the call goes on without the colour, the category and the place, and asks again before the next hearing.
- The health centre also hears the ward and the landmark. All calls take these words from the same functions in `sounds.go`. Whoever answers hears them before any key, also a voicemail box or the person that a line is forwarded to. So these lines must have neither ([voice-alerts-failing.md](../runbooks/voice-alerts-failing.md)). No call says who reported, or their number.
- A landmark that a caller typed is never spoken: there is no recording of it.

**An answered call that nobody serves** (`Outbound.Adopt` in `outbound.go`):

- A call can lose its process: the leader ends, or somebody picks up while the event stream is down. The person then heard nothing, their keys did nothing, and the coordinator's only line stayed in use. This replaces what ADR-0068 says of a key pressed after a change of leader.
- Each time the leader connects, it asks Asterisk for the answered outbound calls. It holds their lines before it places any call, until each is served and has ended, and then serves those that it does not know, beside its other work: ten found calls and a slow database do not hold up a new ring. Such a call begins again from its message, because it is not known what the person has heard. One call is served by one worker, also when Asterisk's list and the call's own event come together.
- A call that is found asks the database first whether its escalation, referral or desk message is acknowledged. If so, it says that, and ends. The key may have been stored just before the leader ended, or a coordinator pressed it on the other tier's phone. If the database does not answer this question within 1 second, the call begins again: hearing it twice is the smaller harm.
- A health-centre or desk call cannot say anything without the incident. If the database does not give it within 3 seconds, the call is hung up, whether it is new or was found. The person hears a few seconds of silence and then the end of the call. A referral that nobody accepted goes on as if nobody had answered. A coordinator call goes on with the reference and the reasons, which it carries itself.
- If Asterisk does not list its calls, a coordinator may be on the line about another incident. The line is then not rung for 15 seconds, while Sauti asks again. After that it is rung: being rung during a call is a smaller harm than not hearing of an emergency.
- An acknowledgement ends the rings about what the call announced, and no others (migration 0053). A newer escalation that rings already keeps its count, so the backup line is rung when it should be. For a ring from before the migration, the database does not know for certain what it announced. An escalation of the last minute before that ring counts as not announced: at worst, the line rings once too often.
- A ring that Asterisk refuses to place counts as a ring, as before: the next one comes after 2 minutes, also if somebody acknowledges an older call about the same incident meanwhile.
- The old leader leaves its calls alone once its term has ended. It hangs up only a call whose answer is stored, or whose incident Sauti has ended. It learns that it has lost its place at its next check of the lock, which comes every 5 seconds and takes 5 seconds at most. Until then its timers still run, so a call that reaches the end of its silence in that time is ended, although the next leader may already serve it. Calls to the 912 desk follow the same rule. They ended with the term before, and that could end one that the next leader served already.
- A responder and a health centre are called once. If the term ends just after such a call was claimed, the old leader still places it, and the next one hears the answer.

**Alert calls** (`alerts.go`, migration 0053):

- When a responder answers, Sauti first reads what became of the alert. A call about a declined, accepted, taken or cancelled alert says that, and ends.
- `op.accept_alert` leaves a decline as it is, with its reason. This is true on the code too. Nor does it take an acceptance after a stand-down: the responder is needed nearer. Both the call and key 1 read one rule, `op.alert_settled`, so they cannot disagree.
- Key 2 on an alert that has its answer already says what is true now. A responder who has accepted by code hears that they are assigned, or that they are no longer needed if the incident has ended since.
- Each prompt has 3 seconds of its own to start. A slow database read no longer uses them up.
- An alert that only lapsed can still be accepted while its role is open (F-26, migration 0041).
- `op.alert_attempts.answered_at` holds the time at which Sauti first knew of the answer. Empty means that Sauti knows of none: somebody may have picked up and hung up while the event stream was down, or something held the row for half a second while the person was on the line. For a call found by the next leader, it is the time it was found. Sauti does not ring again because of it.

**The toll-free line** (`controller.go`):

- After 15 seconds of silence, digits that form a phone number are submitted. Other digits are cleared, and the question is asked again.
- `*` clears the digits and says the question again.
- A report that several sessions share keeps the number it came from. The caller is not asked.

**The masked bridge** (`bridge.go`):

- The caller hears a ringing tone from the answer on, while the number is looked up. The tone stops before the caller joins the bridge, because Asterisk does one thing at a time on a channel, and the tone has no end. If Asterisk does not stop the tone, a coordinator takes the call, and the tone is stopped then. The tone is also stopped if Asterisk's answer to its start was lost.
- A leader that ends stops the tone of a caller it was looking up. The next leader stops both tones that such a caller may hear, by name, before it hands them over. A release from before this decision knows only the ringing tone. So a process that is killed within the 3 seconds of a look-up, and followed by such a release, leaves its caller with the tone until they hang up. A clean stop does not.
- A caller hears the language of their own report. A responder hears the configured language.
- A number with nothing to connect hears every language, one after the other. All such numbers hear the same prompts and have the same keys, so the bridge does not tell who has reported, or in which language. This does not cover a look-up that fails, or how long it takes.

**Two smaller faults:** a spoken reference has a pause of one second between its groups (F-39), with Asterisk's own `silence/1`. A gazetteer whose landmark menu skips a number is refused (F-40).

### What still waits

| What | Waits for |
|---|---|
| A responder whose certificate has expired hears "no longer needed" when they press 1 on an alert call. That is false (F-31) | a recording, and the words approved |
| "Not saved, press 1 again" after a database error (F-28). The message is only said again | a recording |
| Telling a caller to press `#` after a number (F-38) | the voice script |
| The reference said twice in the closing message to a caller (F-39) | the voice script, with words between the two |
| Alert, coordinator and health-centre calls in the listener's own language (ADR-0029 rule 5) | the language of each responder, coordinator and health centre: Sauti does not hold it |
| A second ring of an alert that nobody answered (F-30) | the Principal Investigator |
| `*` as a second key for "say it again" on an alert call (ADR-0029 rule 1) | a later change: no recording says it |

## Considered Options

* **Build what the listed recordings can say** (chosen).
* **Wait for all recordings, and change the calls once.** Rejected: a coordinator who hears silence, or cannot tell red from green, costs time in every emergency until then.
* **Shorten `SAUTI_OUTBOUND_NO_INPUT` to 10 seconds, and hang up without saying the message again.** Rejected: a person woken at night misses the first words.
* **Tell the responder nothing about a late call, and only refuse key 1.** Rejected: they hear an emergency that is over, and learn to ignore Sauti's calls.
* **Choose the bridge's language for a number with nothing to connect from its last report.** Rejected: a different language would show that this number has reported.

## Consequences

* Good: a silent call gives the coordinator line back after about three hearings and 30 seconds of waiting, not after 2 minutes of silence.
* Good: a change of leader no longer costs a health centre its only call.
* Neutral: a person who had already pressed 1 when the leader changed may hear the message again. Pressing 1 again changes nothing.
* Bad: a call that still rings when the leader changes is not known to the next one, which looks for answered calls only. The coordinator line may then be rung about another incident at the same time.
* Bad: a release from before this decision does not serve 912 desk calls that it finds, and does not end them. Before going back to one, with the desk in use, end them by hand ([voice-alerts-failing.md](../runbooks/voice-alerts-failing.md)).
* Neutral: while no process can lead, because the database is down, an answered call stays silent until one can.
* Good: people can see how often a voice alert reaches a person (the query is in [voice-alerts-failing.md](../runbooks/voice-alerts-failing.md)).
* Bad: a coordinator call is longer: at most four more recordings and two pauses. Key 1 cuts it at any time.
* Bad: a number with nothing to connect hears a longer message, in two languages.
* Neutral: `silence/1` comes with Asterisk's core sounds, not with Sauti's recordings. A call that says a reference may end there without them, so production does not start if the file is missing.

Not tested here: a call on a real telephone line, and the recordings themselves.

## Confirmation

- Coordinator and health-centre calls: `internal/platform/ivr/menu_test.go::TestAMenuIsHeardAgainThenTheCallEnds`, `::TestASilentCallFreesTheCoordinatorLine`, `::TestARefusedAcknowledgementBringsTheMenuBack`, `::TestALostEndOfAMenuStillEndsTheCall`, `::TestALongMessageIsNotCutOff`, `::TestACallAboutAnIncidentThatIsOverEnds`, `::TestACallThatIsGoneFreesItsLine`; `internal/platform/ivr/outbound_test.go::TestACoordinatorCallSaysTheColourTheCategoryAndThePlace`, `::TestACoordinatorCallDoesNotWaitForItsFacts`, `::TestAForwardingCallSaysWhereThePatientIs`.
- Calls that nobody serves: `internal/platform/ivr/adopt_test.go::TestAnAnsweredCallIsServedByTheNextLeader`, `::TestALeaderServesTheCallsItLeftBehind`, `::TestOnlyAnsweredOutboundCallsAreServed`, `::TestAnAnsweredCallIsNotHungUpBecauseTheTermEnded`, `::TestTheNextLeaderKnowsBothTiersOfAnEscalation`, `::TestFoundCallsWaitForTheNextLookWhenTheStreamDrops`; `internal/platform/ivr/emsdesk_test.go::TestAFoundDeskCallIsNotEndedByTheNextRing`; `internal/platform/ivr/menu_test.go::TestAnOldLeaderLeavesItsCallsToTheNext`; `internal/platform/ivr/alerts_test.go::TestAClaimedCallIsPlacedWhenTheTermEnds`; `cmd/ivr-controller/main_test.go::TestANewTermServesTheAnsweredCallsLeftBehind`.
- Alert calls: `internal/platform/ivr/alerts_test.go::TestASlowDatabaseDoesNotCutTheWordsOfAnAlertCall`, `::TestDecliningAfterAnAcceptanceSaysItIsAccepted`, `::TestAnAlertThatHasItsAnswerIsNotSaidAsLive`, `::TestAcceptingAfterADeclineSaysItIsDeclined`, `::TestAnAnsweredAlertCallIsRecorded`; `internal/platform/pg/opstore/voice_integration_test.go::TestAnAnsweredVoiceCallKnowsTheAnswerItsAlertHas`, `::TestADeclinedAlertCannotBeAccepted`, `::TestAnAnsweredVoiceAlertIsRecordedOnce`; `internal/respond/ussd_test.go::TestAcceptFromTheMenu`.
- The toll-free line: `internal/platform/ivr/controller_test.go::TestACallbackNumberIsKeptOnSilence`, `::TestAnUnfinishedCallbackNumberIsAskedAgain`, `::TestStarClearsTheCallbackNumber`, `::TestTooManyCallbackDigitsStillReachTheNextStep`, `::TestTheClosingMessageSaysTheReferenceInGroups`; `tests/e2e/m1_ivr_test.go::TestALugandaCallIsLugandaToTheEnd`.
- The bridge: `internal/platform/ivr/lost_calls_test.go::TestATonePlayingOnStillEndsAtACoordinator`, `::TestAToneWhoseAnswerWasLostIsStopped`, `::TestACallerLeftDuringTheLookUpIsReallyHandedOver`; `internal/platform/ivr/bridge_test.go::TestABridgeCallRingsWhileTheNumberIsLookedUp`, `::TestTheBridgeSpeaksTheCallersLanguage`, `::TestBridgeOpenIncidentIsIndistinguishableFromAnUnknownNumber`; `internal/platform/pg/opstore/bridge_integration_test.go::TestBridgeCallerOfAMergedReport`.
- The gazetteer: `internal/location/gazetteer_test.go::TestParseFileRejectsInvalidGazetteers`.
