package emslink

import (
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
)

var incidentScope = EMS912().Reads

func filled(t *testing.T) (*Journal, []uuid.UUID) {
	t.Helper()
	j := &Journal{Now: func() time.Time { return begin.Add(time.Hour) }}
	ms := build(t, redOnly(t), sampleOf(t, incident.SevRed))
	if err := j.Publish(append(ms, ms...)...); err != nil {
		t.Fatal(err)
	}
	var ids []uuid.UUID
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	return j, ids
}

func TestTheFeedRefusesACursorItDidNotGive(t *testing.T) {
	j, _ := filled(t)
	other, _ := filled(t)
	page, err := other.After(t.Context(), incidentScope, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"-1", "1", "abc", strings.Repeat("0", 32), page.Next, page.Next + "00"} {
		if _, err := j.After(t.Context(), incidentScope, c, 10); !errors.Is(err, ErrCursor) {
			t.Errorf("cursor %q: err = %v", c, err)
		}
	}
}

func TestRecordIsIdempotentAndRefusesAReusedID(t *testing.T) {
	j, _ := filled(t)
	m, err := Decode(ack(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Record(t.Context(), "ems-912", incidentScope, m); !errors.Is(err, ErrUnknownReference) {
		t.Fatalf("an incident that was never shared: err = %v", err)
	}
	m.Reference = j.out[0].Reference
	if _, err := j.Record(t.Context(), "facility", Scope{Types: []Type{HandoverRecorded}}, m); !errors.Is(err, ErrUnknownReference) {
		t.Fatalf("an incident that another partner reads: err = %v", err)
	}
	for i, duplicate := range []bool{false, true} {
		if got, err := j.Record(t.Context(), "ems-912", incidentScope, m); err != nil || got.Duplicate != duplicate {
			t.Fatalf("attempt %d: %+v, err %v", i+1, got, err)
		}
	}
	changed := m
	changed.Acknowledgement = &Acknowledgement{PartnerIncidentID: "TEST-0002"}
	if _, err := j.Record(t.Context(), "ems-912", incidentScope, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("the same ID with other content: err = %v", err)
	}
	if n := len(j.Received()); n != 1 {
		t.Fatalf("%d messages recorded, want 1", n)
	}
	// Two partners choose their IDs without knowing of each other.
	if got, err := j.Record(t.Context(), "another", incidentScope, changed); err != nil || got.Duplicate {
		t.Fatalf("the same ID from another partner: %+v, err %v", got, err)
	}
}

func about(ref incident.Reference, typ Type) Message {
	return Message{ID: uuid.NewV7(), SchemaVersion: SchemaVersion, Type: typ, Reference: ref, OccurredAt: begin.Add(50 * time.Minute)}
}

// Two facilities, one incident each: neither may see or answer for the other.
func TestAFacilityHasOnlyItsOwnHandovers(t *testing.T) {
	const a, b = "hc_a", "hc_b"
	refA, refB := incident.Reference(exampleRef), incident.Reference("0000000000")
	j := &Journal{Now: func() time.Time { return begin.Add(time.Hour) }}
	var erasures []Message
	record := map[incident.Reference]uuid.UUID{}
	for ref, facility := range map[incident.Reference]string{refA: a, refB: b} {
		h, e := about(ref, HandoverRecorded), about(ref, ErasureRequested)
		h.Handover = &Handover{FacilityID: facility, Severity: incident.SevRed, Category: "trauma", AgeBand: "unknown"}
		e.Erasure = &Erasure{Reason: "consent_withdrawn"}
		erasures = append(erasures, e)
		record[ref] = h.ID
		if err := j.Publish(h); err != nil {
			t.Fatal(err)
		}
	}
	scope := func(facilities ...string) Scope {
		return Scope{Types: []Type{HandoverRecorded, HandoverWithdrawn, ErasureRequested}, Facilities: facilities}
	}
	for want, s := range map[int]Scope{0: scope(), 1: scope(a), 2: scope(a, b)} {
		page, err := j.After(t.Context(), s, "", 10)
		if err != nil || len(page.Messages) != want {
			t.Errorf("facilities %v read %d messages, want %d (%v)", s.Facilities, len(page.Messages), want, err)
		}
		for _, m := range page.Messages {
			if want == 1 && m.Reference != refA {
				t.Errorf("facility %s learnt of the incident of another", a)
			}
		}
	}
	confirmation := func(ref incident.Reference, facility string) Message {
		m := about(ref, HandoverConfirmed)
		m.Confirmation = &Confirmation{HandoverID: record[ref], FacilityID: facility}
		return m
	}
	confirm := func(s Scope, ref incident.Reference, facility string) error {
		_, err := j.Record(t.Context(), "one", s, confirmation(ref, facility))
		return err
	}
	first := confirmation(refA, a)
	if _, err := j.Record(t.Context(), "one", scope(a), first); err != nil {
		t.Errorf("its own handover: %v", err)
	}
	for name, err := range map[string]error{"another's handover": confirm(scope(a), refB, b), "its own handover for another": confirm(scope(a), refA, b),
		"another's incident as its own": confirm(scope(a), refB, a), "a system for both, with the wrong facility": confirm(scope(a, b), refA, b)} {
		if !errors.Is(err, ErrUnknownReference) {
			t.Errorf("%s: err = %v, want ErrUnknownReference", name, err)
		}
	}
	back := about(refA, HandoverWithdrawn)
	back.NoHandover = &NoHandover{FacilityID: a}
	if err := errors.Join(j.Publish(back), confirm(scope(a), refA, a)); !errors.Is(err, ErrHandoverWithdrawn) {
		t.Errorf("confirming a handover that was withdrawn: err = %v", err)
	}
	// The facility never heard that its answer had arrived, and asks again.
	if got, err := j.Record(t.Context(), "one", scope(a), first); err != nil || !got.Duplicate {
		t.Errorf("repeating what was recorded before the withdrawal: %+v, err = %v", got, err)
	}
	// A new record for the same facility does not bring the old one back.
	again := about(refA, HandoverRecorded)
	again.Handover = &Handover{FacilityID: a, Severity: incident.SevRed, Category: "trauma", AgeBand: "unknown"}
	if err := errors.Join(j.Publish(again), confirm(scope(a), refA, a)); !errors.Is(err, ErrHandoverWithdrawn) {
		t.Errorf("confirming the old record after a new one: err = %v", err)
	}
	record[refA] = again.ID
	if err := confirm(scope(a), refA, a); err != nil {
		t.Errorf("confirming the new record: %v", err)
	}
	gone := about(refB, HandoverWithdrawn)
	gone.NoHandover = &NoHandover{FacilityID: b}
	if err := j.Publish(append(erasures, gone)...); err != nil {
		t.Fatal(err)
	}
	page, err := j.After(t.Context(), scope(a), "", 10)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Reference != refA || page.Messages[0].Type != ErasureRequested {
		t.Errorf("after both erasures, facility %s reads %+v (%v), want its own erasure only", a, page.Messages, err)
	}
	if err := confirm(scope(a), refA, a); !errors.Is(err, ErrUnknownReference) {
		t.Errorf("an answer about an erased incident: err = %v", err)
	}
}

// A desk must not learn too late that Sauti has taken a request back.
func TestTheReceiptSaysWhetherARequestStillStands(t *testing.T) {
	j, _ := filled(t)
	ref := j.out[0].Reference
	asked, back := about(ref, AmbulanceRequested), about(ref, AmbulanceWithdrawn)
	asked.AmbulanceRequest = &AmbulanceRequest{RequestID: uuid.NewV7(), ReasonCode: PendingReasons[0], Location: j.out[0].Incident.Location}
	back.Withdrawal = &Withdrawal{RequestID: asked.AmbulanceRequest.RequestID}
	send := func() string {
		m := about(ref, AmbulanceReported)
		m.Ambulance = &Ambulance{Status: "accepted", RequestID: &asked.AmbulanceRequest.RequestID}
		r, err := j.Record(t.Context(), "ems-912", incidentScope, m)
		if err != nil {
			t.Fatal(err)
		}
		return r.Request
	}
	if err := j.Publish(asked); err != nil {
		t.Fatal(err)
	}
	if got := send(); got != RequestOpen {
		t.Errorf("request is %q, want open", got)
	}
	if err := j.Publish(back); err != nil {
		t.Fatal(err)
	}
	if got := send(); got != RequestWithdrawn {
		t.Errorf("request is %q after its withdrawal", got)
	}
}

func TestTimesAreInUTCAndNotInTheFuture(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.FixedZone("EAT", 3*3600))
	j := &Journal{Now: func() time.Time { return now }}
	first := build(t, redOnly(t), sampleOf(t, incident.SevRed))[0]
	local := first
	local.OccurredAt = first.OccurredAt.In(now.Location())
	if err := j.Publish(local); err != nil {
		t.Fatal(err)
	}
	page, err := j.After(t.Context(), incidentScope, "", 1)
	if err != nil || page.Messages[0].OccurredAt.Location() != time.UTC || page.AsOf.Location() != time.UTC || !page.AsOf.Equal(now) {
		t.Errorf("published at %v, as of %v (%v)", page.Messages[0].OccurredAt, page.AsOf, err)
	}
	for ahead, want := range map[time.Duration]error{time.Minute: nil, 3 * time.Minute: ErrInvalid, -31 * 24 * time.Hour: ErrInvalid} {
		m := about(first.Reference, AmbulanceReported)
		m.OccurredAt = now.Add(ahead)
		m.Ambulance = &Ambulance{Status: "on_scene", Unit: "A-1"}
		if _, err := j.Record(t.Context(), "ems-912", incidentScope, m); !errors.Is(err, want) {
			t.Errorf("a time %v ahead: err = %v, want %v", ahead, err, want)
		}
	}
}

func TestAnAnswerNamesARequestOfThatIncident(t *testing.T) {
	j, _ := filled(t)
	ref := j.out[0].Reference
	asked := about(ref, AmbulanceRequested)
	asked.AmbulanceRequest = &AmbulanceRequest{RequestID: uuid.NewV7(), ReasonCode: PendingReasons[0], Location: j.out[0].Incident.Location}
	if err := j.Publish(asked); err != nil {
		t.Fatal(err)
	}
	other := uuid.NewV7()
	for id, want := range map[*uuid.UUID]error{&asked.AmbulanceRequest.RequestID: nil, &other: ErrUnknownReference} {
		m := about(ref, AmbulanceReported)
		m.Ambulance = &Ambulance{Status: "declined", RequestID: id}
		if _, err := j.Record(t.Context(), "ems-912", incidentScope, m); !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
	}
}

func TestPublishRefusesOtherContentUnderAKnownID(t *testing.T) {
	j, _ := filled(t)
	m := j.out[0]
	changed := *m.Incident
	changed.Severity = incident.SevYellow
	m.Incident = &changed
	if err := j.Publish(m); !errors.Is(err, ErrConflict) {
		t.Errorf("err = %v, want ErrConflict", err)
	}
}

// Nothing about an erased incident may stay in the journal or come back.
func TestAnErasureRemovesWhatTheJournalHeld(t *testing.T) {
	j, _ := filled(t)
	ref := j.out[0].Reference
	seen := about(ref, IncidentAcknowledged)
	seen.Acknowledgement = &Acknowledgement{}
	if _, err := j.Record(t.Context(), "ems-912", incidentScope, seen); err != nil {
		t.Fatal(err)
	}
	e, late := about(ref, ErasureRequested), j.out[0]
	e.Erasure, late.ID = &Erasure{Reason: "retention_end"}, uuid.NewV7()
	if err := j.Publish(e, late); err != nil {
		t.Fatal(err)
	}
	page, err := j.After(t.Context(), incidentScope, "", 100)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].ID != e.ID || len(j.Received()) != 0 {
		t.Errorf("after the erasure a partner reads %d messages and %d answers are kept (%v)", len(page.Messages), len(j.Received()), err)
	}
	for _, m := range j.out {
		if m.Incident != nil {
			t.Fatal("the journal still holds a record of the incident")
		}
	}
}
