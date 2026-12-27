package ivr

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/metrics"
	"sautihealth.com/sauti/internal/responder"
)

func doorController(s *scripted, offers OffersFunc) (*Controller, *fakeARI, *metrics.Registry) {
	a, reg := &fakeARI{}, metrics.NewRegistry()
	return New(a, s, slog.New(slog.DiscardHandler), Options{NoInput: time.Hour, MaxReprompts: 2, Offers: offers,
		LookupFailures: reg.Counter("failed", ""), DroppedAtDoor: reg.Counter("dropped", "")}), a, reg
}

// theirs is the incident every offered connection is about.
var theirs = uuid.NewV7()

func offering(o Offer, err error) OffersFunc {
	return func(context.Context, string) (Offer, uuid.UUID, error) {
		if o == OfferConnection {
			return o, theirs, err
		}
		return o, uuid.UUID{}, err
	}
}

// What was found is offered, also when Sauti could not look at everything.
func TestAnAlertIsOfferedAlthoughTheReportIsNotLookedUp(t *testing.T) {
	c, a, reg := doorController(&scripted{prompts: prompts()}, offering(OfferAlert, errors.New("store down")))
	send(t, c, arrive(responderNum))
	if _, snd := a.lastPlay(); a.playCount() != 1 || snd[0] != offerSound[OfferAlert] {
		t.Errorf("played %v", a.plays)
	}
	if got, _ := reg.Value("failed"); got != 1 {
		t.Errorf("%v failed lookups counted, want 1", got)
	}
}

// arrive is a call on the shipped dialplan (TestOneInboundContext).
func arrive(from string) Event {
	return Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: from, Args: []string{BridgeContext}}
}

// One number for everyone (ADR-0067). A caller with nothing waiting, or whom
// Sauti cannot look up, hears the emergency questions first.
func TestTheEmergencyQuestionsComeFirst(t *testing.T) {
	for name, tc := range map[string]struct {
		offers OffersFunc
		args   []string
		failed float64
	}{
		"no bridge here":       {nil, []string{BridgeContext}, 0},
		"nothing waiting":      {offering(OfferNothing, nil), []string{BridgeContext}, 0},
		"the lookup fails":     {offering(OfferNothing, errors.New("store down")), []string{BridgeContext}, 1},
		"an older dialplan":    {offering(OfferConnection, nil), nil, 0},
		"no such context here": {offering(OfferConnection, nil), []string{"other"}, 0},
	} {
		s := &scripted{prompts: prompts()}
		c, a, reg := doorController(s, tc.offers)
		send(t, c, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: callerNum, Args: tc.args})
		if _, snd := a.lastPlay(); a.playCount() != 1 || snd[0] != "sauti/language" || s.phone.E164() != callerNum {
			t.Errorf("%s: played %v for %v", name, a.plays, s.phone)
		}
		if got, _ := reg.Value("failed"); got != tc.failed {
			t.Errorf("%s: %v failed lookups counted, want %v", name, got, tc.failed)
		}
	}
}

// A lookup that never answers holds the questions back for a second at most.
func TestASlowLookupDoesNotHoldTheQuestionsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scripted{prompts: prompts()}
		c, a, _ := doorController(s, func(ctx context.Context, _ string) (Offer, uuid.UUID, error) {
			<-ctx.Done()
			return OfferNothing, uuid.UUID{}, ctx.Err()
		})
		ctx, cancel := context.WithCancel(t.Context())
		c.Handle(ctx, arrive(callerNum))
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
		c, a, _ := doorController(s, offering(tc.offer, nil))
		send(t, c, arrive(responderNum))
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

// An offer that Asterisk refuses to play is a report too, opened as if no
// offer had been made.
func TestARefusedOfferIsAReport(t *testing.T) {
	s := &scripted{prompts: prompts()}
	c, a, _ := doorController(s, offering(OfferConnection, nil))
	a.failPlay = func(sounds []string) bool { return sounds[0] == offerSound[OfferConnection] }
	send(t, c, arrive(responderNum))
	if _, snd := a.lastPlay(); a.playCount() != 2 || snd[0] != "sauti/language" || s.phone.IsZero() || len(s.handedOver()) != 0 {
		t.Fatalf("then %v, handed over %v", snd, s.handedOver())
	}
}

