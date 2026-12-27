package ivr

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/metrics"
	"sautihealth.com/sauti/internal/responder"
)

// ADR-0068: a bridge call outlives the process that served it. The next leader
// sends a caller whom nobody is serving to a coordinator, and leaves two people
// who are talking alone.
func TestTheNextLeaderFindsTheBridgeCallsLeftBehind(t *testing.T) {
	b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
	talking, ringing := uuid.NewV7(), uuid.NewV7()
	a.channels = []ari.Channel{
		{ID: "asked", App: "sauti-alerts", Arg: "bridge"},
		{ID: "waiting", App: "sauti-alerts", Arg: "bridge"},
		{ID: "talking", App: "sauti-alerts", Arg: "bridge"},
		{ID: "leg-of-talking", App: "sauti-alerts", Arg: "bridge-leg"},
		{ID: "an-alert", App: "sauti-alerts", Arg: "alert"},
		{ID: "a-report", App: "sauti-ivr", Arg: "sauti-bridge"},
		{ID: "somebody-elses-bridge", App: "another-app", Arg: "bridge"},
		{ID: "with-a-coordinator"},
	}
	a.bridged = map[string][]string{
		"bridge-" + talking.String(): {"talking", "leg-of-talking"},
		"bridge-" + ringing.String(): {"waiting"},
		"somebody-elses":             {"asked", "x"},
	}
	if err := b.Adopt(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"asked→sauti-ivr-fallback", "waiting→sauti-ivr-fallback"}; !slices.Equal(a.continued, want) {
		t.Fatalf("handed to a coordinator: %v, want %v", a.continued, want)
	}
	if want := []string{"bridge-" + ringing.String()}; !slices.Equal(a.destroyed, want) || len(a.hungUp) != 0 {
		t.Fatalf("destroyed %v, hung up %v", a.destroyed, a.hungUp)
	}
	if !slices.Contains(a.stopped, "talking-ringing") {
		t.Fatalf("stopped %v: two people may talk over the ringing tone", a.stopped)
	}
	// One of the two hangs up: the other is hung up, and the call is logged.
	b.Handle(context.Background(), Event{Type: EventStasisEnd, ChannelID: "leg-of-talking"})
	if !slices.Equal(a.hungUp, []string{"talking"}) || !slices.Contains(a.destroyed, "bridge-"+talking.String()) {
		t.Fatalf("after one party left: hung up %v, destroyed %v", a.hungUp, a.destroyed)
	}
	if got := b.c.Store.(*bridgeStore).finished[talking]; got != dispatch.BridgeConnected {
		t.Fatalf("the call was logged as %q", got)
	}
	// A second look moves nobody twice.
	if err := b.Adopt(context.Background()); err != nil || len(a.continued) != 2 {
		t.Fatalf("a second adoption: %v %v", a.continued, err)
	}
}

// The caller waits while the other phone rings, and hears a tone that has no
// end. Asterisk takes the hand-over only when the tone has stopped, but says
// yes at once: the next leader must stop a tone that it did not start.
func TestACallerWhoHearsRingingIsReallyHandedOver(t *testing.T) {
	for name, fails := range map[string]int{"Asterisk stops the tone": 0, "at the second request": 1} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				resp := uuid.NewV7()
				st := &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp},
					byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT)}}}
				old, a, _ := bridgeRig(t, st, 30*time.Second)
				dialIn(old, "in-1", responderNum)
				if !slices.Contains(a.lastSounds("in-1"), ari.RingbackTone) {
					t.Fatalf("the caller hears %v", a.lastSounds("in-1"))
				}
				old.Forget()
				next, err := NewBridge(old.c)
				if err != nil {
					t.Fatal(err)
				}
				a.channels, a.failStops = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Arg: "bridge", Up: true}}, fails
				if err := next.Adopt(t.Context()); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				if want := []string{"in-1→" + FallbackContext}; !slices.Equal(a.moved(), want) {
					t.Fatalf("handed over %v, want %v", a.moved(), want)
				}
			})
		})
	}
}

// The same while the caller's number was being looked up: no call is placed yet.
func TestACallerLeftDuringTheLookUpIsReallyHandedOver(t *testing.T) {
	b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
	a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Arg: "bridge", Up: true}}
	a.tones["in-1"] = lookingUp("in-1")
	if err := b.Adopt(t.Context()); err != nil || !slices.Equal(a.moved(), []string{"in-1→" + FallbackContext}) {
		t.Fatalf("handed over %v (%v)", a.moved(), err)
	}
}

