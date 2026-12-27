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

var errLater = errors.New("503")

// fakePartner answers with what fail says for a message, and keeps the rest.
type fakePartner struct {
	got   []uuid.UUID
	tries int
	fail  func(Message) error
}

func (p *fakePartner) Send(_ context.Context, m Message) error {
	p.tries++
	if p.fail != nil {
		if err := p.fail(m); err != nil {
			return err
		}
	}
	p.got = append(p.got, m.ID)
	return nil
}

// for912 is what 912 reads about one incident.
func for912(t *testing.T) []Message {
	t.Helper()
	return slices.DeleteFunc(build(t, redOnly(t), sampleOf(t, incident.SevRed)), func(m Message) bool { return !incidentScope.sees(m) })
}

// two journals two incidents, with their messages interleaved.
func two(t *testing.T) (j *Journal, a, b []Message) {
	t.Helper()
	a, b = for912(t), for912(t)
	j = &Journal{}
	for i := range a {
		if err := j.Publish(a[i], b[i]); err != nil {
			t.Fatal(err)
		}
	}
	return j, a, b
}

func ids(ms []Message) []uuid.UUID {
	out := make([]uuid.UUID, len(ms))
	for i, m := range ms {
		out[i] = m.ID
	}
	return out
}

func only(got []uuid.UUID, ms []Message) []uuid.UUID {
	return slices.DeleteFunc(slices.Clone(got), func(id uuid.UUID) bool { return !slices.Contains(ids(ms), id) })
}

func delivery(t *testing.T, j *Journal, p *fakePartner) *Delivery {
	return &Delivery{Feed: j, Scope: incidentScope, To: p, Refused: func(m Message, err error) { t.Errorf("refused %s: %v", m.ID, err) }}
}

// The next emergency must reach 912, whatever 912 does with this one.
func TestOneIncidentThatFailsDoesNotHoldUpAnother(t *testing.T) {
	j, a, b := two(t)
	p := &fakePartner{fail: func(m Message) error {
		if m.ID == a[1].ID {
			return errLater
		}
		return nil
	}}
	d := delivery(t, j, p)
	for range 3 {
		if err := d.Round(t.Context()); !errors.Is(err, errLater) {
			t.Fatalf("err = %v", err)
		}
	}
	if !slices.Equal(only(p.got, b), ids(b)) || !slices.Equal(only(p.got, a), ids(a[:1])) {
		t.Fatalf("the other incident got %d of %d, the failing one %d", len(only(p.got, b)), len(b), len(only(p.got, a)))
	}
	if n, since := d.Waiting(); n != len(a)-1 || !since.Equal(a[1].OccurredAt) {
		t.Errorf("%d messages wait since %v", n, since)
	}
	p.fail = nil
	if err := d.Round(t.Context()); err != nil || !slices.Equal(only(p.got, a), ids(a)) {
		t.Fatalf("after the partner recovered: err = %v, %d of %d in order", err, len(only(p.got, a)), len(a))
	}
	if n, _ := d.Waiting(); n != 0 {
		t.Errorf("%d messages still wait", n)
	}
}

func TestALinkThatIsDownLosesNothingAndIsNotFlooded(t *testing.T) {
	j := &Journal{}
	var all [][]Message
	total := 0
	for range 10 {
		ms := for912(t)
		if all, total = append(all, ms), total+len(ms); j.Publish(ms...) != nil {
			t.Fatal("not published")
		}
	}
	p := &fakePartner{fail: func(Message) error { return errLater }}
	d := delivery(t, j, p)
	for range 5 {
		if err := d.Round(t.Context()); err == nil {
			t.Fatal("no error while the link is down")
		}
	}
	if p.tries > 5*linkDown {
		t.Errorf("%d attempts in 5 rounds, want at most %d", p.tries, 5*linkDown)
	}
	p.fail = nil
	if err := d.Round(t.Context()); err != nil || len(p.got) != total {
		t.Fatalf("err = %v, %d of %d delivered", err, len(p.got), total)
	}
	for _, ms := range all {
		if !slices.Equal(only(p.got, ms), ids(ms)) {
			t.Error("the messages of an incident are out of order")
		}
	}
}

