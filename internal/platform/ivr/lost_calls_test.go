package ivr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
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
		{ID: "asked", App: "sauti-alerts", Args: []string{"bridge"}},
		{ID: "waiting", App: "sauti-alerts", Args: []string{"bridge"}},
		{ID: "talking", App: "sauti-alerts", Args: []string{"bridge"}},
		{ID: "leg-of-talking", App: "sauti-alerts", Args: []string{"bridge-leg"}},
		{ID: "an-alert", App: "sauti-alerts", Args: []string{"alert"}},
		{ID: "a-report", App: "sauti-ivr", Args: []string{"sauti-bridge"}},
		{ID: "somebody-elses-bridge", App: "another-app", Args: []string{"bridge"}},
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
				a.channels, a.failStops = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}, fails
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
	a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
	a.tones["in-1"] = lookingUp("in-1")
	if err := b.Adopt(t.Context()); err != nil || !slices.Equal(a.moved(), []string{"in-1→" + FallbackContext}) {
		t.Fatalf("handed over %v (%v)", a.moved(), err)
	}
}

// The bridge of a call that was not answered is destroyed, and the leader ends
// before the ringing has stopped. The caller is in no bridge then, but the tone
// they hear is not that of a look-up.
func TestACallerWhoseBridgeIsGoneIsReallyHandedOver(t *testing.T) {
	for name, fails := range map[string]int{"Asterisk stops the tone": 0, "at the third request": 2} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
				a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
				a.tones["in-1"], a.failStops = ringing("in-1"), fails
				if err := b.Adopt(t.Context()); err != nil {
					t.Fatal(err)
				}
				after(time.Minute)
				if !slices.Equal(a.moved(), []string{"in-1→" + FallbackContext}) {
					t.Fatalf("handed over %v; the tone %q still plays", a.moved(), a.tones["in-1"])
				}
			})
		})
	}
}

// The term ends while a number is looked up. The next leader may be an older
// release, which does not know that tone: it does not play on.
func TestTheToneOfALookUpEndsWithTheTerm(t *testing.T) {
	resp := uuid.NewV7()
	for name, st := range map[string]*bridgeStore{
		"nobody to connect": {},
		"a call to place": {responders: map[string]uuid.UUID{responderNum: resp},
			byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT)}}},
	} {
		b, a, _ := bridgeRig(t, st, 30*time.Second)
		term, end := context.WithCancel(t.Context())
		st.onLookup = end
		b.Handle(term, Event{Type: EventStasisStart, ChannelID: "in-1", CallerNumber: responderNum, Args: []string{"bridge"}})
		if a.tones["in-1"] != "" || len(a.moved()) != 0 || len(a.hungUp) != 0 {
			t.Errorf("%s: the tone %q plays on, handed over %v, hung up %v", name, a.tones["in-1"], a.moved(), a.hungUp)
		}
	}
}

// Asterisk plays the ringing tone, but its answer is lost. The tone has no end,
// so it is stopped all the same before anything else is asked of the call.
func TestAToneWhoseAnswerWasLostIsStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
		a.loseTones = true
		dialIn(b, "in-1", callerNum)
		time.Sleep(time.Hour)
		synctest.Wait()
		if want := []string{"in-1→" + FallbackContext}; !slices.Equal(a.moved(), want) || a.tones["in-1"] != "" {
			t.Fatalf("handed over %v, want %v; the tone %q still plays", a.moved(), want, a.tones["in-1"])
		}
	})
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

// Two people talk, and Asterisk does not stop the ringing tone that the last
// leader left behind. It is stopped later, and nobody is cut off.
func TestATonePlayingOverAConversationIsStoppedInTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
		a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}, {ID: "leg-1", App: "sauti-alerts", Args: []string{"bridge-leg"}, Up: true}}
		a.bridged = map[string][]string{bridgePrefix + uuid.NewV7().String(): {"in-1", "leg-1"}}
		a.tones["in-1"], a.failStops = ringing("in-1"), 2
		if err := b.Adopt(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tones["in-1"] != "" || len(a.hungUp)+len(a.continued)+len(a.destroyed) != 0 {
			t.Fatalf("tone %q, hung up %v, handed over %v, destroyed %v", a.tones["in-1"], a.hungUp, a.continued, a.destroyed)
		}
	})
}