// A ringing tone that Asterisk does not stop would hold up the question, the
// join and the hand-over. The caller reaches a coordinator all the same.
func TestATonePlayingOnStillEndsAtACoordinator(t *testing.T) {
	resp := uuid.NewV7()
	for name, open := range map[string][]dispatch.BridgeTarget{
		"before a question": {target("1234567894", responder.RoleVHT), target("1234567895", responder.RoleVHT)},
		"before the join":   {target("1234567894", responder.RoleVHT)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, a, _ := bridgeRig(t, &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp}, byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: open}}, 30*time.Second)
				a.failStops = 1
				dialIn(b, "in-1", responderNum)
				time.Sleep(time.Minute)
				synctest.Wait()
				if want := []string{"in-1→" + FallbackContext}; !slices.Equal(a.moved(), want) {
					t.Fatalf("handed over %v, want %v", a.moved(), want)
				}
			})
		})
	}
}

// A call that this process serves is its own: a reconnection does not take it
// away from the caller who is choosing.
func TestAReconnectionLeavesTheCallsBeingServed(t *testing.T) {
	resp := uuid.NewV7()
	st := &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp},
		byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT), target("1234567895", responder.RoleVHT)}}}
	b, a, _ := bridgeRig(t, st, 30*time.Second)
	dialIn(b, "in-1", responderNum)
	a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Arg: "bridge"}}
	if err := b.Adopt(context.Background()); err != nil || len(a.continued) != 0 {
		t.Fatalf("a call being served was handed over: %v %v", a.continued, err)
	}
}

// The database fails over while the other party's phone rings: another process
// leads, and puts the caller through to a coordinator. The old leader's process
// lives on, and its timers must not hang up on them.
func TestAnOldLeaderNeverHangsUpACallTheNextOneServes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resp := uuid.NewV7()
		st := &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp},
			byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT)}}}
		old, a, _ := bridgeRig(t, st, 30*time.Second)
		dialIn(old, "in-1", responderNum)
		a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Arg: "bridge", Up: true}}
		next, err := NewBridge(old.c)
		if err != nil {
			t.Fatal(err)
		}
		old.Forget()
		if err := next.Adopt(t.Context()); err != nil || !slices.Equal(a.moved(), []string{"in-1→sauti-ivr-fallback"}) {
			t.Fatalf("adopted %v, %v", a.moved(), err)
		}
		a.mu.Lock()
		a.gone = map[string]bool{"in-1": true}
		a.mu.Unlock()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if a.wasHungUp("in-1") {
			t.Fatal("the old leader hung up a person who is with a coordinator")
		}
	})
}

// The same while the call is still in the application, with the next leader: an
// old wait must neither ask again, nor hang up, nor hand the call over.
func TestAnOldLeadersWaitsEndWithItsTerm(t *testing.T) {
	resp := uuid.NewV7()
	for name, keys := range map[string]string{"while asked to choose": "", "while a phone rings": "1"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp},
					byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT)}}}
				old, a, _ := bridgeRig(t, st, 30*time.Second)
				dialIn(old, "in-1", responderNum)
				press(old, "in-1", keys)
				synctest.Wait()
				done := func() string {
					a.mu.Lock()
					defer a.mu.Unlock()
					return fmt.Sprint(a.plays, a.hungUp, a.continued, a.endpoints, a.ops, a.destroyed)
				}
				before := done()
				old.Forget()
				time.Sleep(5 * time.Minute)
				synctest.Wait()
				if after := done(); after != before {
					t.Fatalf("before the term ended:\n%s\nafter:\n%s", before, after)
				}
			})
		})
	}
}

// A closing prompt refused because the channel has left the application is no
// reason to hang up: somebody else has the caller.
func TestAClosingPromptNeverHangsUpACallThatHasLeft(t *testing.T) {
	a := newBridgeARI()
	a.gone = map[string]bool{"in-1": true}
	if pb := endAfter(t.Context(), a, "in-1", "pb", []string{"x"}); pb != "" || len(a.hungUp) != 0 {
		t.Fatalf("playback %q, hung up %v", pb, a.hungUp)
	}
}

