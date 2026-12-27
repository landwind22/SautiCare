package ivr

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
)

// menuRig is an answered call of one kind that says a menu: 1 acknowledges,
// 3 repeats. Forwarding and coordinator calls follow the same rules (ADR-0069).
type menuRig struct {
	ch     string
	calls  interface{ Handle(context.Context, Event) }
	ari    *alertARI
	acked  func() int
	refuse func(err error) // the store refuses the next acknowledgements
	closed string          // the closing prompt
}

// menuRigs answers a call of each kind and runs f on it in fake time.
func menuRigs(t *testing.T, f func(t *testing.T, r menuRig)) {
	t.Helper()
	t.Run("forward", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a, fs := &alertARI{}, &forwardStore{claimed: map[string]bool{}}
			fc, err := NewForwardCalls(ForwardCallsConfig{ARI: a, Store: fs, Dial: "PJSIP/{number}@sauti-trunk", Gazetteer: gazetteer(t)})
			if err != nil {
				t.Fatal(err)
			}
			fc.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "fwd-1", Args: []string{"forward", uuid.NewV7().String(), "hc_test_1"}})
			f(t, menuRig{ch: "fwd-1", calls: fc, ari: a, acked: func() int { return len(fs.acked) }, refuse: func(err error) { fs.failAck = err },
				closed: "sauti/en/forward-acknowledged"})
		})
	})
	t.Run("coordinator", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a, cs := &alertARI{}, &coordStore{calls: []dispatch.CoordinatorCall{escalation(1)}, acked: map[uuid.UUID]int64{}}
			cc, err := NewCoordinatorCalls(CoordinatorCallsConfig{ARI: a, Store: cs, Endpoint: "PJSIP/coordinators"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cc.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			cc.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "out-1", Args: a.args[0]})
			f(t, menuRig{ch: "out-1", calls: cc, ari: a, acked: func() int { return len(cs.acked) }, refuse: func(err error) { cs.failAck = err },
				closed: "sauti/en/escalation-acknowledged"})
		})
	})
}

func (r menuRig) press(t *testing.T, digit string) {
	t.Helper()
	r.calls.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: r.ch, Digit: digit})
}

// after lets d pass.
func after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// F-29 (ADR-0029 rule 2): 10 s of silence after the menu bring it back, twice
// at most; then the call ends with nothing acknowledged.
func TestAMenuIsHeardAgainThenTheCallEnds(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		first := r.ari.played()[0]
		for hearing := 2; hearing <= 3; hearing++ {
			after(25 * time.Second) // the menu plays
			r.ari.finish(t, r.calls, r.ch)
			after(menuWait - time.Second)
			if n := len(r.ari.played()); n != hearing-1 {
				t.Fatalf("heard %d times 9 s after the menu, want %d", n, hearing-1)
			}
			after(time.Second)
			if p := r.ari.played(); len(p) != hearing || !slices.Equal(p[hearing-1], first) {
				t.Fatalf("plays %v, want the menu heard %d times", p, hearing)
			}
		}
		after(5 * time.Second)
		r.ari.finish(t, r.calls, r.ch)
		after(menuWait)
		if len(r.ari.played()) != 3 || r.ari.hangups(r.ch) != 1 || r.acked() != 0 {
			t.Fatalf("plays %d hangups %d acknowledged %d", len(r.ari.played()), r.ari.hangups(r.ch), r.acked())
		}
	})
}

// F-29: a silent call frees the coordinator line for the next escalation.
func TestASilentCallFreesTheCoordinatorLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, cs := &alertARI{}, &coordStore{calls: []dispatch.CoordinatorCall{escalation(1), escalation(2)}, acked: map[uuid.UUID]int64{}}
		cc, err := NewCoordinatorCalls(CoordinatorCallsConfig{ARI: a, Store: cs, Endpoint: "PJSIP/coordinators"})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = cc.RunOnce(t.Context())
		cc.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "out-1", Args: a.args[0]})
		for range 1 + menuReplays {
			if n, _ := cc.RunOnce(t.Context()); n != 0 {
				t.Fatal("the line was rung during an answered call")
			}
			a.finish(t, cc, "out-1")
			after(menuWait)
		}
		if n, _ := cc.RunOnce(t.Context()); n != 1 || a.hangups("out-1") != 1 {
			t.Fatalf("rang %d, hung up %d: want the next escalation on the freed line", n, a.hangups("out-1"))
		}
	})
}

