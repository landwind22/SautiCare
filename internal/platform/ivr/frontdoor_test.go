package ivr

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/responder"
)

func doorController(s *scripted, offers func(context.Context, string, string) (Offer, error)) (*Controller, *fakeARI) {
	a := &fakeARI{}
	return New(a, s, slog.New(slog.DiscardHandler), Options{NoInput: time.Hour, MaxReprompts: 2, Offers: offers}), a
}

func offering(o Offer, err error) func(context.Context, string, string) (Offer, error) {
	return func(context.Context, string, string) (Offer, error) { return o, err }
}

// One number for everyone (ADR-0067). A caller with nothing waiting, or whom
// Sauti cannot look up, hears the emergency questions first.
func TestTheEmergencyQuestionsComeFirst(t *testing.T) {
	for name, f := range map[string]func(context.Context, string, string) (Offer, error){
		"no bridge here":   nil,
		"nothing waiting":  offering(OfferNothing, nil),
		"the lookup fails": offering(OfferConnection, errors.New("store down")),
	} {
		s := &scripted{prompts: prompts()}
		c, a := doorController(s, f)
		send(t, c, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: callerNum})
		if _, snd := a.lastPlay(); a.playCount() != 1 || snd[0] != "sauti/language" || s.phone.E164() != callerNum {
			t.Errorf("%s: played %v for %v", name, a.plays, s.phone)
		}
	}
}

// A lookup that never answers holds the questions back for a second at most.
func TestASlowLookupDoesNotHoldTheQuestionsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scripted{prompts: prompts()}
		c, a := doorController(s, func(ctx context.Context, _, _ string) (Offer, error) {
			<-ctx.Done()
			return OfferNothing, ctx.Err()
		})
		ctx, cancel := context.WithCancel(t.Context())
		c.Handle(ctx, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: callerNum})
		time.Sleep(time.Second)
		synctest.Wait()
		if _, snd := a.lastPlay(); snd[0] != "sauti/language" {
			t.Errorf("after a second: %v", snd)
		}
		cancel()
		c.Wait()
	})
}

// An offer is heard before any report is opened. 1 takes a connection;
// anything else is a report, and the key that chose it answers no question.
// 1 on a waiting alert accepts nothing: a caller ID can be forged.
func TestTheFrontDoorOffers(t *testing.T) {
	for _, tc := range []struct {
		offer    Offer
		key      string
		connects bool
	}{{OfferConnection, "1", true}, {OfferConnection, "2", false}, {OfferConnection, "0", false}, {OfferConnection, "#", false},
		{OfferAlert, "1", false}, {OfferAlert, "2", false}} {
		s := &scripted{prompts: prompts()}
		c, a := doorController(s, offering(tc.offer, nil))
		send(t, c, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: responderNum})
		if _, snd := a.lastPlay(); !slices.Equal(snd, []string{offerSound[tc.offer]}) || !s.phone.IsZero() {
			t.Fatalf("offer %v: first heard %v; report opened for %v", tc.offer, snd, s.phone)
		}
		started(t, c, a, "ch1")
		send(t, c, key("ch1", tc.key))
		_, snd := a.lastPlay()
		put := slices.Equal(a.continues, []string{"ch1 " + BridgeContext + ",s,1"})
		if tc.connects != put || tc.connects == (snd[0] == "sauti/language") || tc.connects != s.phone.IsZero() ||
			len(s.answered()) != 0 || len(s.handedOver()) != 0 || a.count(&a.stops) != 1 {
			t.Errorf("offer %v, key %s: put through %v, then %v, answers %v, handed over %v", tc.offer, tc.key, a.continues, snd, s.answered(), s.handedOver())
		}
	}
}

