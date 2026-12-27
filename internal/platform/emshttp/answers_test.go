package emshttp

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
)

func TestAnswersAreReadOnlyFromThisComputer(t *testing.T) {
	for address, ok := range map[string]bool{
		"http://127.0.0.1:7872/answers": true, "http://[::1]:7872/answers": true,
		"http://10.0.0.5:7872/answers": false, "http://localhost:7872/answers": false, "http://example.org/answers": false,
		"https://127.0.0.1:7872/answers": false, "http://a:b@127.0.0.1:7872/answers": false, "http://127.0.0.1/answers?x=1": false,
		"127.0.0.1:7872": false, "": false,
	} {
		if _, err := NewAnswersReader(address); (err == nil) != ok {
			t.Errorf("%q: err = %v", address, err)
		} else if err != nil && address != "" && strings.Contains(err.Error(), address) {
			t.Errorf("the error repeats the address: %v", err)
		}
	}
}

// testRef has a valid check digit.
var testRef = func() incident.Reference {
	ref, err := incident.NewReference(rand.Reader)
	if err != nil {
		panic(err)
	}
	return ref
}()

func answersOf(number string) Answers {
	at := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
	m := emslink.Message{ID: uuid.NewV7(), SchemaVersion: emslink.SchemaVersion, Type: emslink.IncidentAcknowledged, Reference: testRef,
		OccurredAt: at, Acknowledgement: &emslink.Acknowledgement{PartnerIncidentID: number}}
	return Answers{KeptSince: at, FeedReadAt: at, Incidents: []emslink.Thread{{Reference: m.Reference, Answers: []emslink.Message{m}}}}
}

// serveAnswers is ems-link's address with an answer that a test can change.
func serveAnswers(t *testing.T) (r *AnswersReader, body *atomic.Pointer[string], asked *atomic.Int32) {
	t.Helper()
	body, asked = &atomic.Pointer[string]{}, &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		if b := body.Load(); b != nil {
			_, _ = w.Write([]byte(*b))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	r, err := NewAnswersReader(srv.URL + "/answers")
	if err != nil {
		t.Fatal(err)
	}
	return r, body, asked
}

func text(t *testing.T, v any) *string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	return &s
}

// again lets the next call ask ems-link, as if answersFor had passed.
func (a *AnswersReader) again() { a.tried = time.Time{} }

func TestALostLinkKeepsTheLastAnswersAndSaysSo(t *testing.T) {
	r, body, asked := serveAnswers(t)
	ctx := context.Background()
	if _, readAt, err := r.Answers(ctx); err == nil || !readAt.IsZero() {
		t.Errorf("never read: %v, %v", readAt, err)
	}
	r.again()
	body.Store(text(t, answersOf("TEST-7")))
	got, first, err := r.Answers(ctx)
	if err != nil || first.IsZero() || got.Incidents[0].Answers[0].Acknowledgement.PartnerIncidentID != "TEST-7" {
		t.Fatalf("%+v, %v, %v", got, first, err)
	}
	if _, _, err := r.Answers(ctx); err != nil || asked.Load() != 2 {
		t.Errorf("asked %d times, want one reading for every console that asks at once (%v)", asked.Load(), err)
	}
	invalid := answersOf("256772111222") // a telephone number
	for name, b := range map[string]*string{
		"an error": nil, "no JSON": text(t, "x"), "another program": text(t, map[string]any{}), "a message that breaks the contract": text(t, invalid),
	} {
		r.again()
		body.Store(b)
		got, readAt, err := r.Answers(ctx)
		if err == nil || !readAt.Equal(first) || len(got.Incidents) != 1 {
			t.Errorf("%s: err = %v, read at %v, want the reading of %v", name, err, readAt, first)
		}
		if err != nil && strings.Contains(err.Error(), "256772111222") {
			t.Errorf("%s: the error repeats the number: %v", name, err)
		}
	}
	r.again()
	body.Store(text(t, answersOf("TEST-8")))
	if got, readAt, err := r.Answers(ctx); err != nil || !readAt.After(first) || got.Incidents[0].Answers[0].Acknowledgement.PartnerIncidentID != "TEST-8" {
		t.Errorf("after it came back: %+v, %v, %v", got, readAt, err)
	}
}

// A console that goes away in the middle must not make the link look lost to others.
func TestAConsoleThatGoesAwaySaysNothingAboutTheLink(t *testing.T) {
	r, body, _ := serveAnswers(t)
	body.Store(text(t, answersOf("TEST-7")))
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := r.Answers(gone); err == nil {
		t.Fatal("a cancelled call was answered")
	}
	if _, _, err := r.Answers(context.Background()); err != nil {
		t.Errorf("the next console sees a lost link: %v", err)
	}
}

func TestContactIsKnownOnlyOnceThePartnerWasAnswered(t *testing.T) {
	now := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
	s := &Server{}
	s.once.Do(func() { s.guard = newGuard(func() time.Time { return now }, nil) })
	s.SetPartners(map[string]emslink.Partner{"a": emslink.EMS912(), "b": emslink.Facility("clinic")})
	desk := emslink.EMS912().ID
	unknown := func(after string) {
		t.Helper()
		if at, ok := s.LastContact(desk); ok {
			t.Errorf("%s: contact at %v", after, at)
		}
	}
	unknown("the start")
	s.guard.enter(desk)
	s.guard.leave(desk, false)
	unknown("a request that failed")
	s.guard.enter("clinic")
	s.guard.leave("clinic", true)
	unknown("an answer to another partner")
	now = now.Add(time.Minute)
	s.guard.enter(desk)
	s.guard.leave(desk, true)
	if at, ok := s.LastContact(desk); !ok || !at.Equal(now) {
		t.Errorf("after an answer: %v, %v", at, ok)
	}
}