// Asterisk does not take the hand-over. It is tried again, because the answer
// may have been lost and the caller be with a coordinator already. Then the
// caller is hung up, to dial again, and their incident is escalated.
func TestACallThatCannotBeHandedOverIsTriedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		heal           func(a *bridgeARI)
		handed, hungUp bool
	}{
		"Asterisk answers again":            {func(a *bridgeARI) { a.deaf = false }, true, false},
		"the hand-over had worked":          {func(a *bridgeARI) { a.deaf, a.gone = false, map[string]bool{"in-1": true} }, false, false},
		"it never works":                    {func(*bridgeARI) {}, false, true},
		"the last try works, unheard":       {func(a *bridgeARI) { a.deaf, a.mute = false, true }, true, false},
		"nor does the hang-up, for a while": {func(a *bridgeARI) { a.down = true }, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				id, inc := uuid.NewV7(), uuid.NewV7()
				st := &bridgeStore{placed: map[uuid.UUID]uuid.UUID{id: inc}}
				b, a, _ := bridgeRig(t, st, 30*time.Second)
				set := func(f func(a *bridgeARI)) {
					a.mu.Lock()
					defer a.mu.Unlock()
					f(a)
				}
				a.deaf = true
				a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Arg: "bridge", Up: true}}
				a.bridged = map[string][]string{bridgePrefix + id.String(): {"in-1"}}
				if err := b.Adopt(t.Context()); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if a.wasHungUp("in-1") {
					t.Fatal("hung up after one try")
				}
				if name == "the last try works, unheard" {
					time.Sleep((handOverTries - 2) * readoptAfter)
				}
				set(c.heal)
				time.Sleep(time.Minute)
				set(func(a *bridgeARI) { a.down, a.deaf = false, false })
				time.Sleep(time.Minute)
				synctest.Wait()
				if got := a.moved(); slices.Equal(got, []string{"in-1→sauti-ivr-fallback"}) != c.handed || len(got) > 1 || a.wasHungUp("in-1") != c.hungUp {
					t.Fatalf("handed over %v, hung up %v", got, a.hungUp)
				}
				if want := inc.String() + " " + incident.ReasonBridgeUnanswered + " bridge:in-1"; !slices.Contains(st.escalated, want) {
					t.Fatalf("escalated %v, want %s", st.escalated, want)
				}
			})
		})
	}
}

// A call of this process that Asterisk never hands over: its incident is known
// from the start.
func TestACallThatIsNeverHandedOverIsEscalated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inc := target("1234567894", responder.RoleVHT)
		st := &bridgeStore{byCaller: map[string][]dispatch.BridgeTarget{callerNum: {inc}}}
		b, a, _ := bridgeRig(t, st, 30*time.Second)
		a.deaf, a.failDial = true, true
		a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Arg: "bridge", Up: true}}
		dialIn(b, "in-1", callerNum)
		time.Sleep(time.Minute)
		synctest.Wait()
		if want := inc.IncidentID.String() + " " + incident.ReasonBridgeUnanswered + " bridge:in-1"; !slices.Equal(st.escalated, []string{want}) || !a.wasHungUp("in-1") {
			t.Fatalf("escalated %v, hung up %v", st.escalated, a.hungUp)
		}
	})
}

// A channel that ends while Asterisk is being asked what is there sends its
// only event before the answer is used.
func TestAChannelThatEndsDuringTheAdoptionIsNotThere(t *testing.T) {
	b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
	id := uuid.NewV7()
	a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Arg: "bridge", Up: true},
		{ID: "leg-1", App: "sauti-alerts", Arg: "bridge-leg", For: id.String(), Up: true}}
	a.bridged = map[string][]string{bridgePrefix + id.String(): {"in-1", "leg-1"}}
	a.onList = func() {
		b.Handle(t.Context(), Event{Type: EventStasisEnd, ChannelID: "leg-1"})
	}
	if err := b.Adopt(t.Context()); err != nil || !slices.Equal(a.continued, []string{"in-1→sauti-ivr-fallback"}) || len(a.hungUp) != 0 {
		t.Fatalf("handed over %v, hung up %v (%v)", a.continued, a.hungUp, err)
	}
}

// The log takes no "connected" end without an answer, which the last leader may
// not have recorded, or the database not have taken.
func TestTheAnswerIsLoggedBeforeTheEnd(t *testing.T) {
	for _, failures := range []int{0, 1} {
		st := &bridgeStore{failAnswers: failures}
		b, a, _ := bridgeRig(t, st, 30*time.Second)
		id := uuid.NewV7()
		a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Arg: "bridge", Up: true}}
		a.bridged = map[string][]string{bridgePrefix + id.String(): {"in-1", "leg-1"}}
		if err := b.Adopt(t.Context()); err != nil || st.answered != 1-failures {
			t.Fatalf("%d answers logged at the adoption (%v)", st.answered, err)
		}
		b.Handle(t.Context(), Event{Type: EventStasisEnd, ChannelID: "leg-1"})
		if st.answered != 1 || st.finished[id] != dispatch.BridgeConnected {
			t.Fatalf("after %d failures: %d answers, ended %q", failures, st.answered, st.finished[id])
		}
	}
}