// F-28: an acknowledgement the store refuses brings the menu back at once,
// and the key can be pressed again.
func TestARefusedAcknowledgementBringsTheMenuBack(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		first := r.ari.played()[0]
		r.refuse(errors.New("store down"))
		r.press(t, "1")
		if p := r.ari.played(); len(p) != 2 || !slices.Equal(p[1], first) || r.ari.hangups(r.ch) != 0 {
			t.Fatalf("plays %v after a refused acknowledgement, want the menu again", p)
		}
		r.refuse(nil)
		r.press(t, "1")
		if p := r.ari.played(); r.acked() != 1 || !slices.Equal(p[len(p)-1], []string{r.closed}) {
			t.Fatalf("acknowledged %d plays %v", r.acked(), p)
		}
		r.ari.finish(t, r.calls, r.ch)
		if r.ari.hangups(r.ch) != 1 {
			t.Fatal("the call stayed open after its closing prompt")
		}
	})
}

// F-28: a store that hangs uses up the key's deadline; the menu is said on one
// of its own.
func TestAnAcknowledgementThatTimesOutBringsTheMenuBack(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.refuse(errStoreHangs)
		r.press(t, "1")
		if n := len(r.ari.played()); n != 2 {
			t.Fatalf("plays %d after the timed-out acknowledgement, want the menu again", n)
		}
	})
}

// Key 3 is input: silence after it brings the menu back twice more.
func TestAKeyStartsTheHearingsAgain(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.ari.finish(t, r.calls, r.ch)
		after(menuWait) // the first replay
		r.press(t, "3")
		for range menuReplays {
			r.ari.finish(t, r.calls, r.ch)
			after(menuWait)
		}
		if n := len(r.ari.played()); n != 5 || r.ari.hangups(r.ch) != 0 {
			t.Fatalf("plays %d hangups %d, want five hearings and an open call", n, r.ari.hangups(r.ch))
		}
	})
}

// ADR-0029 rule 2's backstop: a call whose prompts' end events are all lost
// still says the menu again and then ends.
func TestALostEndOfAMenuStillEndsTheCall(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		after(menuPromptMax + menuWait)
		if n := len(r.ari.played()); n != 2 {
			t.Fatalf("plays %d after a lost end, want the menu again", n)
		}
		after(2 * (menuPromptMax + menuWait))
		if n := r.ari.hangups(r.ch); n != 1 || r.acked() != 0 {
			t.Fatalf("hangups %d acknowledged %d", n, r.acked())
		}
	})
}

// A menu that cannot start sends no end event: it is tried again, and the call
// still ends.
func TestAMenuThatCannotPlayStillEndsTheCall(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.ari.mu.Lock()
		r.ari.failPlay = true
		r.ari.mu.Unlock()
		r.press(t, "3")
		after(menuWait * (1 + menuReplays))
		if n := r.ari.hangups(r.ch); n != 1 {
			t.Fatalf("hangups %d: the call stayed open", n)
		}
	})
}

// A hang-up Asterisk refuses is tried again, so a silent call does not hold the
// coordinator line until the process restarts.
func TestARefusedHangUpOfASilentCallIsTriedAgain(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.ari.refuseHangup(r.ch, true)
		for range 1 + menuReplays {
			r.ari.finish(t, r.calls, r.ch)
			after(menuWait)
		}
		r.ari.refuseHangup(r.ch, false)
		after(hangupRetry)
		if n := r.ari.hangups(r.ch); n != 1 {
			t.Fatalf("hangups %d after Asterisk took it", n)
		}
	})
}

// A process that no longer leads cannot hear a key: it says nothing more and
// ends the call, which the next leader does not know.
func TestACallOfAnEndedTermIsHungUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, cs := &alertARI{}, &coordStore{calls: []dispatch.CoordinatorCall{escalation(1)}, acked: map[uuid.UUID]int64{}}
		cc, err := NewCoordinatorCalls(CoordinatorCallsConfig{ARI: a, Store: cs, Endpoint: "PJSIP/coordinators"})
		if err != nil {
			t.Fatal(err)
		}
		term, end := context.WithCancel(t.Context())
		_, _ = cc.RunOnce(term)
		cc.Handle(term, Event{Type: EventStasisStart, ChannelID: "out-1", Args: a.args[0]})
		cc.Handle(term, Event{Type: EventPlaybackFinished, ChannelID: "out-1", PlaybackID: "out-1-c1"})
		end()
		after(menuWait)
		if n := len(a.played()); n != 1 || a.hangups("out-1") != 1 {
			t.Fatalf("plays %d hangups %d after the term ended", n, a.hangups("out-1"))
		}
	})
}