// An offer nobody answers, or that cannot be played, is a report too.
func TestAnUnansweredFrontDoorIsAReport(t *testing.T) {
	for name, state := range map[string]string{"silence": "done", "not played": playbackFailed} {
		synctest.Test(t, func(t *testing.T) {
			s := &scripted{prompts: prompts()}
			c, a := doorController(s, offering(OfferConnection, nil))
			ctx, cancel := context.WithCancel(t.Context())
			c.Handle(ctx, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: responderNum})
			synctest.Wait()
			pb, _ := a.lastPlay()
			c.Handle(ctx, Event{Type: EventPlaybackStarted, ChannelID: "ch1", PlaybackID: pb})
			c.Handle(ctx, Event{Type: EventPlaybackFinished, ChannelID: "ch1", PlaybackID: pb, PlaybackState: state})
			if state != playbackFailed {
				time.Sleep(time.Hour)
			}
			synctest.Wait()
			if _, snd := a.lastPlay(); snd[0] != "sauti/language" || len(s.handedOver()) != 0 {
				t.Errorf("%s: then %v, handed over %v", name, snd, s.handedOver())
			}
			cancel()
			c.Wait()
		})
	}
}

// A connection Asterisk refuses ends with a person, never in silence.
func TestARefusedConnectionGoesToACoordinator(t *testing.T) {
	s := &scripted{prompts: prompts()}
	c, a := doorController(s, offering(OfferConnection, nil))
	send(t, c, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: responderNum})
	started(t, c, a, "ch1")
	a.failContinue = true // both the bridge and the fallback
	send(t, c, Event{Type: EventDTMF, ChannelID: "ch1", Digit: "1"})
	if len(s.handedOver()) != 1 || a.count(&a.hangups) != 1 {
		t.Fatalf("handed over %v, hung up %v", s.handedOver(), a.hangups)
	}
}

// The front door offers a connection exactly when the bridge can make one,
// and names an alert exactly when the menu can answer it. An open report with
// nobody assigned is neither: that caller is asked the questions, like an
// unknown number, so the line tells nobody who has reported.
func TestOffers(t *testing.T) {
	resp := uuid.NewV7()
	mine := target("1234567894", responder.RoleVHT)
	isResponder := map[string]uuid.UUID{responderNum: resp}
	with := func(outcome string, actionable bool) *dispatch.ResponderAlert {
		return &dispatch.ResponderAlert{AlertID: uuid.NewV7(), Outcome: outcome, Actionable: actionable}
	}
	for name, tc := range map[string]struct {
		store *bridgeStore
		from  string
		want  Offer
	}{
		"a responder on an incident": {&bridgeStore{responders: isResponder, byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {mine}},
			menuAlert: with(dispatch.OutcomePending, false)}, responderNum, OfferConnection},
		"a caller whose helper is coming": {&bridgeStore{byCaller: map[string][]dispatch.BridgeTarget{callerNum: {mine}}}, callerNum, OfferConnection},
		"a responder with a new alert":    {&bridgeStore{responders: isResponder, menuAlert: with(dispatch.OutcomePending, false)}, responderNum, OfferAlert},
		"a late responder still needed":   {&bridgeStore{responders: isResponder, menuAlert: with(dispatch.OutcomeNoResponse, true)}, responderNum, OfferAlert},
		"a late responder not needed":     {&bridgeStore{responders: isResponder, menuAlert: with(dispatch.OutcomeNoResponse, false)}, responderNum, OfferNothing},
		"a responder with nothing":        {&bridgeStore{responders: isResponder}, responderNum, OfferNothing},
		"a report with nobody assigned":   {&bridgeStore{open: map[string]uuid.UUID{callerNum: uuid.NewV7()}}, callerNum, OfferNothing},
		"an unknown number":               {&bridgeStore{menuAlert: with(dispatch.OutcomePending, false)}, callerNum, OfferNothing},
		"a withheld number":               {&bridgeStore{failLookup: true}, "anonymous", OfferNothing},
	} {
		if got, err := Offers(tc.store, bridgeKeys{})(t.Context(), "ch1", tc.from); err != nil || got != tc.want {
			t.Errorf("%s: %v %v, want %v", name, got, err, tc.want)
		}
	}
	if _, err := Offers(&bridgeStore{failLookup: true}, bridgeKeys{})(t.Context(), "ch1", callerNum); err == nil {
		t.Error("a failed lookup is not reported")
	}
}