// The database cannot say at once which emergency a call left behind is about,
// or take the escalation. The caller is not kept waiting for it, and the bridge
// stays until the coordinator line will ring: its name is all that leads
// there, for this leader or for the next.
func TestAnIncidentIsEscalatedAfterItsCallerWasHandedOver(t *testing.T) {
	for name, st := range map[string]*bridgeStore{"not read": {failReads: 1}, "not escalated": {failRaises: 1}} {
		for _, dies := range []bool{false, true} {
			t.Run(fmt.Sprint(name, ", the leader dies: ", dies), func(t *testing.T) {
				id, inc := uuid.NewV7(), uuid.NewV7()
				st := &bridgeStore{failReads: st.failReads, failRaises: st.failRaises, placed: map[uuid.UUID]uuid.UUID{id: inc}}
				b, a, _ := bridgeRig(t, st, 30*time.Second)
				bridge := bridgePrefix + id.String()
				a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
				a.bridged = map[string][]string{bridge: {"in-1"}}
				if err := b.Adopt(t.Context()); err == nil || !slices.Equal(a.moved(), []string{"in-1→" + FallbackContext}) || len(a.destroyed) != 0 {
					t.Fatalf("%v: handed over %v, destroyed %v", err, a.moved(), a.destroyed)
				}
				a.channels, a.bridged[bridge] = nil, nil
				if dies {
					b.Forget()
					var err error
					if b, err = NewBridge(b.c); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 { // the second time there is nothing left to do
					if err := b.Adopt(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				if want := inc.String() + " " + incident.ReasonBridgeUnanswered + " bridge:" + id.String(); !slices.Equal(st.escalations(), []string{want}) ||
					!slices.Equal(a.destroyed, []string{bridge}) || st.finished[id] != dispatch.BridgeFailed || len(a.moved()) != 1 {
					t.Fatalf("escalated %v, destroyed %v, logged %v, handed over %v", st.escalations(), a.destroyed, st.finished, a.moved())
				}
			})
		}
	}
}

// Two people have talked and hung up while nobody led. Their bridge is still
// there: it goes, and no coordinator is rung about it.
func TestACallThatEndedWhileNobodyLedIsNotEscalated(t *testing.T) {
	id := uuid.NewV7()
	st := &bridgeStore{placed: map[uuid.UUID]uuid.UUID{id: uuid.NewV7()}, talked: true}
	b, a, _ := bridgeRig(t, st, 30*time.Second)
	a.bridged = map[string][]string{bridgePrefix + id.String(): {}, "somebody-elses": {}, bridgePrefix + "somebody-elses": {}, uuid.NewV7().String(): {}}
	if err := b.Adopt(t.Context()); err != nil || len(st.escalations()) != 0 || !slices.Equal(a.destroyed, []string{bridgePrefix + id.String()}) || st.finished[id] != dispatch.BridgeConnected {
		t.Fatalf("escalated %v, destroyed %v, logged %v (%v)", st.escalations(), a.destroyed, st.finished, err)
	}
}

// A call arrives just as a new leader looks for calls left behind: the leader
// finds it before its event comes. It goes to a coordinator, once, and is not
// served by two at the same time.
func TestACallFoundBeforeItsEventIsServedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
		a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
		a.deaf = true
		if err := b.Adopt(t.Context()); err != nil {
			t.Fatal(err)
		}
		dialIn(b, "in-1", callerNum)
		a.mu.Lock()
		a.deaf = false
		a.mu.Unlock()
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(a.answered) != 0 || !slices.Equal(a.moved(), []string{"in-1→" + FallbackContext}) || a.wasHungUp("in-1") {
			t.Fatalf("answered %v, handed over %v, hung up %v", a.answered, a.moved(), a.hungUp)
		}
	})
}