// An offer nobody answers, or whose playback fails, is a report too.
func TestAnUnansweredFrontDoorIsAReport(t *testing.T) {
	for name, state := range map[string]string{"silence": "done", "not played": playbackFailed} {
		synctest.Test(t, func(t *testing.T) {
			s := &scripted{prompts: prompts()}
			c, a, _ := doorController(s, offering(OfferConnection, nil))
			ctx, cancel := context.WithCancel(t.Context())
			c.Handle(ctx, arrive(responderNum))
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

// A caller who hangs up during an offer opened no report, so the count is the
// only record that they rang. A call that went on to a report is not counted.
func TestACallDroppedAtTheDoorIsCounted(t *testing.T) {
	for key, want := range map[string]float64{"": 1, "1": 0, "2": 0} {
		s := &scripted{prompts: prompts()}
		c, a, reg := doorController(s, offering(OfferConnection, nil))
		send(t, c, arrive(callerNum))
		if key != "" {
			started(t, c, a, "ch1")
			send(t, c, Event{Type: EventDTMF, ChannelID: "ch1", Digit: key})
		}
		send(t, c, Event{Type: EventStasisEnd, ChannelID: "ch1"})
		if got, _ := reg.Value("dropped"); got != want || len(s.handedOver()) != 0 {
			t.Errorf("key %q: %v counted, want %v; handed over %v", key, got, want, s.handedOver())
		}
	}
}

// The caller hangs up while Sauti looks them up, so Asterisk refuses the prompt.
func TestACallThatLeavesBeforeTheOfferPlaysIsCounted(t *testing.T) {
	s := &scripted{prompts: prompts()}
	c, a, reg := doorController(s, offering(OfferConnection, nil))
	c.ari = goneAtPlay{a}
	send(t, c, arrive(callerNum))
	send(t, c, Event{Type: EventStasisEnd, ChannelID: "ch1"})
	if got, _ := reg.Value("dropped"); got != 1 || !s.phone.IsZero() || len(s.handedOver()) != 0 {
		t.Errorf("%v counted, want 1; reported for %v, handed over %v", got, s.phone, s.handedOver())
	}
}

type goneAtPlay struct{ *fakeARI }

func (goneAtPlay) Play(context.Context, string, string, []string) error { return ari.ErrNotInStasis }

// A connection Asterisk refuses goes to a coordinator, live and on the
// incident it was about, and is hung up only if that is refused too.
func TestARefusedConnectionGoesToACoordinator(t *testing.T) {
	for _, tc := range []struct {
		refused string // "": every context
		put     []string
		hangups int
	}{{BridgeContext, []string{"ch1 " + FallbackContext + ",s,1"}, 0}, {"", nil, 1}} {
		s := &scripted{prompts: prompts()}
		c, a, _ := doorController(s, offering(OfferConnection, nil))
		send(t, c, arrive(responderNum))
		started(t, c, a, "ch1")
		a.failContinue, a.failContext = true, tc.refused
		send(t, c, Event{Type: EventDTMF, ChannelID: "ch1", Digit: "1"})
		if got := s.handedAbout; !slices.Equal(got, []uuid.UUID{theirs}) || !slices.Equal(a.continues, tc.put) || a.count(&a.hangups) != tc.hangups {
			t.Errorf("%q refused: handed over %v, put through %v, hung up %v", tc.refused, got, a.continues, a.hangups)
		}
	}
}

// A new report that cannot be opened is handed over as itself: the incident
// that was on offer has nothing wrong with it.
func TestAFailedReportDoesNotEscalateTheOffer(t *testing.T) {
	s := &scripted{prompts: prompts(), failStart: true}
	c, a, _ := doorController(s, offering(OfferConnection, nil))
	send(t, c, arrive(callerNum))
	started(t, c, a, "ch1")
	send(t, c, Event{Type: EventDTMF, ChannelID: "ch1", Digit: "2"})
	if !slices.Equal(s.handedAbout, []uuid.UUID{{}}) {
		t.Fatalf("escalated %v", s.handedAbout)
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
	for name, tc := range map[string]struct {
		store *bridgeStore
		from  string
		want  Offer
	}{
		"a responder on an incident": {&bridgeStore{responders: isResponder, byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {mine}},
			alertWaits: true}, responderNum, OfferConnection},
		"a caller whose helper is coming": {&bridgeStore{byCaller: map[string][]dispatch.BridgeTarget{callerNum: {mine}}}, callerNum, OfferConnection},
		"a responder with an alert":       {&bridgeStore{responders: isResponder, alertWaits: true}, responderNum, OfferAlert},
		"a responder with nothing":        {&bridgeStore{responders: isResponder}, responderNum, OfferNothing},
		"a report with nobody assigned":   {&bridgeStore{open: map[string]uuid.UUID{callerNum: uuid.NewV7()}}, callerNum, OfferNothing},
		"an unknown number":               {&bridgeStore{alertWaits: true}, callerNum, OfferNothing},
		"a withheld number":               {&bridgeStore{failLookup: true}, "anonymous", OfferNothing},
	} {
		got, about, err := Offers(tc.store, bridgeKeys{}, resumeWindow, &sync.WaitGroup{}, nil, slog.New(slog.DiscardHandler))(t.Context(), tc.from)
		if err != nil || got != tc.want || (got == OfferConnection) != (about == mine.IncidentID) {
			t.Errorf("%s: %v about %v, %v; want %v", name, got, about, err, tc.want)
		}
	}
	if _, _, err := Offers(&bridgeStore{failLookup: true}, bridgeKeys{}, resumeWindow, &sync.WaitGroup{}, nil, slog.New(slog.DiscardHandler))(t.Context(), callerNum); err == nil {
		t.Error("a failed lookup is not reported")
	}
	if got, _, err := Offers(&bridgeStore{responders: isResponder, failAlertWaits: true}, bridgeKeys{}, resumeWindow, &sync.WaitGroup{}, nil, slog.New(slog.DiscardHandler))(t.Context(), responderNum); err == nil || got != OfferNothing {
		t.Errorf("the alert cannot be looked up: offered %v, %v", got, err)
	}
	// The connection that was found may not be the one that the bridge would make.
	half := &bridgeStore{responders: isResponder, byCaller: map[string][]dispatch.BridgeTarget{responderNum: {mine}}, failMine: true}
	if got, _, err := Offers(half, bridgeKeys{}, resumeWindow, &sync.WaitGroup{}, nil, slog.New(slog.DiscardHandler))(t.Context(), responderNum); err == nil || got != OfferNothing {
		t.Errorf("a responder's own incidents cannot be looked up: offered %v, %v", got, err)
	}
}

const resumeWindow = 10 * time.Minute

// A caller who rings back because nobody has accepted their report is asked
// the questions, and their report rings the coordinator line, once per window
// with the bridge's own. One who rings back to finish a report does not, also
// when they finish it in this call. A report that runs out just before the
// questions look at it is not forgotten, nor is one that the store is slow or
// fails to tell of. The caller never waits for any of it: that would tell them,
// or somebody who forged their number, that there is a report.
func TestACallerWhoRingsBackUnhelpedIsEscalated(t *testing.T) {
	helper := map[string][]dispatch.BridgeTarget{callerNum: {{IncidentID: uuid.NewV7(), Role: responder.RoleVHT, ResponderID: uuid.NewV7()}}}
	const slow = doorOpTimeout / 2
	alert := map[string]uuid.UUID{callerNum: uuid.NewV7()} // they are a responder too, with an alert
	for name, tc := range map[string]struct {
		heard  time.Duration // how long ago
		store  *bridgeStore
		then   string // what happens after the first look
		waits  bool
		failed float64
		resume time.Duration // zero: resumeWindow
	}{
		"finished":                           {0, &bridgeStore{complete: true}, "", true, 0, 0},
		"finished, but not waiting":          {0, &bridgeStore{complete: true, accepted: true}, "", false, 0, 0},
		"too old to go on with":              {resumeWindow + time.Second, &bridgeStore{}, "", true, 0, 0},
		"runs out as the call begins":        {resumeWindow - time.Second, &bridgeStore{}, "", true, 0, 0},
		"the caller can go on with it":       {resumeWindow - offeredMax/2, &bridgeStore{}, "", false, 0, 0},
		"runs out while an alert is offered": {resumeWindow - offeredMax/2, &bridgeStore{responders: alert, alertWaits: true}, "", true, 0, 0},
		"runs out while a connection waits":  {resumeWindow - offeredMax/2, &bridgeStore{byCaller: helper}, "", true, 0, 0},
		"an alert, and time to go on":        {resumeWindow - 2*offeredMax, &bridgeStore{responders: alert, alertWaits: true}, "", false, 0, 0},
		"too old, the store is slow":         {resumeWindow + time.Second, &bridgeStore{slowWaits: slow}, "", true, 0, 0},
		"the store is slow, they finish it":  {resumeWindow - time.Second, &bridgeStore{slowWaits: slow}, "finished", false, 0, 0},
		"the first looks fail":               {resumeWindow + time.Second, &bridgeStore{failWaits: 2}, "", true, 0, 0},
		"no look succeeds":                   {resumeWindow + time.Second, &bridgeStore{failWaits: 1000}, "", false, 1, 0},
		"accepted, the store is slow":        {0, &bridgeStore{complete: true, slowWaits: slow}, "accepted", false, 0, 0},
		"accepted before the second try":     {0, &bridgeStore{complete: true, failRaises: 1}, "accepted", false, 0, 0},
		"they finish it before the second":   {resumeWindow + time.Second, &bridgeStore{failRaises: 1}, "finished", false, 0, 0},
		"the reports are found late":         {0, &bridgeStore{complete: true, slowOpen: slow}, "", true, 0, 0},
		"found late, a connection waits":     {0, &bridgeStore{complete: true, slowOpen: slow, byCaller: helper}, "", true, 0, 0},
		"finished in this call":              {time.Minute, &bridgeStore{slowOpen: offerWithin / 2}, "finished", false, 0, 0},
		"the look for an alert is slow":      {0, &bridgeStore{complete: true, responders: alert, slowAlertWaits: true}, "", true, 0, 0},
		"the reports are found at last":      {0, &bridgeStore{complete: true, failOpen: 2}, "", true, 0, 0},
		"the reports cannot be found":        {0, &bridgeStore{complete: true, failOpen: 1000}, "", false, 1, 0},
		"all of it is slow":                  {0, &bridgeStore{complete: true, slowOpen: slow, slowWaits: slow - time.Millisecond}, "", true, 0, 0},
		"the caller cannot be looked up":     {0, &bridgeStore{complete: true, failLookup: true}, "", true, 0, 0},
		"the alert cannot be looked up":      {0, &bridgeStore{complete: true, responders: alert, failAlertWaits: true}, "", true, 0, 0},
		"it is written at the third try":     {resumeWindow + time.Second, &bridgeStore{failRaises: 2}, "", true, 0, 0},
		"it cannot be written":               {0, &bridgeStore{complete: true, failRaises: 1000}, "", false, 1, 0},
		"a finished report, a short window":  {0, &bridgeStore{complete: true, responders: alert, alertWaits: true}, "", true, 0, offeredMax},
		"an old report, a short window":      {time.Hour, &bridgeStore{}, "", true, 0, doorOpTimeout},
		"runs out within a short window":     {time.Second / 2, &bridgeStore{responders: alert, alertWaits: true}, "", true, 0, time.Second},
		"accepted, a short window":           {time.Second / 2, &bridgeStore{accepted: true, responders: alert, alertWaits: true}, "", false, 0, time.Second},
	} {
		resume := cmp.Or(tc.resume, resumeWindow)
		synctest.Test(t, func(t *testing.T) {
			id, st, reg, began := uuid.NewV7(), tc.store, metrics.NewRegistry(), time.Now()
			st.open, st.heard = map[string]uuid.UUID{callerNum: id}, began.Add(-tc.heard)
			ctx, cancel := context.WithTimeout(t.Context(), offerWithin) // as offer asks
			want := OfferNothing
			if st.alertWaits {
				want = OfferAlert
			} else if st.byCaller != nil {
				want = OfferConnection
			}
			var beside sync.WaitGroup
			failing, look := st.failLookup || st.failAlertWaits || st.slowAlertWaits, min(st.slowOpen, offerWithin)
			if st.slowAlertWaits {
				look = offerWithin
			}
			if got, _, err := Offers(st, bridgeKeys{}, resume, &beside, reg.Counter("failed", ""), slog.New(slog.DiscardHandler))(ctx, callerNum); (err != nil) != failing || got != want || time.Since(began) != look {
				t.Fatalf("%s: offered %v %v after %v, want %v after %v", name, got, err, time.Since(began), want, look)
			}
			cancel()
			began = time.Now()
			synctest.Wait()
			st.mu.Lock()
			switch tc.then {
			case "finished": // in this call
				st.complete, st.heard = true, time.Now()
			case "accepted":
				st.accepted = true
			}
			st.mu.Unlock()
			beside.Wait()
			if took := time.Since(began); took > doorOpTimeout {
				t.Errorf("%s: a stop would wait %v for it", name, took)
			}
			var rung []string
			if tc.waits {
				rung = []string{id.String() + " " + incident.ReasonBridgeUnanswered + " " + quietScope + " every " + quietWindow.String()}
			}
			if !slices.Equal(st.escalated, rung) {
				t.Errorf("%s: escalated %v, want %v", name, st.escalated, rung)
			}
			if got, _ := reg.Value("failed"); got != tc.failed {
				t.Errorf("%s: %v failures counted, want %v", name, got, tc.failed)
			}
		})
	}
}

// Sauti cannot know which of their reports a caller rings about. Each one that
// waits rings the coordinator, whatever the others are: one that they can go on
// with, their latest, hides none, and nor does one whose helper is on the way.
func TestEachReportThatWaitsIsEscalated(t *testing.T) {
	for _, want := range []Offer{OfferNothing, OfferConnection} {
		eachReportThatWaits(t, want)
	}
}

func eachReportThatWaits(t *testing.T, offer Offer) {
	synctest.Test(t, func(t *testing.T) {
		latest, old, finished, accepted := uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), uuid.NewV7()
		st := &bridgeStore{open: map[string]uuid.UUID{callerNum: latest}, goesOn: latest, more: []dispatch.OpenReport{
			{IncidentID: old, Unaccepted: true}, {IncidentID: finished, Unaccepted: true, Finished: true}, {IncidentID: accepted, Finished: true}}}
		if offer == OfferConnection {
			st.byCaller = map[string][]dispatch.BridgeTarget{callerNum: {{IncidentID: accepted, Role: responder.RoleVHT, ResponderID: uuid.NewV7()}}}
		}
		var beside sync.WaitGroup
		if got, _, err := Offers(st, bridgeKeys{}, resumeWindow, &beside, nil, slog.New(slog.DiscardHandler))(t.Context(), callerNum); err != nil || got != offer {
			t.Fatalf("offered %v %v, want %v", got, err, offer)
		}
		beside.Wait()
		rung := []string{}
		for _, id := range []uuid.UUID{old, finished} {
			rung = append(rung, id.String()+" "+incident.ReasonBridgeUnanswered+" "+quietScope+" every "+quietWindow.String())
		}
		slices.Sort(rung)
		slices.Sort(st.escalated)
		if !slices.Equal(st.escalated, rung) {
			t.Fatalf("with offer %v escalated %v, want %v", offer, st.escalated, rung)
		}
	})
}

// ivr-controller is stopped while a waiting report is being escalated. It ends
// only once that is done.
func TestAStopWaitsForAReportThatIsBeingEscalated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		id := uuid.NewV7()
		st := &bridgeStore{complete: true, open: map[string]uuid.UUID{callerNum: id}, slowWaits: doorOpTimeout / 2}
		var beside sync.WaitGroup
		c := New(&fakeARI{}, &scripted{prompts: prompts()}, slog.New(slog.DiscardHandler), Options{NoInput: time.Hour, Beside: &beside,
			Offers: Offers(st, bridgeKeys{}, resumeWindow, &beside, nil, slog.New(slog.DiscardHandler))})
		ctx, stop := context.WithCancel(t.Context())
		c.Handle(ctx, arrive(callerNum))
		synctest.Wait()
		stop()
		c.Wait()
		if len(st.escalated) != 1 {
			t.Fatal("the process ended without the escalation")
		}
	})
}

