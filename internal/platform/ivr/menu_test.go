package ivr

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
)

// menuRig is an answered call of one kind that says a menu: 1 acknowledges,
// 3 repeats. Forwarding, coordinator and 912 desk calls follow the same rules
// (ADR-0069).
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
	t.Run("912 desk", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d, a, st := desk(t, gazetteer(t))
			d.live.limit = DefaultNoInput // as the others
			d.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "desk-1", Args: []string{"ems-desk", st.id.String()}})
			f(t, menuRig{ch: "desk-1", calls: d, ari: &a.alertARI, acked: func() int { return st.count(incident.FlagDeskSeen) },
				refuse: func(err error) { st.broke = err }, closed: "sauti/en/ems-desk-confirmed"})
		})
	})
}

// live is the running calls of a rig.
func (r menuRig) live() *menuCalls {
	switch c := r.calls.(type) {
	case *ForwardCalls:
		return c.live
	case *CoordinatorCalls:
		return c.live
	default:
		return r.calls.(*DeskCalls).live
	}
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

// A key waits behind a slow event when the menu ends the call. It was pressed
// before the hang-up, so it counts.
func TestAKeyThatWaitsWhenTheMenuEndsStillCounts(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		after(DefaultNoInput)
		if r.ari.hangups(r.ch) != 1 || r.acked() != 0 {
			t.Fatalf("hangups %d acknowledged %d", r.ari.hangups(r.ch), r.acked())
		}
		r.ari.set(func() { r.ari.gone = map[string]bool{r.ch: true} }) // Asterisk has ended it
		r.press(t, "1")
		if r.acked() != 1 {
			t.Error("the key is lost")
		}
		r.calls.Handle(t.Context(), Event{Type: EventStasisEnd, ChannelID: r.ch})
		r.press(t, "1")
		after(DefaultNoInput)
		if r.ari.hangups(r.ch) != 1 || r.acked() != 1 {
			t.Errorf("after the call has ended: hangups %d acknowledged %d", r.ari.hangups(r.ch), r.acked())
		}
	})
}

// The end of a call that Sauti hung up on is never reported. The call is
// forgotten after a while, with no second hang-up.
func TestACallThatSautiEndedIsForgotten(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		for r.ari.hangups(r.ch) == 0 {
			after(time.Second)
		}
		after(menuWait)
		if n := len(r.live().calls); n != 0 || r.ari.hangups(r.ch) != 1 {
			t.Fatalf("%d calls held, %d hang-ups", n, r.ari.hangups(r.ch))
		}
	})
}

// The call is over, and its key still waits behind slow events of other calls. It
// is not forgotten before the key has had its turn.
func TestACallIsNotForgottenWhileItsKeyWaits(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.live().waiting.Add(1)
		after(time.Hour)
		if r.ari.hangups(r.ch) != 1 {
			t.Fatalf("%d hang-ups of a silent call", r.ari.hangups(r.ch))
		}
		r.press(t, "1")
		if r.acked() != 1 {
			t.Fatal("the key is lost")
		}
		r.live().waiting.Add(-1)
		after(time.Minute)
		if n := len(r.live().calls); n != 0 {
			t.Fatalf("%d calls held with nothing waiting", n)
		}
	})
}

// Lanes knows of each event that is not handled yet, also of the one that is
// being handled.
func TestLanesCountsWhatWaits(t *testing.T) {
	f, err := NewForwardCalls(ForwardCallsConfig{ARI: &alertARI{}, Store: &forwardStore{}, Dial: "PJSIP/{number}@sauti-trunk", Gazetteer: gazetteer(t)})
	if err != nil {
		t.Fatal(err)
	}
	handle, wait := Outbound{Forwards: f}.Lanes(t.Context())
	f.live.run.Lock() // the first one takes long
	for range 3 {
		handle(Event{Type: EventDTMF, ChannelID: "gone", Digit: "1"})
	}
	if n := f.live.waiting.Load(); n != 3 {
		t.Errorf("%d events wait, want 3", n)
	}
	f.live.run.Unlock()
	wait()
	if n := f.live.waiting.Load(); n != 0 {
		t.Errorf("%d events wait after all are handled", n)
	}
}

