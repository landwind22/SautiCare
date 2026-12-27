package ivr

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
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
