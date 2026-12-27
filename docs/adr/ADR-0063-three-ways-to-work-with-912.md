---
status: accepted
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0003; ADR-0013; ADR-0023; ADR-0029; ADR-0045; ADR-0056; ADR-0062
informed: Principal Investigator, Medical Director, Data Protection Officer
---
# ADR-0063: Three ways to work with 912, built and switched off

## Context and Problem Statement

[ADR-0062](ADR-0062-ems-link-contract-and-sandbox.md) has a draft contract and a sandbox with synthetic data. Nothing in Sauti used them. The owner asked for all three ways of working together to be built before the fields are agreed: tell the 912 desk by telephone (Option A), exchange messages (Option B), and take over the community layer (Option C). How can that be done without a new kind of record, without a decision that belongs to the Ministry, and without risk to dispatch?

## Decision Drivers

* A new table or column needs the DPO first (hard constraint 12).
* 912 decides about ambulances. The clinical team and the Ministry decide when a responder may ask for one.
* Dispatch never waits for another system (hard constraint 14).
* [ADR-0045](ADR-0045-moh-reference-data-and-dispatch-hubs.md) expects regional centres, and not one national number.
* A person moves from one system to another only with their own agreement.

## Considered Options

* **Use the records that Sauti already keeps, and ship every option off.**
* New tables for desk calls, ambulance status and consent. Deferred. They need the DPO's approval, which nobody has given.
* A new event type for each step. Rejected. It changes the append function and the lifecycle in the database, for facts that a flag can hold.
* Wait until all fields are agreed. Rejected by the owner.

## Decision Outcome

Chosen: existing records, and everything off. No table, column or event type is added, and one database function is. **Neither the Ministry of Health nor 912 has agreed to any of this.**

What Sauti records are five codes of the existing `incident.flagged` event: `ems_desk_called`, `ems_desk_seen`, `ems_desk_unanswered`, `ems_ambulance_needed` and `ems_ambulance_not_needed`. They hold no person's data, and each goes to the audit ledger like any other event. The DPO should still be told of them.

**Option A: the desk by telephone.** With `ems_desk_notify`, `ivr-controller` rings the dispatch centre of the ward about each red incident. The number comes from the gazetteer. The recording says the number of the incident, the severity, the category, the ward and the landmark. A person presses 1. Without a confirmation Sauti rings three times, three minutes apart, and then records `ems_desk_unanswered`. A call lasts 90 seconds at most, whatever is pressed, so it is over before the next one. The call is recorded as made before it is placed, and only if the incident has not changed since it was read. So two instances never ring twice, and nobody is rung who has confirmed meanwhile. The desk hears "confirmed" only when the confirmation is stored. Each call has an ID made from the incident and its number. Before Sauti rings again, or records that nobody answered, it asks the exchange whether the earlier call is still open, and ends it. So this holds after a crash or a failed hang-up too. If the exchange does not say, Sauti does neither.

**Option B: messages.** `ems-link serve` fills the contract from the event log, once a second, with the read-only login `op_readonly`. It serves partners that read, and can also send to a partner's own address. After a restart the same messages are there again with the same IDs. `as_of` is the time of the last full read of the store, so a partner sees that a feed has stopped. A state that cannot be sent is passed over, and does not hide the emergency. `withheld` tells 912 that this has happened, because the feed alone would look complete. `serve` has certificates of its own, and the facility system reads only the facilities that the operator names. A certificate of the sandbox opens nothing here.

With `ems_ambulance_request`, a responder who has arrived can ask for an ambulance on the USSD menu, and take it back. The menu offers it only for the severities that 912 hears of, and not after the patient has reached a facility. These are two keys and not a switch, because a network may send the same answer twice. Sauti takes the request back when the patient has arrived at a facility or the incident ends. The facility gets its handover record on arrival, because Sauti does not know the destination earlier.

**Option C: the community layer.** `sautictl responder import` moves registered community users into the registry. The list must say for each person that they agree to the move, and when. One problem stops the whole list. Without `--commit` it only checks. The database checks a number and registers it in one step (`op.register_responder_once`), so two imports at once register it once. Nobody who is moved is alerted before their training, insurance and kit are checked. `sautictl responder readiness` says for each ward whether Sauti has a responder of each role who passes these checks.

**What stays off or is missing.**

* Both flags ship `false`. Their words are placeholders, and the recordings do not exist.
* `ems-link` and the import refuse production.
* What 912 sends stays in memory and can be read only on the computer that runs `ems-link`. After a restart Sauti no longer knows that a unit has brought the patient to a facility, and may take that request back. The contract tells 912 to ignore this. The console shows neither that nor the five codes.
* Consent to the move is checked in the list and is not stored. A field for it needs the DPO.
* Option A has no SMS.

## Consequences

The three options can be shown and tested as they would run, on a development system. Turning one on is a decision of the people named in the [interface reference](../reference/ems-link.md), and a change of gated configuration.

The desk calls use the same trunk as the calls to responders. Before Option A goes live, the trunk needs enough lines for both.

If the 912 centre does not answer, dispatch goes on as before. Somebody must still decide who telephones 912 then.

## Confirmation

On PostgreSQL, with the login roles of the services: `internal/platform/wiring/ems_integration_test.go::TestAResponderOnTheMenuReaches912`, `::TestTheDeskConfirmsByTelephone`, `::TestDeskCallsAreDueUntilSomebodyConfirms`, `::TestTheLastWordAboutAnAmbulanceCounts`; `internal/platform/pg/opstore/responder_integration_test.go::TestANumberMovesOnceHoweverManyTryAtOnce`; `cmd/ems-link/serve_integration_test.go::TestServeSharesARealIncidentBothWays`; `cmd/sautictl/community_integration_test.go::TestCommunityUsersMoveOnceAndOnlyWithTheirConsent`. Without a database: `internal/platform/ivr/emsdesk_test.go::TestADeskThatDoesNotConfirmIsRecordedAfterThreeCalls`, `::TestAConfirmationThatIsNotRecordedIsNotAcknowledged`, `::TestAConfirmationOfAnIncidentThatIsOverEndsTheCall`, `::TestNobodyIsRungWhoHasConfirmedMeanwhile`, `::TestACallEndsBeforeTheNextCanBegin`, `::TestACallThatIsStillOpenIsEndedBeforeAnything`; `internal/platform/emsfeed/feed_test.go::TestAStoreThatFailsLeavesTheTimeOfTheLastRead`, `::TestOneIncidentThatCannotBeReadDoesNotStopTheOthers`; `internal/emslink/build_test.go::TestTheRespondersWordBecomesARequest`, `::TestAStateThatCannotBeSentIsPassedOver`; `internal/respond/ussd_test.go::TestAResponderOnSceneAsksForAnAmbulance`; `internal/responder/community_test.go::TestEveryProblemOfTheListIsNamedWithoutAValue`.