// Asterisk cannot play the prompt and refuses the hang-up. Only the hang-up is
// tried again: nobody can hear the prompt.
func TestAPromptThatFailedIsNotPlayedAgain(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.ari.refuseHangup(r.ch, true)
		r.calls.Handle(t.Context(), Event{Type: EventPlaybackFinished, ChannelID: r.ch, PlaybackID: r.ari.pbs[0], PlaybackState: playbackFailed})
		after(hangupRetry)
		r.press(t, "3")
		after(hangupRetry)
		r.ari.refuseHangup(r.ch, false)
		after(hangupRetry)
		if len(r.ari.played()) != 1 || r.ari.hangups(r.ch) != 1 {
			t.Fatalf("plays %d hangups %d", len(r.ari.played()), r.ari.hangups(r.ch))
		}
	})
}

// Asterisk refuses to end a silent call, and then somebody presses 3. When the
// call is silent again, its end is tried for as long as the first time.
func TestAKeyGivesTheHangUpAllItsTriesAgain(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		silence := func() {
			for range 1 + menuReplays {
				r.ari.finish(t, r.calls, r.ch)
				after(menuWait)
			}
		}
		r.ari.refuseHangup(r.ch, true)
		silence()
		for began := time.Now(); time.Since(began) < hangupGiveUp; silence() {
			r.press(t, "3")
		}
		r.ari.refuseHangup(r.ch, false)
		after(hangupRetry)
		if n := r.ari.hangups(r.ch); n != 1 {
			t.Fatalf("%d hang-ups, want 1", n)
		}
	})
}

// Key 1 still counts on a call whose message could not be played, and also when
// it is refused, the call ends.
func TestKeyOneCountsOnACallWhosePromptFailed(t *testing.T) {
	for _, refused := range []error{nil, errors.New("store down")} {
		menuRigs(t, func(t *testing.T, r menuRig) {
			r.ari.refuseHangup(r.ch, true)
			r.calls.Handle(t.Context(), Event{Type: EventPlaybackFinished, ChannelID: r.ch, PlaybackID: r.ari.pbs[0], PlaybackState: playbackFailed})
			r.ari.refuseHangup(r.ch, false)
			r.refuse(refused)
			r.press(t, "1")
			after(menuPromptMax + 2*menuWait)
			said, acked := 2, 1 // the menu and the closing words
			if refused != nil {
				said, acked = 1, 0
			}
			if len(r.ari.played()) != said || r.acked() != acked || r.ari.hangups(r.ch) != 1 {
				t.Fatalf("refused %v: plays %d, acknowledged %d, hangups %d", refused, len(r.ari.played()), r.acked(), r.ari.hangups(r.ch))
			}
		})
	}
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

// Asterisk takes the whole time of a request to stop the menu, and the key still
// counts.
func TestASlowStopDoesNotTakeTheAcknowledgement(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.ari.stop = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		r.press(t, "1")
		if p := r.ari.played(); r.acked() != 1 || !slices.Equal(p[len(p)-1], []string{r.closed}) || r.ari.hangups(r.ch) != 0 {
			t.Errorf("acknowledged %d, heard %v", r.acked(), p)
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

// The term ends while a key waits, and the key still counts. What it brings about
// is the next leader's from then on: no timer of this process says a word more or
// hangs up, also in the seconds in which such keys are still taken.
func TestAKeyAfterTheTermArmsNoTimer(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		term, end := context.WithCancel(t.Context())
		end()
		grace := context.WithValue(context.WithoutCancel(term), termKey{}, term) // as Lanes gives it to a key
		r.calls.Handle(grace, Event{Type: EventDTMF, ChannelID: r.ch, Digit: "3"})
		after(time.Hour)
		if n := len(r.ari.played()); n != 2 || r.ari.hangups(r.ch) != 0 {
			t.Fatalf("plays %d hangups %d, want the key's answer and nothing after it", n, r.ari.hangups(r.ch))
		}
	})
}

// The next leader may serve the call already. A prompt that failed as the term
// ended does not hang it up. After key 1 there is nothing left to lose.
func TestTheOldLeaderHangsUpOnlyAnAcknowledgedCall(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		term, end := context.WithCancel(t.Context())
		end()
		grace := context.WithValue(context.WithoutCancel(term), termKey{}, term)
		failed := Event{Type: EventPlaybackFinished, ChannelID: r.ch, PlaybackID: r.ari.pbs[0], PlaybackState: playbackFailed}
		r.calls.Handle(grace, failed)
		if n := r.ari.hangups(r.ch); n != 0 {
			t.Fatalf("hung up %d times a call that the next leader serves", n)
		}
		r.ari.failPlay = true
		r.calls.Handle(grace, Event{Type: EventDTMF, ChannelID: r.ch, Digit: "1"})
		if r.acked() != 1 || r.ari.hangups(r.ch) != 1 {
			t.Fatalf("acknowledged %d hangups %d", r.acked(), r.ari.hangups(r.ch))
		}
	})
	menuRigs(t, func(t *testing.T, r menuRig) { // the incident is over: no leader has anything to say
		term, end := context.WithCancel(t.Context())
		end()
		r.refuse(incident.ErrIllegalTransition)
		r.calls.Handle(context.WithValue(context.WithoutCancel(term), termKey{}, term), Event{Type: EventDTMF, ChannelID: r.ch, Digit: "1"})
		if r.acked() != 0 || r.ari.hangups(r.ch) != 1 {
			t.Fatalf("acknowledged %d hangups %d", r.acked(), r.ari.hangups(r.ch))
		}
	})
}

