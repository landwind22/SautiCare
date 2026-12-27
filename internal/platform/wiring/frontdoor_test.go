package wiring

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/respond"
)

type tool1Stub struct {
	begun bool
	fail  error
}

func (s *tool1Stub) HandleUSSD(ctx context.Context, _ intake.USSDRequest) (intake.Screen, error) {
	if err := ctx.Err(); err != nil {
		return intake.Screen{}, err
	}
	s.begun = true
	return intake.Screen{Text: "questions"}, nil
}

func (s *tool1Stub) Began(context.Context, string, string) (bool, error) { return s.begun, s.fail }

type menuStub struct {
	known bool
	fail  error
	slow  bool // the lookup never ends by itself
}

func (s *menuStub) Recognise(ctx context.Context, _ pii.Phone) (uuid.UUID, bool, error) {
	if s.slow {
		<-ctx.Done()
		return uuid.UUID{}, false, ctx.Err()
	}
	return uuid.UUID{}, s.known && s.fail == nil, s.fail
}

func (s *menuStub) Menu(_ context.Context, _ uuid.UUID, r intake.USSDRequest) (intake.Screen, error) {
	if strings.HasSuffix(r.Text, "4") {
		return intake.Screen{}, respond.ErrReport
	}
	return intake.Screen{Text: "menu"}, nil
}

// One code for everyone (ADR-0067): who is calling, and whether the session
// already answers the questions, decide each callback. down marks the
// callbacks whose lookup fails; want "" is an error, which the adapter
// answers with the voice line.
func TestFrontDoor(t *testing.T) {
	type step struct {
		text string
		down bool
		want string
	}
	for name, tc := range map[string]struct {
		responder bool
		steps     []step
	}{
		"a caller goes straight to the questions": {false, []step{{"", false, "questions"}, {"1", false, "questions"}, {"1*4", false, "questions"}}},
		"a responder gets the menu":               {true, []step{{"", false, "menu"}, {"3", false, "menu"}}},
		"a responder reports, and every later key answers a question": {true, []step{
			{"", false, "menu"}, {"4", false, "questions"}, {"4*1", false, "questions"}, {"4*1*3", false, "questions"}}},
		"a failed lookup never blocks a report": {false, []step{{"", true, "questions"}, {"1", true, "questions"}, {"1*2", false, "questions"}}},
		"a responder looked up late stays with the questions": {true, []step{
			{"", true, "questions"}, {"1", false, "questions"}, {"1*2", false, "questions"}}},
		"a failed lookup inside the menu opens no report": {true, []step{{"", false, "menu"}, {"3", true, ""}}},
	} {
		tool1, menu := &tool1Stub{}, &menuStub{known: tc.responder}
		d := FrontDoor{Report: tool1, Responder: menu, Log: slog.New(slog.DiscardHandler)}
		for _, s := range tc.steps {
			menu.fail = nil
			if s.down {
				menu.fail = errors.New("store down")
			}
			sc, err := d.HandleUSSD(t.Context(), intake.USSDRequest{Provider: "at", SessionID: "S", Text: s.text})
			if sc.Text != s.want || (err != nil) != (s.want == "") {
				t.Errorf("%s: %q answered %q, %v; want %q", name, s.text, sc.Text, err, s.want)
			}
		}
	}
}

// If Sauti cannot tell whether a responder's session already answers the
// questions, it shows no menu: "1" might be taken as "1 Accept".
func TestFrontDoorShowsNoMenuWhenTheSessionIsUnknown(t *testing.T) {
	d := FrontDoor{Report: &tool1Stub{fail: errors.New("store down")}, Responder: &menuStub{known: true}, Log: slog.New(slog.DiscardHandler)}
	if sc, err := d.HandleUSSD(t.Context(), intake.USSDRequest{Provider: "at", SessionID: "S", Text: "1"}); err == nil || sc.Text != "" {
		t.Fatalf("answered %q, %v", sc.Text, err)
	}
}

// A lookup that hangs leaves Tool 1 over half of the callback's 800 ms.
func TestASlowLookupLeavesTimeForTheQuestions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
		defer cancel()
		d := FrontDoor{Report: &tool1Stub{}, Responder: &menuStub{slow: true}, Log: slog.New(slog.DiscardHandler)}
		began := time.Now()
		sc, err := d.HandleUSSD(ctx, intake.USSDRequest{Provider: "at", SessionID: "S"})
		if took := time.Since(began); err != nil || sc.Text != "questions" || took > 400*time.Millisecond {
			t.Fatalf("after %v: %q, %v", took, sc.Text, err)
		}
	})
}