// timed tells when the questions begin.
type timed struct {
	*scripted
	began chan time.Time
}

func (i timed) StartIVR(ctx context.Context, id string, p pii.Phone) (intake.IVRTurn, error) {
	i.began <- time.Now()
	return i.scripted.StartIVR(ctx, id, p)
}

// The questions begin within offerMax, however late Asterisk says that the
// prompt began and ended, so a report is not open for longer than its margin.
func TestAnOfferEndsHoweverLateItsPromptIsReported(t *testing.T) {
	const never = time.Hour
	for _, tc := range []struct{ began, ended, questions time.Duration }{
		{0, 5 * time.Second, 20 * time.Second},
		{0, 30 * time.Second, 45 * time.Second},
		{0, 40 * time.Second, offerMax},
		{0, never, 45 * time.Second},
		{30 * time.Second, never, offerMax},
		{44 * time.Second, 49 * time.Second, offerMax},
		{never, never, 45 * time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			c, a, _ := doorController(&scripted{prompts: prompts()}, offering(OfferAlert, nil))
			questions := make(chan time.Time, 1)
			c.in, c.opt.NoInput = timed{c.in.(*scripted), questions}, 15*time.Second
			ctx, cancel := context.WithCancel(t.Context())
			defer func() { cancel(); c.Wait() }()
			start := time.Now()
			c.Handle(ctx, arrive(callerNum))
			synctest.Wait()
			pb, _ := a.lastPlay()
			time.AfterFunc(tc.began, func() { c.Handle(ctx, Event{Type: EventPlaybackStarted, ChannelID: "ch1", PlaybackID: pb}) })
			time.AfterFunc(tc.ended, func() { c.Handle(ctx, Event{Type: EventPlaybackFinished, ChannelID: "ch1", PlaybackID: pb}) })
			if after := (<-questions).Sub(start); after != tc.questions {
				t.Errorf("began after %v, ended after %v: the questions began after %v, want %v", tc.began, tc.ended, after, tc.questions)
			}
			synctest.Wait()
			asked, _ := a.lastPlay()
			time.Sleep(c.opt.PromptMax + c.opt.NoInput - time.Second) // the offer's end is not the question's
			synctest.Wait()
			if now, _ := a.lastPlay(); now != asked || c.OpenCalls() != 1 {
				t.Error("the first question did not get its full time")
			}
			// A prompt that may still play is stopped, or the question would wait
			// behind it and take no key.
			if stopped := slices.Equal(a.stops, []string{pb}); stopped != (tc.ended > tc.questions) {
				t.Errorf("began after %v, ended after %v: stopped %v", tc.began, tc.ended, a.stops)
			}
			if most := offerWithin + offerMax + 3*c.opt.OpTimeout; most >= offeredMax {
				t.Errorf("an offer can take %v, and the margin is %v", most, offeredMax)
			}
		})
	}
}