// Keys 3 and 1 wait when the menu ends. Key 3 finds that the call is over: the
// line is free, and key 1 still counts. The call is forgotten also when its end
// is never reported.
func TestAKeyAfterARepeatThatCannotPlayStillCounts(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.ari.set(func() { r.ari.gone = map[string]bool{r.ch: true} })
		r.press(t, "3")
		if c, ok := r.calls.(*CoordinatorCalls); ok && len(c.busy) != 0 {
			t.Error("the line of a call that is over is held")
		}
		r.press(t, "1")
		if r.acked() != 1 {
			t.Error("the key is lost")
		}
	})
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.ari.set(func() { r.ari.gone = map[string]bool{r.ch: true} })
		r.press(t, "3")
		after(time.Minute)
		if n := len(r.live().calls); n != 0 {
			t.Errorf("%d calls that are over are still held", n)
		}
	})
}

// A process that no longer leads leaves its calls to the next leader: it says
// nothing more, and does not hang up on a person whom that leader serves.
func TestAnOldLeaderLeavesItsCallsToTheNext(t *testing.T) {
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
		after(time.Hour)
		if n := len(a.played()); n != 1 || a.hangups("out-1") != 0 {
			t.Fatalf("plays %d hangups %d after the term ended", n, a.hangups("out-1"))
		}
	})
}

// A message longer than its time limit for one recording is heard to its end:
// each recording that begins starts the wait again.
func TestALongMessageIsNotCutOff(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		pb := r.ari.pbs[0]
		r.calls.Handle(t.Context(), Event{Type: EventPlaybackStarted, ChannelID: r.ch, PlaybackID: pb})
		for range 3 {
			after(menuPromptMax)
			r.calls.Handle(t.Context(), Event{Type: EventPlaybackContinuing, ChannelID: r.ch, PlaybackID: pb})
		}
		if n := len(r.ari.played()); n != 1 || len(r.ari.stopped) != 0 {
			t.Fatalf("plays %d, stopped %v during the first hearing", n, r.ari.stopped)
		}
	})
}

// A recording that is missing: nobody heard what to press, so the call ends.
func TestAMessageThatFailsEndsTheCall(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.calls.Handle(t.Context(), Event{Type: EventPlaybackFinished, ChannelID: r.ch, PlaybackID: r.ari.pbs[0], PlaybackState: playbackFailed})
		if r.ari.hangups(r.ch) != 1 {
			t.Fatal("the call goes on without its message")
		}
	})
}

