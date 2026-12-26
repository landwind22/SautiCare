package emslink

import (
	"context"
	"errors"
	"slices"
	"testing"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
)

var incidentTypes = []Type{IncidentCreated, IncidentUpdated}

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
	cursor, err := Deliver(t.Context(), j, incidentTypes, p, "", none)
	if err == nil || len(p.got) != 2 {
		t.Fatalf("err = %v after %d messages, want a failure after 2", err, len(p.got))
	}
	if _, err := Deliver(t.Context(), j, incidentTypes, p, cursor, none); err != nil {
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
	if _, err := Deliver(t.Context(), j, incidentTypes, p, "", func(m Message, _ error) { refused = append(refused, m.ID) }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(refused, want[1:2]) || len(p.got) != len(want)-1 {
		t.Fatalf("refused %v and delivered %d of %d", refused, len(p.got), len(want))
	}
}

func TestTheFeedRefusesACursorItDidNotGive(t *testing.T) {
	j, _ := filled(t)
	for _, c := range []string{"-1", "999", "abc", "+1", "01"} {
		if _, err := j.After(t.Context(), incidentTypes, c, 10); !errors.Is(err, ErrCursor) {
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
	if _, err := j.Record(t.Context(), "ems-912", incidentTypes, m); !errors.Is(err, ErrUnknownReference) {
		t.Fatalf("an incident that was never shared: err = %v", err)
	}
	m.Reference = j.out[0].Reference
	if _, err := j.Record(t.Context(), "facility", []Type{HandoverRecorded}, m); !errors.Is(err, ErrUnknownReference) {
		t.Fatalf("an incident that another partner reads: err = %v", err)
	}
	for i, want := range []bool{true, false} {
		if got, err := j.Record(t.Context(), "ems-912", incidentTypes, m); err != nil || got != want {
			t.Fatalf("attempt %d: recorded %v, err %v", i+1, got, err)
		}
	}
	changed := m
	changed.Acknowledgement = &Acknowledgement{PartnerIncidentID: "TEST-0002"}
	if _, err := j.Record(t.Context(), "ems-912", incidentTypes, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("the same ID with other content: err = %v", err)
	}
	if n := len(j.Received()); n != 1 {
		t.Fatalf("%d messages recorded, want 1", n)
	}
}