// The caller left while the event stream was down, so Sauti was never told.
// They chose nothing, so they reported nothing: they are counted, and no
// incident is opened. If Asterisk cannot say whether they are there, the
// questions are asked: a fault never keeps a report from starting.
func TestACallerWhoLeftDuringAnOfferIsNoReport(t *testing.T) {
	here := []ari.Channel{{ID: "other", App: "sauti-ivr"}, {ID: "ch1", App: "sauti-ivr"}}
	for name, tc := range map[string]struct {
		channels []ari.Channel // nil: Asterisk cannot say
		report   bool
	}{
		"gone":                   {here[:1], false},
		"in another application": {[]ari.Channel{{ID: "ch1", App: "other"}}, false},
		"still there":            {here, true},
		"Asterisk cannot say":    {nil, true},
	} {
		for _, end := range []string{"silence", "never ended", playbackFailed} {
			synctest.Test(t, func(t *testing.T) {
				s := &scripted{prompts: prompts()}
				c, a, reg := doorController(s, offering(OfferConnection, nil))
				a.channels = tc.channels
				ctx, cancel := context.WithCancel(t.Context())
				defer func() { cancel(); c.Wait() }()
				c.Handle(ctx, arrive(callerNum))
				synctest.Wait()
				pb, _ := a.lastPlay()
				c.Handle(ctx, Event{Type: EventPlaybackStarted, ChannelID: "ch1", PlaybackID: pb})
				if end != "never ended" {
					c.Handle(ctx, Event{Type: EventPlaybackFinished, ChannelID: "ch1", PlaybackID: pb, PlaybackState: end})
				}
				time.Sleep(3 * time.Hour) // longer than the controller waits for a key, or for the end of a prompt
				synctest.Wait()
				dropped, _ := reg.Value("dropped")
				if opened := !s.phone.IsZero(); opened != tc.report || (dropped == 1) == tc.report || !tc.report && c.OpenCalls() != 0 {
					t.Errorf("%s, %s: report opened %v, dropped %v, still open %d", name, end, opened, dropped, c.OpenCalls())
				}
			})
		}
	}
}