// Only one message is heard at a time: the one before is stopped, also when
// the answer to its request was lost. Its late end is not the end of the next.
func TestAMessageReplacesTheOneBefore(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.ari.set(func() { r.ari.losePlay = true })
		r.press(t, "3")
		r.ari.set(func() { r.ari.losePlay = false })
		after(menuWait) // Asterisk's answer was lost: the message is tried again
		played, stopped := r.ari.names()
		if len(played) != 3 || !slices.Equal(stopped, played[:2]) {
			t.Fatalf("stopped %v of %v, want the first two", stopped, played)
		}
		r.calls.Handle(t.Context(), Event{Type: EventPlaybackFinished, ChannelID: r.ch, PlaybackID: played[1]})
		after(menuWait)
		if played, _ := r.ari.names(); len(played) != 3 {
			t.Fatalf("%d messages: the end of the one before was taken for the end of this one", len(played))
		}
	})
}

// Asterisk never takes the hang-up: Sauti stops asking.
func TestARefusedHangUpIsNotTriedForEver(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.ari.refuseHangup(r.ch, true)
		after(10 * time.Minute)
		r.ari.mu.Lock()
		before := r.ari.requests
		r.ari.mu.Unlock()
		after(time.Hour)
		r.ari.mu.Lock()
		defer r.ari.mu.Unlock()
		if r.ari.requests != before {
			t.Fatalf("%d more requests", r.ari.requests-before)
		}
	})
}

// The incident ended while the call was open. Its key can never be recorded,
// and the message is no longer true: it is not said again.
func TestACallAboutAnIncidentThatIsOverEnds(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.refuse(fmt.Errorf("store: %w", incident.ErrIllegalTransition))
		r.press(t, "1")
		if n := len(r.ari.played()); n != 1 || r.ari.hangups(r.ch) != 1 || r.acked() != 0 {
			t.Fatalf("plays %d hangups %d acknowledged %d", n, r.ari.hangups(r.ch), r.acked())
		}
	})
}

// The same while Asterisk refuses the hang-up: it is asked again, and nothing is
// said meanwhile.
func TestACallAboutAnIncidentThatIsOverStaysSilentUntilItEnds(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		r.refuse(incident.ErrIllegalTransition)
		r.ari.refuseHangup(r.ch, true)
		r.press(t, "1")
		after(3 * hangupRetry)
		r.ari.refuseHangup(r.ch, false)
		after(hangupRetry)
		if n := len(r.ari.played()); n != 1 || r.ari.hangups(r.ch) != 1 {
			t.Fatalf("plays %d hangups %d", n, r.ari.hangups(r.ch))
		}
	})
}

// A timer that fired while a key was being handled finds that its turn is over.
func TestAStaleTimerSaysNothing(t *testing.T) {
	menuRigs(t, func(t *testing.T, r menuRig) {
		m := r.live()
		st := m.call(r.ch)
		r.press(t, "3")
		m.silent(t.Context(), r.ch, st, st.timerGen-1)
		if n := len(r.ari.played()); n != 2 {
			t.Fatalf("plays %d, want 2", n)
		}
	})
}

// The call has ended, and Sauti did not hear of it: its line is free at once.
func TestACallThatIsGoneFreesItsLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, cs := &alertARI{gone: map[string]bool{}}, &coordStore{calls: []dispatch.CoordinatorCall{escalation(1), escalation(2)}, acked: map[uuid.UUID]int64{}}
		cc, err := NewCoordinatorCalls(CoordinatorCallsConfig{ARI: a, Store: cs, Endpoint: "PJSIP/coordinators"})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = cc.RunOnce(t.Context())
		cc.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "out-1", Args: a.args[0]})
		a.gone["out-1"] = true
		cc.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "out-1", Digit: "3"})
		if n, _ := cc.RunOnce(t.Context()); n != 1 {
			t.Fatal("the line is held by a call that is over")
		}
	})
}