// The other party answers in the moment when the term ends. The old leader has
// forgotten the call: it must not take them for a stranger and hang up.
func TestAnAnswerAtTheEndOfTheTermIsLeftToTheNextLeader(t *testing.T) {
	resp := uuid.NewV7()
	b, a, _ := bridgeRig(t, &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp},
		byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT)}}}, 30*time.Second)
	dialIn(b, "in-1", responderNum)
	term, end := context.WithCancel(t.Context())
	end()
	b.Forget()
	b.Handle(term, Event{Type: EventStasisStart, ChannelID: "leg-1", Args: a.args[0]})
	if len(a.hungUp) != 0 {
		t.Fatalf("hung up %v", a.hungUp)
	}
	a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
	if err := b.Adopt(term); err == nil || len(a.moved()) != 0 {
		t.Fatalf("a leader whose term has ended handed over %v (%v)", a.moved(), err)
	}
}

// The term ends while the answered party is being joined to the caller, so the
// request is cut off. That is no fault of the call: the next leader may have
// both of them already, and says how the call ended.
func TestAJoinCutOffByTheEndOfTheTermHangsNobodyUp(t *testing.T) {
	resp := uuid.NewV7()
	st := &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp},
		byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT)}}}
	b, a, _ := bridgeRig(t, st, 30*time.Second)
	dialIn(b, "in-1", responderNum)
	term, end := context.WithCancel(t.Context())
	a.onAdd = func() error { end(); return nil }
	b.Handle(term, Event{Type: EventStasisStart, ChannelID: "leg-1", Args: a.args[0]})
	if len(a.hungUp)+len(a.continued)+len(a.destroyed)+len(st.finished) != 0 {
		t.Fatalf("hung up %v, handed over %v, destroyed %v, logged %v", a.hungUp, a.continued, a.destroyed, st.finished)
	}
}

// The join fails within the term, and the term ends while the database is slow
// to log that. The next leader may have adopted the call by the time that the
// old one goes on.
func TestATermThatEndsDuringASlowLogWriteHangsNobodyUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resp := uuid.NewV7()
		st := &bridgeStore{slowFinish: true, responders: map[string]uuid.UUID{responderNum: resp},
			byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT)}}}
		b, a, _ := bridgeRig(t, st, 30*time.Second)
		dialIn(b, "in-1", responderNum)
		term, end := context.WithCancel(t.Context())
		a.onAdd = func() error {
			time.AfterFunc(b.c.OpTimeout/2, end)
			return errors.New("ari: the bridge is full")
		}
		b.Handle(term, Event{Type: EventStasisStart, ChannelID: "leg-1", Args: a.args[0]})
		time.Sleep(finishFor + time.Minute) // the log write is given up
		if term.Err() == nil || len(a.hungUp)+len(a.continued)+len(a.destroyed) != 0 {
			t.Fatalf("hung up %v, handed over %v, destroyed %v", a.hungUp, a.continued, a.destroyed)
		}
	})
}

// The other phone rang out, and the term ends while the database is slow to log
// that. The person who called is the next leader's, prompt and hang-up included.
func TestATermThatEndsAfterNoAnswerHangsNobodyUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resp := uuid.NewV7()
		st := &bridgeStore{slowFinish: true, responders: map[string]uuid.UUID{responderNum: resp},
			byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT)}}}
		b, a, _ := bridgeRig(t, st, 30*time.Second)
		term, end := context.WithCancel(t.Context())
		b.Handle(term, Event{Type: EventStasisStart, ChannelID: "in-1", CallerNumber: responderNum, Args: []string{"bridge"}})
		time.AfterFunc(b.c.NoAnswerAfter+b.c.OpTimeout/2, end)
		time.Sleep(finishFor + 2*time.Minute)
		if len(a.hungUp)+len(a.continued)+len(a.destroyed) != 0 || a.heard("in-1", "sauti/en/bridge-no-answer") != 0 {
			t.Fatalf("hung up %v, handed over %v, destroyed %v, played %v", a.hungUp, a.continued, a.destroyed, a.plays)
		}
	})
}

