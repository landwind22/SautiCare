package emslink

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
)

var incidentScope = Scope{Types: []Type{IncidentCreated, IncidentUpdated, AmbulanceRequested, ErasureRequested}}

type fakePartner struct {
	got  []uuid.UUID
	fail map[int]error // by the number of the attempt
	n    int
}

func (p *fakePartner) Send(_ context.Context, m Message) error {
	p.n++
	if err := p.fail[p.n]; err != nil {
		return err
	}
	p.got = append(p.got, m.ID)
	return nil
}

func filled(t *testing.T) (*Journal, []uuid.UUID) {
	t.Helper()
	j := &Journal{}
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

func TestDeliverResumesInOrderAfterAFailure(t *testing.T) {
	j, want := filled(t)
	p := &fakePartner{fail: map[int]error{3: errors.New("connection reset")}}
	none := func(m Message, err error) { t.Errorf("refused %s: %v", m.ID, err) }
	cursor, err := Deliver(t.Context(), j, incidentScope, p, "", none)
	if err == nil || len(p.got) != 2 {
		t.Fatalf("err = %v after %d messages, want a failure after 2", err, len(p.got))
	}
	if _, err := Deliver(t.Context(), j, incidentScope, p, cursor, none); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.got, want) {
		t.Fatalf("delivered %v, want %v", p.got, want)
	}
}

func TestARefusedMessageIsReportedAndDoesNotHoldUpTheRest(t *testing.T) {
	j, want := filled(t)
	p := &fakePartner{fail: map[int]error{2: ErrRefused}}
	var refused []uuid.UUID
	if _, err := Deliver(t.Context(), j, incidentScope, p, "", func(m Message, _ error) { refused = append(refused, m.ID) }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(refused, want[1:2]) || len(p.got) != len(want)-1 {
		t.Fatalf("refused %v and delivered %d of %d", refused, len(p.got), len(want))
	}
}

func TestTheFeedRefusesACursorItDidNotGive(t *testing.T) {
	j, _ := filled(t)
	other, _ := filled(t)
	page, err := other.After(t.Context(), incidentScope, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"-1", "999", "abc", "+1", "01", "1", page.Next} {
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
	for i, want := range []bool{true, false} {
		if got, err := j.Record(t.Context(), "ems-912", incidentScope, m); err != nil || got != want {
			t.Fatalf("attempt %d: recorded %v, err %v", i+1, got, err)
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
}

func about(ref incident.Reference, typ Type) Message {
	return Message{ID: uuid.NewV7(), SchemaVersion: SchemaVersion, Type: typ, Reference: ref, OccurredAt: time.Now()}
}

// Two facilities, one incident each: neither may see or answer for the other.
func TestAFacilityHasOnlyItsOwnHandovers(t *testing.T) {
	const a, b = "hc_a", "hc_b"
	refA, refB := incident.Reference(exampleRef), incident.Reference("0000000000")
	j := &Journal{}
	for ref, facility := range map[incident.Reference]string{refA: a, refB: b} {
		h, e := about(ref, HandoverRecorded), about(ref, ErasureRequested)
		h.Handover = &Handover{FacilityID: facility, Severity: incident.SevRed, Category: "trauma", AgeBand: "unknown"}
		e.Erasure = &Erasure{Reason: "withdrawal"}
		if err := j.Publish(h, e); err != nil {
			t.Fatal(err)
		}
	}
	scope := func(facilities ...string) Scope {
		return Scope{Types: []Type{HandoverRecorded, ErasureRequested}, Facilities: facilities}
	}
	for want, s := range map[int]Scope{0: scope(), 2: scope(a), 4: scope(a, b)} {
		page, err := j.After(t.Context(), s, "", 10)
		if err != nil || len(page.Messages) != want {
			t.Errorf("facilities %v read %d messages, want %d (%v)", s.Facilities, len(page.Messages), want, err)
		}
		for _, m := range page.Messages {
			if want == 2 && m.Reference != refA {
				t.Errorf("facility %s learnt of the incident of another", a)
			}
		}
	}
	confirm := func(s Scope, ref incident.Reference, facility string) error {
		m := about(ref, HandoverConfirmed)
		m.Confirmation = &Confirmation{FacilityID: facility}
		_, err := j.Record(t.Context(), "one", s, m)
		return err
	}
	if err := confirm(scope(a), refA, a); err != nil {
		t.Errorf("its own handover: %v", err)
	}
	for name, err := range map[string]error{"another's handover": confirm(scope(a), refB, b), "its own handover for another": confirm(scope(a), refA, b),
		"another's incident as its own": confirm(scope(a), refB, a), "a system for both, with the wrong facility": confirm(scope(a, b), refA, b)} {
		if !errors.Is(err, ErrUnknownReference) {
			t.Errorf("%s: err = %v, want ErrUnknownReference", name, err)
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