func TestARefusedMessageGoesToAPersonAndTheRestGoOn(t *testing.T) {
	j, a, _ := two(t)
	p := &fakePartner{fail: func(m Message) error {
		if m.ID == a[1].ID {
			return ErrRefused
		}
		return nil
	}}
	var refused []uuid.UUID
	d := &Delivery{Feed: j, Scope: incidentScope, To: p, Refused: func(m Message, _ error) { refused = append(refused, m.ID) }}
	if err := d.Round(t.Context()); err != nil || !slices.Equal(refused, []uuid.UUID{a[1].ID}) || len(only(p.got, a)) != len(a)-1 {
		t.Fatalf("err = %v, refused %v, delivered %d of %d", err, refused, len(only(p.got, a)), len(a))
	}
}

// What waits about an incident must not be sent once it is to be erased.
func TestAnErasureReplacesWhatWaits(t *testing.T) {
	j, a, _ := two(t)
	p := &fakePartner{fail: func(m Message) error {
		if m.Reference == a[0].Reference {
			return errLater
		}
		return nil
	}}
	d := delivery(t, j, p)
	_ = d.Round(t.Context())
	e := about(a[0].Reference, ErasureRequested)
	e.Erasure = &Erasure{Reason: "consent_withdrawn"}
	if err := j.Publish(e); err != nil {
		t.Fatal(err)
	}
	_ = d.Round(t.Context())
	p.fail, p.got = nil, nil
	if err := d.Round(t.Context()); err != nil || !slices.Equal(p.got, []uuid.UUID{e.ID}) {
		t.Fatalf("err = %v, sent %d messages, want the erasure only", err, len(p.got))
	}
}

func TestARoundEndsWithItsContext(t *testing.T) {
	j, _, _ := two(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	cancel()
	p := &fakePartner{}
	if err := delivery(t, j, p).Round(ctx); !errors.Is(err, context.Canceled) || p.tries != 0 {
		t.Errorf("err = %v after %d attempts", err, p.tries)
	}
}

// Three incidents that 912 cannot take must not keep a fourth from it.
func TestFailingIncidentsDoNotStarveTheOthers(t *testing.T) {
	j := &Journal{}
	var bad []incident.Reference
	for range linkDown {
		ms := for912(t)
		bad = append(bad, ms[0].Reference)
		if err := j.Publish(ms...); err != nil {
			t.Fatal(err)
		}
	}
	p := &fakePartner{fail: func(m Message) error {
		if slices.Contains(bad, m.Reference) {
			return errLater
		}
		return nil
	}}
	d := delivery(t, j, p)
	for range 3 {
		_ = d.Round(t.Context())
	}
	next := for912(t)
	if err := j.Publish(next...); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_ = d.Round(t.Context())
	}
	if !slices.Equal(p.got, ids(next)) {
		t.Fatalf("the next emergency got %d of %d messages after two rounds", len(p.got), len(next))
	}
}

// An erasure that is already in the feed counts, also when the partner has
// just recovered.
func TestNothingErasedIsSentWhenThePartnerRecovers(t *testing.T) {
	j, a, _ := two(t)
	p := &fakePartner{fail: func(m Message) error {
		if m.Reference == a[0].Reference {
			return errLater
		}
		return nil
	}}
	d := delivery(t, j, p)
	_ = d.Round(t.Context())
	e := about(a[0].Reference, ErasureRequested)
	e.Erasure = &Erasure{Reason: "consent_withdrawn"}
	if err := j.Publish(e); err != nil {
		t.Fatal(err)
	}
	p.fail, p.got = nil, nil
	if err := d.Round(t.Context()); err != nil || !slices.Equal(p.got, []uuid.UUID{e.ID}) {
		t.Fatalf("err = %v, sent %d messages, want the erasure only", err, len(p.got))
	}
}