// The event stream drops while a caller whom the last leader left behind cannot
// be handed over. The term goes on, and so do the tries.
func TestAnAdoptedCallIsHandedOverAfterTheStreamDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
		a.channels, a.down = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}, true
		stream, drops := context.WithCancel(t.Context())
		if err := b.AdoptLost(t.Context(), stream); err != nil {
			t.Fatal(err)
		}
		drops()
		a.mu.Lock()
		a.down = false
		a.mu.Unlock()
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := a.moved(); !slices.Equal(got, []string{"in-1→" + FallbackContext}) {
			t.Fatalf("handed over %v", got)
		}
	})
}

// A key of a bridge call is handled within the term, unlike the other keys: what
// it starts must not outlast the term either.
func TestAKeyOfABridgeCallHasNoGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, a, _ := bridgeRig(t, twoAssignments(), 30*time.Second)
		term, end := context.WithCancel(t.Context())
		handle, wait := Outbound{ARI: a, Bridge: b}.Lanes(term)
		defer wait()
		handle(Event{Type: EventStasisStart, ChannelID: "in-1", CallerNumber: responderNum, Args: []string{"bridge"}})
		synctest.Wait()
		a.mu.Lock()
		a.down = true
		a.mu.Unlock()
		for range 4 * choiceTries { // the keys that lead to a coordinator, who cannot be reached now
			handle(Event{Type: EventDTMF, ChannelID: "in-1", Digit: "0"})
		}
		synctest.Wait()
		time.Sleep(readoptAfter - time.Second)
		end() // a second before the next try
		a.mu.Lock()
		a.down = false
		a.mu.Unlock()
		handle(Event{Type: EventStasisStart, ChannelID: "in-2", CallerNumber: responderNum, Args: []string{"bridge"}})
		time.Sleep(time.Minute)
		synctest.Wait()
		a.mu.Lock()
		defer a.mu.Unlock()
		if len(a.hungUp)+len(a.continued) != 0 || !slices.Equal(a.answered, []string{"in-1"}) {
			t.Fatalf("hung up %v, handed over %v, answered %v", a.hungUp, a.continued, a.answered)
		}
	})
}

// A timer may win the lock at the end of the term, before Forget stops it. Each
// kind of wait then leaves the call to the next leader.
func TestATimerAfterTheTermTouchesNoCall(t *testing.T) {
	resp := uuid.NewV7()
	one := []dispatch.BridgeTarget{target("1234567894", responder.RoleVHT)}
	two := append([]dispatch.BridgeTarget{target("1234567895", responder.RoleVHT)}, one...)
	for name, tc := range map[string]struct {
		targets []dispatch.BridgeTarget
		before  func(context.Context, *Bridge, *bridgeARI)
	}{
		"the other phone rings": {targets: one},
		"a choice is awaited":   {targets: two},
		"a hand-over is tried again": {targets: two, before: func(term context.Context, b *Bridge, a *bridgeARI) {
			a.down = true
			for range 4 * choiceTries {
				b.Handle(term, Event{Type: EventDTMF, ChannelID: "in-1", Digit: "0"})
			}
		}},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, a, _ := bridgeRig(t, &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp},
				byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: tc.targets}}, 30*time.Second)
			term, end := context.WithCancel(t.Context())
			b.Handle(term, Event{Type: EventStasisStart, ChannelID: "in-1", CallerNumber: responderNum, Args: []string{"bridge"}})
			if tc.before != nil {
				tc.before(term, b, a)
			}
			end()
			a.mu.Lock()
			a.down = false
			plays, stops := len(a.plays["in-1"]), len(a.stopped)
			a.mu.Unlock()
			time.Sleep(5 * time.Minute)
			synctest.Wait()
			a.mu.Lock()
			defer a.mu.Unlock()
			if len(a.hungUp)+len(a.continued)+len(a.destroyed) != 0 || len(a.plays["in-1"]) != plays || len(a.stopped) != stops {
				t.Errorf("%s: hung up %v, handed over %v, destroyed %v, %d prompts more", name, a.hungUp, a.continued, a.destroyed, len(a.plays["in-1"])-plays)
			}
		})
	}
}