// The other party answers while nobody listens to the events. They hear
// silence: they are joined to a caller whom this process still serves, and else
// hung up, whether or not the caller is still there.
func TestAnAnswerThatNobodyHeardIsFound(t *testing.T) {
	leg := func(id uuid.UUID) ari.Channel {
		return ari.Channel{ID: "leg-1", App: "sauti-alerts", Arg: "bridge-leg", For: id.String(), Up: true}
	}
	t.Run("the caller waits, and nobody serves the call", func(t *testing.T) {
		b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
		id := uuid.NewV7()
		a.channels = []ari.Channel{leg(id), {ID: "in-1", App: "sauti-alerts", Arg: "bridge", Up: true}}
		a.bridged = map[string][]string{bridgePrefix + id.String(): {"in-1"}}
		if err := b.Adopt(t.Context()); err != nil || !slices.Equal(a.moved(), []string{"in-1→sauti-ivr-fallback"}) || !slices.Equal(a.hungUp, []string{"leg-1"}) {
			t.Fatalf("handed over %v, hung up %v (%v)", a.moved(), a.hungUp, err)
		}
	})
	t.Run("the caller has gone", func(t *testing.T) {
		st := &bridgeStore{}
		b, a, _ := bridgeRig(t, st, 30*time.Second)
		id := uuid.NewV7()
		a.channels = []ari.Channel{leg(id)}
		a.bridged = map[string][]string{bridgePrefix + id.String(): {"leg-1"}}
		if err := b.Adopt(t.Context()); err != nil || !slices.Equal(a.hungUp, []string{"leg-1"}) ||
			!slices.Equal(a.destroyed, []string{bridgePrefix + id.String()}) || st.finished[id] != dispatch.BridgeFailed {
			t.Fatalf("hung up %v, destroyed %v, logged %v (%v)", a.hungUp, a.destroyed, st.finished, err)
		}
	})
	t.Run("this process still serves the call", func(t *testing.T) {
		resp := uuid.NewV7()
		b, a, _ := bridgeRig(t, &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp},
			byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT)}}}, 30*time.Second)
		dialIn(b, "in-1", responderNum)
		id, err := uuid.Parse(a.args[0][1])
		if err != nil {
			t.Fatal(err)
		}
		ringing := leg(id)
		ringing.Up = false
		a.channels = []ari.Channel{ringing}
		if err := b.Adopt(t.Context()); err != nil || len(a.bridged[bridgePrefix+id.String()]) != 1 || len(a.hungUp) != 0 {
			t.Fatalf("while it rings: bridge %v, hung up %v (%v)", a.bridged, a.hungUp, err)
		}
		a.channels = []ari.Channel{leg(id)}
		if err := b.Adopt(t.Context()); err != nil {
			t.Fatal(err)
		}
		// Its event comes after all: the call goes on as it is.
		b.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "leg-1", Args: []string{"bridge-leg", id.String()}})
		if got := a.bridged[bridgePrefix+id.String()]; !slices.Equal(got, []string{"in-1", "leg-1"}) || len(a.hungUp) != 0 || len(a.moved()) != 0 {
			t.Fatalf("bridge %v, hung up %v, handed over %v", got, a.hungUp, a.moved())
		}
	})
}

// While Asterisk cannot say who is talking, nobody is moved; the leader asks
// again until it can.
func TestAdoptionIsTriedAgainUntilAsteriskAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
		a.channels = []ari.Channel{{ID: "asked", App: "sauti-alerts", Arg: "bridge"}}
		a.failLists = 2
		done := make(chan error, 1)
		go func() { done <- b.AdoptLost(t.Context()) }()
		time.Sleep(adoptGrace + readoptAfter + time.Millisecond)
		synctest.Wait()
		if got := a.moved(); len(got) != 0 {
			t.Fatalf("moved %v while Asterisk had not answered", got)
		}
		time.Sleep(readoptAfter)
		if err := <-done; err != nil || !slices.Equal(a.moved(), []string{"asked→sauti-ivr-fallback"}) {
			t.Fatalf("adopted %v, %v", a.moved(), err)
		}
	})
}

// A caller whom somebody else has already put through is never hung up on.
func TestACallAlreadyPutThroughIsNotHungUp(t *testing.T) {
	b, a, _ := bridgeRig(t, &bridgeStore{failLookup: true}, 30*time.Second)
	a.gone = map[string]bool{"in-1": true}
	dialIn(b, "in-1", callerNum)
	if len(a.hungUp) != 0 {
		t.Fatalf("hung up %v", a.hungUp)
	}
}