// Asterisk takes its time to stop a tone. The other calls go on meanwhile.
func TestASlowToneHoldsUpNoOtherCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
		a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}, {ID: "leg-1", App: "sauti-alerts", Args: []string{"bridge-leg"}, Up: true}}
		a.bridged = map[string][]string{bridgePrefix + uuid.NewV7().String(): {"in-1", "leg-1"}}
		a.tones["in-1"], a.failStops = ringing("in-1"), 1
		if err := b.Adopt(t.Context()); err != nil {
			t.Fatal(err)
		}
		gate := make(chan struct{})
		a.mu.Lock()
		a.stopGate = gate
		a.mu.Unlock()
		time.Sleep(readoptAfter + time.Second)
		synctest.Wait()
		if !b.mu.TryLock() { // a second event would wait here
			close(gate)
			t.Fatal("the bridge waits for the tone")
		}
		b.mu.Unlock()
		dialIn(b, "in-2", callerNum)
		if a.heard("in-2", "sauti/en/bridge-no-assignment") != 1 {
			t.Fatal("the second call is not served")
		}
		close(gate)
		synctest.Wait()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tones["in-1"] != "" {
			t.Fatal("the tone plays on")
		}
	})
}

// A call that this process serves is its own: a reconnection does not take it
// away from the caller who is choosing.
func TestAReconnectionLeavesTheCallsBeingServed(t *testing.T) {
	resp := uuid.NewV7()
	st := &bridgeStore{responders: map[string]uuid.UUID{responderNum: resp},
		byResp: map[uuid.UUID][]dispatch.BridgeTarget{resp: {target("1234567894", responder.RoleVHT), target("1234567895", responder.RoleVHT)}}}
	b, a, _ := bridgeRig(t, st, 30*time.Second)
	dialIn(b, "in-1", responderNum)
	a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}}}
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
		a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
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
				a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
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
				if want := inc.String() + " " + incident.ReasonBridgeUnanswered + " bridge:" + id.String(); !slices.Contains(st.escalated, want) {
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
		a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
		dialIn(b, "in-1", callerNum)
		time.Sleep(time.Minute)
		synctest.Wait()
		if want := inc.IncidentID.String() + " " + incident.ReasonBridgeUnanswered + " bridge:" + st.last.String(); !slices.Equal(st.escalated, []string{want}) || !a.wasHungUp("in-1") {
			t.Fatalf("escalated %v, hung up %v", st.escalated, a.hungUp)
		}
	})
}

// A channel that ends while Asterisk is being asked what is there sends its
// only event before the answer is used.
func TestAChannelThatEndsDuringTheAdoptionIsNotThere(t *testing.T) {
	b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
	id := uuid.NewV7()
	a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true},
		{ID: "leg-1", App: "sauti-alerts", Args: []string{"bridge-leg", id.String()}, Up: true}}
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
	for _, failures := range []int{0, 1, 2, 60} {
		synctest.Test(t, func(t *testing.T) {
			st := &bridgeStore{failAnswers: failures}
			b, a, _ := bridgeRig(t, st, 30*time.Second)
			id := uuid.NewV7()
			bridge := bridgePrefix + id.String()
			a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
			a.bridged = map[string][]string{bridge: {"in-1", "leg-1"}}
			if err := b.Adopt(t.Context()); err != nil || st.answered != max(1-failures, 0) {
				t.Fatalf("%d answers logged at the adoption (%v)", st.answered, err)
			}
			b.Handle(t.Context(), Event{Type: EventStasisEnd, ChannelID: "leg-1"})
			// The log may have to wait for the database. The people do not.
			if !a.wasHungUp("in-1") || !slices.Equal(a.destroyed, []string{bridge}) {
				t.Fatalf("after %d failures: hung up %v, destroyed %v", failures, a.hungUp, a.destroyed)
			}
			time.Sleep(time.Duration(failures) * readoptAfter)
			synctest.Wait()
			st.mu.Lock()
			defer st.mu.Unlock()
			if st.answered != 1 || st.finished[id] != dispatch.BridgeConnected {
				t.Fatalf("after %d failures: %d answers, ended %q", failures, st.answered, st.finished[id])
			}
		})
	}
}

// A database that never takes the end of a call is not asked for ever, and what
// is lost is in the process's log.
func TestAnEndThatIsNeverLoggedIsReportedLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &bridgeStore{failAnswers: 1 << 20}
		b, a, logs := bridgeRig(t, st, 30*time.Second)
		a.channels = []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
		a.bridged = map[string][]string{bridgePrefix + uuid.NewV7().String(): {"in-1", "leg-1"}}
		if err := b.Adopt(t.Context()); err != nil {
			t.Fatal(err)
		}
		b.Handle(t.Context(), Event{Type: EventStasisEnd, ChannelID: "leg-1"})
		time.Sleep(finishFor + time.Minute)
		synctest.Wait()
		if n := strings.Count(logs.String(), "bridge call end lost"); n != 1 {
			t.Fatalf("reported lost %d times", n)
		}
	})
}

// The other party answers while nobody listens to the events. They hear
// silence: they are joined to a caller whom this process still serves, and else
// hung up, whether or not the caller is still there.
func TestAnAnswerThatNobodyHeardIsFound(t *testing.T) {
	leg := func(id uuid.UUID) ari.Channel {
		return ari.Channel{ID: "leg-1", App: "sauti-alerts", Args: []string{"bridge-leg", id.String()}, Up: true}
	}
	t.Run("the caller waits, and nobody serves the call", func(t *testing.T) {
		b, a, _ := bridgeRig(t, &bridgeStore{}, 30*time.Second)
		id := uuid.NewV7()
		a.channels = []ari.Channel{leg(id), {ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}, Up: true}}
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
		a.channels = []ari.Channel{{ID: "asked", App: "sauti-alerts", Args: []string{"bridge"}}}
		a.failLists = 2
		done := make(chan error, 1)
		go func() { done <- b.AdoptLost(t.Context(), t.Context()) }()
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

func (s slowStore) OpenReportsForCaller(ctx context.Context, macs []crypto.MAC) ([]dispatch.OpenReport, error) {
	<-s.hold
	return s.bridgeStore.OpenReportsForCaller(ctx, macs)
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

// Events still queued when the term ends belong to the next leader. A key does
// not: nobody presses it twice, and a health centre is called only once.
func TestAKeyPressedBeforeTheTermEndedStillCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		seen := make(chan string, 2)
		other := recorder(seen)
		ctx, end := context.WithCancel(t.Context())
		end()
		handle, wait := lanesOf(ctx, func(Event) []outboundHandler { return []outboundHandler{&other} })
		handle(Event{Type: EventPlaybackFinished, ChannelID: "desk", Digit: "the end of a prompt"})
		handle(Event{Type: EventDTMF, ChannelID: "desk", Digit: "1"})
		synctest.Wait()
		time.Sleep(keyGrace + time.Millisecond)
		handle(Event{Type: EventDTMF, ChannelID: "desk", Digit: "3"}) // too late
		wait()
		close(seen)
		if got := slices.Collect(channel(seen)); !slices.Equal(got, []string{"1"}) {
			t.Fatalf("handled %q", got)
		}
	})
}