// The voice line's own adoption is tried again when Asterisk does not answer:
// the stream may never drop again to start another.
func TestAFailedAdoptionOnConnectIsTriedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scripted{prompts: prompts()}
		c, a, _ := newController(t, s)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go c.onConnect(ctx)
		time.Sleep(adoptGrace + time.Millisecond)
		synctest.Wait()
		a.mu.Lock()
		if len(a.continues) != 0 {
			t.Fatal("adopted without a list")
		}
		a.channels = []ari.Channel{{ID: "ch9", App: "sauti-ivr"}}
		a.mu.Unlock()
		time.Sleep(readoptAfter)
		synctest.Wait()
		a.mu.Lock()
		defer a.mu.Unlock()
		if !slices.Equal(a.continues, []string{"ch9 sauti-ivr-fallback,s,1"}) {
			t.Fatalf("handed over %v", a.continues)
		}
	})
}

// slowStore holds every lookup until it is let go.
type slowStore struct {
	*bridgeStore
	hold chan struct{}
}

func (s slowStore) OpenIncidentForCaller(ctx context.Context, macs []crypto.MAC) (uuid.UUID, bool, error) {
	<-s.hold
	return s.bridgeStore.OpenIncidentForCaller(ctx, macs)
}

// ADR-0068: a bridge call whose lookup hangs holds back only bridge calls. A
// coordinator's key is heard meanwhile, and each kind's events stay in order.
func TestASlowBridgeCallHoldsBackNoOtherKind(t *testing.T) {
	hold := make(chan struct{})
	b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
	b.c.Store = slowStore{&bridgeStore{}, hold}
	seen := make(chan string, 8)
	other := recorder(seen)
	handle, wait := lanesOf(t.Context(), func(e Event) []outboundHandler {
		if e.ChannelID == "in-1" {
			return []outboundHandler{b}
		}
		return []outboundHandler{&other}
	})
	handle(Event{Type: EventStasisStart, ChannelID: "in-1", CallerNumber: callerNum, Args: []string{"bridge"}})
	for _, k := range []string{"1", "2", "3"} {
		handle(Event{Type: EventDTMF, ChannelID: "desk", Digit: k})
	}
	for _, want := range []string{"1", "2", "3"} {
		select {
		case got := <-seen:
			if got != want {
				t.Fatalf("heard %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a coordinator's key waits for a bridge call's lookup")
		}
	}
	close(hold)
	wait()
	if !slices.Equal(a.answered, []string{"in-1"}) || len(a.plays["in-1"]) == 0 {
		t.Fatalf("the bridge call was not served: answered %v, played %v", a.answered, a.plays)
	}
}

// Events still queued when the term ends belong to the next leader.
func TestEventsQueuedWhenTheTermEndsAreNotHandled(t *testing.T) {
	seen := make(chan string, 1)
	other := recorder(seen)
	ctx, end := context.WithCancel(t.Context())
	end()
	handle, wait := lanesOf(ctx, func(Event) []outboundHandler { return []outboundHandler{&other} })
	handle(Event{Type: EventDTMF, ChannelID: "desk", Digit: "1"})
	wait()
	if len(seen) != 0 {
		t.Fatalf("a key was handled after the term: %s", <-seen)
	}
}

type recorder chan string

func (r *recorder) Handle(_ context.Context, e Event) { *r <- e.Digit }

// What the alert rules read: calls served, calls put through, and hand-overs
// that no store holds yet.
func TestTheVoiceLineCountsWhatItCouldNotServe(t *testing.T) {
	reg := metrics.NewRegistry()
	s := &scripted{prompts: prompts(), failHand: 1}
	a := &fakeARI{failPlay: func([]string) bool { return true }}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := New(a, s, slog.New(slog.DiscardHandler), Options{NoInput: time.Hour, Calls: reg.Counter("calls", "x"), HandedOver: reg.Counter("handed", "x")})
		c.Handle(ctx, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: "+256772123456"})
		synctest.Wait()
		calls, _ := reg.Value("calls")
		handed, _ := reg.Value("handed")
		if calls != 1 || handed != 1 || c.OpenCalls() != 0 || c.UnrecordedHandOvers() != 1 {
			t.Fatalf("calls %v, put through %v, open %d, not stored %d", calls, handed, c.OpenCalls(), c.UnrecordedHandOvers())
		}
		time.Sleep(6 * time.Second) // the retry is stored
		synctest.Wait()
		if n := c.UnrecordedHandOvers(); n != 0 {
			t.Fatalf("%d hand-overs still counted after they were stored", n)
		}
	})
}