// A health centre answers and presses 1 while the queue is held up, and then the
// term ends. The key is recorded: the centre is never called again.
func TestAnAnswerAndItsKeyQueuedWhenTheTermEndsStillCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, fs := &alertARI{}, &forwardStore{claimed: map[string]bool{}}
		fc, err := NewForwardCalls(ForwardCallsConfig{ARI: a, Store: fs, Dial: "PJSIP/{number}@sauti-trunk", Gazetteer: gazetteer(t)})
		if err != nil {
			t.Fatal(err)
		}
		ctx, end := context.WithCancel(t.Context())
		end()
		handle, wait := Outbound{ARI: a, Forwards: fc}.Lanes(ctx)
		handle(Event{Type: EventStasisStart, ChannelID: "fwd-1", Args: []string{"forward", uuid.NewV7().String(), "hc_test_1"}})
		handle(Event{Type: EventDTMF, ChannelID: "fwd-1", Digit: "1"})
		wait()
		if len(fs.acked) != 1 {
			t.Fatalf("recorded %v", fs.acked)
		}
	})
}

// A bridge call that waits when the term ends is the next leader's, also where
// this process has no bridge: hanging up would cut off a caller whom that leader
// may already serve.
func TestABridgeCallIsLeftToTheNextLeaderWithoutABridgeToo(t *testing.T) {
	a := &bridgeARI{}
	term, end := context.WithCancel(t.Context())
	end()
	handle, wait := Outbound{ARI: a}.Lanes(term)
	for _, args := range [][]string{{"bridge"}, {"bridge-leg", uuid.NewV7().String()}, {"nothing Sauti knows"}} {
		handle(Event{Type: EventStasisStart, ChannelID: args[0], Args: args})
	}
	wait()
	if len(a.continued) != 0 || !slices.Equal(a.hungUp, []string{"nothing Sauti knows"}) {
		t.Fatalf("handed over %v, hung up %v", a.continued, a.hungUp)
	}
}

func channel(c <-chan string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for s := range c {
			if !yield(s) {
				return
			}
		}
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

// refusedHangup starts a call that Sauti ends and that Asterisk refuses to hang
// up, for a minute: a caller who never pressed a key, or one who has heard the
// closing message. test goes on from there.
func refusedHangup(t *testing.T, test func(t *testing.T, r refusedCall)) {
	for name, asks := range map[string][]intake.Prompt{"silent from the start": prompts(), "after the closing message": prompts()[2:]} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := refusedCall{in: &scripted{prompts: asks}, logs: &bytes.Buffer{}, tries: new(atomic.Int64),
					ari: &fakeARI{failHangup: true, channels: []ari.Channel{{ID: "ch1", App: "sauti-ivr"}}}}
				r.ari.onHangup = func() { r.tries.Add(1) }
				r.c = New(r.ari, r.in, slog.New(slog.NewTextHandler(&syncWriter{w: r.logs}, nil)), Options{NoInput: 10 * time.Second, MaxReprompts: 1})
				r.ari.ctrl = r.c
				ctx, stop := context.WithCancel(t.Context())
				r.stop = func() { stop(); r.c.Wait() }
				defer r.stop()
				r.c.Handle(ctx, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: "+256772123456"})
				time.Sleep(time.Minute)
				synctest.Wait()
				if r.tries.Load() < 2 || r.c.OpenCalls() != 1 {
					t.Fatalf("%d hang-ups tried and %d calls open: nobody ends the call", r.tries.Load(), r.c.OpenCalls())
				}
				test(t, r)
			})
		})
	}
}

type refusedCall struct {
	c     *Controller
	in    *scripted
	ari   *fakeARI
	logs  *bytes.Buffer
	tries *atomic.Int64
	stop  func()
}

// ends checks how the call ended: hung up so many times, and never put through.
func (r refusedCall) ends(t *testing.T, hangups int) {
	t.Helper()
	synctest.Wait()
	if n := r.ari.count(&r.ari.hangups); n != hangups || r.c.OpenCalls() != 0 {
		t.Errorf("hung up %d times with %d calls open, want %d and none", n, r.c.OpenCalls(), hangups)
	}
	if n := r.ari.count(&r.ari.continues); n != 0 || len(r.in.handedOver()) != 0 {
		t.Errorf("a caller with nothing to say was put through: %d transfers, escalations %v", n, r.in.handedOver())
	}
}

func (r refusedCall) allowHangup() {
	r.ari.mu.Lock()
	defer r.ari.mu.Unlock()
	r.ari.failHangup = false
}

// The caller hears nothing and holds one of few lines until somebody ends the
// call. A new event stream meanwhile must not give them to a coordinator.
func TestARefusedHangUpIsTriedAgain(t *testing.T) {
	refusedHangup(t, func(t *testing.T, r refusedCall) {
		if err := r.c.Adopt(t.Context()); err != nil {
			t.Fatal(err)
		}
		r.allowHangup()
		time.Sleep(hangupRetry)
		r.ends(t, 1)
		time.Sleep(time.Hour)
		r.ends(t, 1)
	})
}

func TestARefusedHangUpIsNotTriedOnACallThatHasLeft(t *testing.T) {
	refusedHangup(t, func(t *testing.T, r refusedCall) {
		r.allowHangup()
		r.ari.mu.Lock()
		r.ari.channels = []ari.Channel{} // the dialplan or another instance has it now
		r.ari.mu.Unlock()
		time.Sleep(hangupRetry)
		r.ends(t, 0)
	})
}

func TestACallThatIsGoneIsNotHungUpAgain(t *testing.T) {
	refusedHangup(t, func(t *testing.T, r refusedCall) {
		r.ari.mu.Lock()
		r.ari.hangupErr = ari.ErrNotInStasis
		r.ari.mu.Unlock()
		time.Sleep(hangupRetry)
		r.ends(t, 0)
	})
}

func TestARefusedHangUpIsGivenUpInTheEnd(t *testing.T) {
	refusedHangup(t, func(t *testing.T, r refusedCall) {
		time.Sleep(10 * time.Minute)
		r.ends(t, 0)
		tries := r.tries.Load()
		time.Sleep(time.Hour)
		if r.tries.Load() != tries || strings.Count(r.logs.String(), "giving up") != 1 {
			t.Errorf("%d more hang-ups tried after the last; log:\n%s", r.tries.Load()-tries, r.logs)
		}
	})
}

func TestAStopHangsUpACallThatWasEnding(t *testing.T) {
	refusedHangup(t, func(t *testing.T, r refusedCall) {
		r.allowHangup()
		r.stop()
		r.ends(t, 1)
	})
}

// Somebody is there after all: they are served, and the end of their call has
// the whole time again.
func TestAKeyDuringTheRetriesIsAnswered(t *testing.T) {
	refusedHangup(t, func(t *testing.T, r refusedCall) {
		if r.in.prompts[0].End {
			return // nothing is asked any more
		}
		r.allowHangup()
		r.c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "ch1", Digit: "1"})
		time.Sleep(hangupRetry + time.Second)
		synctest.Wait()
		if n := r.ari.count(&r.ari.hangups); n != 0 || !slices.Equal(r.in.answered(), []string{"1"}) || r.c.OpenCalls() != 1 {
			t.Errorf("answers %v, hung up %d times, %d calls open", r.in.answered(), n, r.c.OpenCalls())
		}
		// An answered call that falls silent goes to a coordinator, as ever.
		time.Sleep(time.Minute)
		synctest.Wait()
		if n := r.ari.count(&r.ari.continues); n != 1 {
			t.Errorf("put through %d times, want once", n)
		}
	})
}
