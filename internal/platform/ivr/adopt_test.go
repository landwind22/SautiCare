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
	"sautihealth.com/sauti/internal/platform/ari"
)

// foundRig is an answered call of one kind that Asterisk holds.
type foundRig struct {
	ari      *alertARI
	ch       string
	process  func() Outbound // another process that places this kind of call
	first    []string        // what the call says first
	recorded func() int      // how often key 1 was recorded
}

// adopt finds the calls that nobody serves, and serves them.
func adopt(ctx context.Context, o Outbound) error {
	serve, err := o.Adopt(ctx)
	if err == nil {
		serve(ctx)
	}
	return err
}

// foundRigs runs f for each kind of call with a menu (ADR-0069).
func foundRigs(t *testing.T, f func(t *testing.T, r foundRig)) {
	t.Helper()
	out := func(a AlertARI) Outbound {
		return Outbound{ARI: a, App: "sauti-alerts", Log: slog.New(slog.DiscardHandler)}
	}
	menuRigs(t, func(t *testing.T, r menuRig) {
		var args []string
		var process func() Outbound
		switch c := r.calls.(type) {
		case *ForwardCalls:
			c.live.forget() // the process that answered the call has ended
			args = []string{"forward", uuid.NewV7().String(), "hc_test_1"}
			process = func() Outbound {
				o := out(r.ari)
				var err error
				if o.Forwards, err = NewForwardCalls(c.c); err != nil {
					t.Fatal(err)
				}
				return o
			}
		case *CoordinatorCalls:
			c.live.forget()
			args = r.ari.args[0]
			process = func() Outbound {
				o := out(r.ari)
				var err error
				if o.Coordinator, err = NewCoordinatorCalls(c.c); err != nil {
					t.Fatal(err)
				}
				return o
			}
		case *DeskCalls:
			c.live.forget()
			args = []string{"ems-desk", c.c.Store.(*deskStore).id.String()}
			process = func() Outbound {
				o := out(r.ari)
				var err error
				if o.Desk, err = NewDeskCalls(c.c); err != nil {
					t.Fatal(err)
				}
				return o
			}
		}
		r.ari.channels = []ari.Channel{{ID: r.ch, App: "sauti-alerts", Args: args, Up: true}}
		f(t, foundRig{ari: r.ari, ch: r.ch, process: process, first: r.ari.played()[0], recorded: r.acked})
	})
	t.Run("alert", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, a, st := alertRig(t, false)
			ch := answer(t, c, a, st)
			c.forget()
			a.channels = []ari.Channel{{ID: ch, App: "sauti-alerts", Args: a.args[0], Up: true}}
			f(t, foundRig{ari: a, ch: ch, first: a.played()[0], recorded: func() int { return st.accepted }, process: func() Outbound {
				o := out(a)
				var err error
				if o.Alerts, err = NewAlertCalls(c.c); err != nil {
					t.Fatal(err)
				}
				return o
			}})
		})
	})
}

// The process that served an answered call has ended. The next leader begins
// the call again, and hears its keys. A call that it serves already is left as
// it is, whether Asterisk's list or its event comes first.
func TestAnAnsweredCallIsServedByTheNextLeader(t *testing.T) {
	foundRigs(t, func(t *testing.T, r foundRig) {
		next := r.process()
		for range 2 {
			if err := adopt(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			next.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: r.ch, Args: r.ari.channels[0].Args})
		}
		if p := r.ari.played(); len(p) != 2 || !slices.Equal(p[1], r.first) || r.ari.pbs[0] == r.ari.pbs[1] {
			t.Fatalf("played %v as %v, want the message once more under a name of its own", p, r.ari.pbs)
		}
		next.Handle(t.Context(), Event{Type: EventPlaybackStarted, ChannelID: r.ch, PlaybackID: r.ari.pbs[1]})
		next.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: r.ch, Digit: "1"})
		r.ari.finish(t, next, r.ch)
		if r.recorded() != 1 || r.ari.hangups(r.ch) != 1 {
			t.Fatalf("recorded %d, hung up %d", r.recorded(), r.ari.hangups(r.ch))
		}
	})
}

// Asterisk goes on with the reasons for a decline that the last leader began, and
// says the alert after them. A key for a reason must not accept the alert.
func TestAReasonOfTheLastLeadersMenuAcceptsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, true)
		ch := answer(t, c, a, st)
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
		begin(t, c, a, ch)
		c.forget()
		a.channels = []ari.Channel{{ID: ch, App: "sauti-alerts", Args: a.args[0], Up: true}}
		next, err := NewAlertCalls(c.c)
		if err != nil {
			t.Fatal(err)
		}
		if err := adopt(t.Context(), Outbound{ARI: a, App: "sauti-alerts", Alerts: next, Log: slog.New(slog.DiscardHandler)}); err != nil {
			t.Fatal(err)
		}
		next.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"}) // "carrying a passenger"
		if st.accepted != 0 || len(st.declined) != 0 {
			t.Fatalf("accepted %d, declined %v", st.accepted, st.declined)
		}
		begin(t, next, a, ch)
		next.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if st.accepted != 1 {
			t.Fatal("the alert that has begun takes no key")
		}
	})
}

// A process whose term has ended leads again later: it serves the call that it
// had forgotten.
func TestALeaderServesTheCallsItLeftBehind(t *testing.T) {
	foundRigs(t, func(t *testing.T, r foundRig) {
		p := r.process()
		term, end := context.WithCancel(t.Context())
		if err := adopt(term, p); err != nil {
			t.Fatal(err)
		}
		end()
		p.Forget()
		if err := adopt(t.Context(), p); err != nil { // in the same moment
			t.Fatal(err)
		}
		if played, _ := r.ari.names(); len(played) != 3 || played[1] == played[2] {
			t.Fatalf("played %v: the end of the one before would be taken for the end of this one", played)
		}
		after(time.Hour) // nobody presses a key: the call ends
		if n := r.ari.hangups(r.ch); len(r.ari.played()) != 5 || n != 1 {
			t.Fatalf("plays %d hangups %d", len(r.ari.played()), n)
		}
	})
}

// The leader ended after key 1 was recorded, and before the call said so. The
// next one does not ask for it again: the call says that it is recorded, and ends.
func TestWhatTheLastLeaderRecordedIsNotAskedAgain(t *testing.T) {
	foundRigs(t, func(t *testing.T, r foundRig) {
		last := r.process()
		if last.Alerts != nil {
			return // TestAnAlertThatHasItsAnswerIsNotSaidAsLive
		}
		if err := adopt(t.Context(), last); err != nil {
			t.Fatal(err)
		}
		last.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: r.ch, Digit: "1"})
		last.Forget()
		said := r.ari.played()
		next := r.process()
		if err := adopt(t.Context(), next); err != nil {
			t.Fatal(err)
		}
		if p := r.ari.played(); len(p) != len(said)+1 || !slices.Equal(p[len(said)], said[len(said)-1]) || slices.Equal(p[len(said)], r.first) {
			t.Fatalf("heard %v, want only the end once more", p[len(said):])
		}
		r.ari.finish(t, next, r.ch)
		if r.recorded() != 1 || r.ari.hangups(r.ch) != 1 {
			t.Fatalf("recorded %d, hung up %d", r.recorded(), r.ari.hangups(r.ch))
		}
	})
}

// The event stream drops while found calls are being served. The rest of them
// wait for the next look: the leader has to take the stream again first.
func TestFoundCallsWaitForTheNextLookWhenTheStreamDrops(t *testing.T) {
	foundRigs(t, func(t *testing.T, r foundRig) {
		o := r.process()
		serve, err := o.Adopt(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		stream, drop := context.WithCancel(t.Context())
		drop()
		serve(stream)
		if n := len(r.ari.played()); n != 1 {
			t.Fatalf("%d messages without a stream, want only the last leader's", n)
		}
		if err := adopt(t.Context(), o); err != nil || len(r.ari.played()) != 2 {
			t.Fatalf("%v, %d messages after the next look", err, len(r.ari.played()))
		}
	})
}

// What is not an answered outbound call is left alone, and so is all of it
// until Asterisk answers.
func TestOnlyAnsweredOutboundCallsAreServed(t *testing.T) {
	a := &alertARI{failList: 1}
	id := uuid.NewV7().String()
	a.channels = []ari.Channel{
		{ID: "ringing", App: "sauti-alerts", Args: []string{"forward", id, "hc_test_1"}},
		{ID: "bridge", App: "sauti-alerts", Args: []string{"bridge"}, Up: true},
		{ID: "leg", App: "sauti-alerts", Args: []string{"bridge-leg", id}, Up: true},
		{ID: "report", App: "sauti-ivr", Args: []string{"forward", id, "hc_test_1"}, Up: true},
		{ID: "elsewhere", Up: true},
		{ID: "nobody-knows", App: "sauti-alerts", Args: []string{"forward", id, "hc_test_1"}, Up: true},
	}
	o := Outbound{ARI: a, App: "sauti-alerts", Log: slog.New(slog.DiscardHandler)} // calls no health centre
	if err := adopt(t.Context(), o); err == nil || len(a.hungUp) != 0 {
		t.Fatalf("%v, hung up %v", err, a.hungUp)
	}
	if err := adopt(t.Context(), o); err != nil || !slices.Equal(a.hungUp, []string{"nobody-knows"}) {
		t.Fatalf("%v, hung up %v", err, a.hungUp)
	}
}

// Both tiers have answered an escalation when the leader changes. The one that
// acknowledges it ends the other's call, and until then the line is in use.
func TestTheNextLeaderKnowsBothTiersOfAnEscalation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inc := uuid.NewV7()
		a, cs := &alertARI{}, &coordStore{calls: []dispatch.CoordinatorCall{escalation(2)}, acked: map[uuid.UUID]int64{}}
		k, err := NewCoordinatorCalls(CoordinatorCallsConfig{ARI: a, Store: cs, Endpoint: "PJSIP/coordinators"})
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"escalation", inc.String(), "9", reasonPairs([]string{"no_eligible_responder"}, []string{"vht"}), "1234567894"}
		a.channels = []ari.Channel{{ID: "line", App: "sauti-alerts", Args: args, Up: true},
			{ID: "second", App: "sauti-alerts", Args: append(slices.Clone(args), backupArg), Up: true}}
		if err := adopt(t.Context(), Outbound{ARI: a, App: "sauti-alerts", Coordinator: k, Log: slog.New(slog.DiscardHandler)}); err != nil {
			t.Fatal(err)
		}
		if n, _ := k.RunOnce(t.Context()); n != 0 {
			t.Fatal("the line was rung while a coordinator talks on it")
		}
		k.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: "second", Digit: "1"})
		if cs.acked[inc] != 9 || a.hangups("line") != 1 || a.hangups("second") != 0 {
			t.Fatalf("acknowledged %v, hung up %v", cs.acked, a.hungUp)
		}
	})
}

// The leader ended just after a coordinator pressed 1, before the call said so or
// the other tier's phone was told. The next one does not say an escalation as
// open that somebody has: it says that it is acknowledged, and ends the call. If
// the store does not tell, the call begins again.
func TestAnEscalationAcknowledgedBeforeIsNotSaidAsOpen(t *testing.T) {
	for name, tc := range map[string]struct {
		acked int64
		err   error
		known bool
	}{"this one": {9, nil, true}, "a later one": {12, nil, true}, "an earlier one": {8, nil, false}, "the store does not tell": {9, errors.New("db down"), false}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				inc := uuid.NewV7()
				a, cs := &alertARI{}, &coordStore{acked: map[uuid.UUID]int64{inc: tc.acked}, failKnown: tc.err}
				k, err := NewCoordinatorCalls(CoordinatorCallsConfig{ARI: a, Store: cs, Endpoint: "PJSIP/coordinators"})
				if err != nil {
					t.Fatal(err)
				}
				a.channels = []ari.Channel{{ID: "line", App: "sauti-alerts", Up: true,
					Args: []string{"escalation", inc.String(), "9", reasonPairs([]string{"no_eligible_responder"}, []string{"vht"}), "1234567894"}}}
				if err := adopt(t.Context(), Outbound{ARI: a, App: "sauti-alerts", Coordinator: k, Log: slog.New(slog.DiscardHandler)}); err != nil {
					t.Fatal(err)
				}
				closing := []string{"sauti/en/escalation-acknowledged"}
				if p := a.played(); len(p) != 1 || slices.Equal(p[0], closing) != tc.known {
					t.Fatalf("heard %v, want only the end: %v", p, tc.known)
				}
				a.finish(t, k, "line")
				after(time.Second)
				if hung := a.hangups("line") == 1; hung != tc.known {
					t.Fatalf("hung up: %v, want %v", hung, tc.known)
				}
			})
		})
	}
}

// Asterisk does not say which calls it holds, so a coordinator may be on the
// line about another incident. It is not rung until Asterisk has said so, or
// until lineUnknownFor has passed: then ringing twice is the smaller harm.
func TestALineThatMayBeInUseIsNotRungAtOnce(t *testing.T) {
	for name, fails := range map[string]int{"Asterisk answers the second time": 1, "it never answers": 100} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, cs := &alertARI{failList: fails}, &coordStore{calls: []dispatch.CoordinatorCall{escalation(2)}, acked: map[uuid.UUID]int64{}}
				k, err := NewCoordinatorCalls(CoordinatorCallsConfig{ARI: a, Store: cs, Endpoint: "PJSIP/coordinators"})
				if err != nil {
					t.Fatal(err)
				}
				o := Outbound{ARI: a, App: "sauti-alerts", Coordinator: k, Log: slog.New(slog.DiscardHandler)}
				began := time.Now()
				for range 100 {
					adopted := adopt(t.Context(), o) == nil
					n, _ := k.RunOnce(t.Context())
					if waited := time.Since(began); (n == 1) != (adopted || waited >= lineUnknownFor) {
						t.Fatalf("rang %d after %s, Asterisk has answered: %v", n, waited, adopted)
					}
					if n == 1 {
						return
					}
					after(time.Second)
				}
				t.Fatal("the line was never rung")
			})
		})
	}
}

// lineRig is a coordinator line with one more escalation due, and Asterisk's
// list of the calls that it holds.
func lineRig(t *testing.T, cs *coordStore) (Outbound, *CoordinatorCalls, *alertARI, []string) {
	t.Helper()
	a := &alertARI{}
	cs.calls, cs.acked = []dispatch.CoordinatorCall{escalation(1), escalation(2)}, map[uuid.UUID]int64{}
	k, err := NewCoordinatorCalls(CoordinatorCallsConfig{ARI: a, Store: cs, Endpoint: "PJSIP/coordinators"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := k.RunOnce(t.Context()); n != 1 || err != nil {
		t.Fatalf("rang %d %v", n, err)
	}
	a.channels = []ari.Channel{{ID: "out-1", App: "sauti-alerts", Args: a.args[0], Up: true}}
	return Outbound{ARI: a, App: "sauti-alerts", Coordinator: k, Log: slog.New(slog.DiscardHandler)}, k, a, a.args[0]
}

// Asterisk names a call that the last leader placed. Its line is held from then
// on, however long it takes until the call is served. A call that is gone by then
// holds it no longer, nor does one that is never served, once the event stream
// is back. A call to the backup line holds none.
func TestAFoundCallHoldsItsLineBeforeItIsServed(t *testing.T) {
	for name, tc := range map[string]struct {
		ours, backup bool // this process placed the call; the call is to the backup line
		waited       time.Duration
		then         func(ctx context.Context, k *CoordinatorCalls, serve func(context.Context))
		want         int
	}{
		"at once":     {want: 0},
		"served late": {waited: time.Hour, want: 0},
		"gone when it is served": {then: func(ctx context.Context, _ *CoordinatorCalls, serve func(context.Context)) {
			serve(ctx)
		}, want: 1},
		"gone before it is served": {then: func(ctx context.Context, k *CoordinatorCalls, _ func(context.Context)) {
			k.Handle(ctx, Event{Type: EventStasisEnd, ChannelID: "out-1"})
		}, want: 1},
		"gone, and never served": {then: func(ctx context.Context, k *CoordinatorCalls, _ func(context.Context)) {
			k.reconcile(ctx)
		}, want: 1},
		"the backup line":        {backup: true, want: 1},
		"placed by this process": {ours: true, waited: time.Hour, want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o, k, a, _ := lineRig(t, &coordStore{})
				if !tc.ours {
					k.freeLine("out-1")
				}
				if tc.backup {
					a.channels[0].Args = append(slices.Clone(a.channels[0].Args), backupArg)
				}
				serve, err := o.Adopt(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				after(tc.waited)
				if tc.then != nil {
					a.set(func() { a.gone = map[string]bool{"out-1": true} })
					tc.then(t.Context(), k, serve)
				}
				if n, err := k.RunOnce(t.Context()); n != tc.want || err != nil {
					t.Fatalf("rang %d %v, want %d", n, err, tc.want)
				}
			})
		})
	}
}

// Asterisk lists a call just before Sauti hangs up on it, and its end is never
// reported. The call is over, so its line is free.
func TestACallListedJustBeforeItsEndHoldsNoLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o, k, a, args := lineRig(t, &coordStore{})
		k.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "out-1", Args: args})
		k.live.run.Lock()
		k.live.calls["out-1"].until = time.Now()
		k.live.run.Unlock()
		for a.hangups("out-1") == 0 { // the last moment of its silence
			after(time.Second)
		}
		if err := adopt(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if n, _ := k.RunOnce(t.Context()); n != 1 {
			t.Fatal("the line is held by a call that is over")
		}
	})
}

// Asterisk's list and the call's own event come at the same time, and the
// database is slow. The call is served once, and nobody hangs up on it because
// the second look at the database failed.
func TestACallFoundWhileItsEventIsHandledIsServedOnce(t *testing.T) {
	a, reading := &alertARI{}, make(chan struct{})
	fs := &forwardStore{claimed: map[string]bool{}, slowReads: 1, reading: reading}
	fc, err := NewForwardCalls(ForwardCallsConfig{ARI: a, Store: fs, Dial: "PJSIP/{number}@sauti-trunk", Gazetteer: gazetteer(t),
		OpTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"forward", uuid.NewV7().String(), "hc_test_1"}
	a.channels = []ari.Channel{{ID: "fwd-1", App: "sauti-alerts", Args: args, Up: true}}
	o := Outbound{ARI: a, App: "sauti-alerts", Forwards: fc, Log: slog.New(slog.DiscardHandler)}
	served := make(chan struct{})
	go func() {
		defer close(served)
		o.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "fwd-1", Args: args})
	}()
	<-reading // the event's handling asks the database
	if err := adopt(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	<-served
	if n := len(a.played()); n != 1 || a.hangups("fwd-1") != 0 {
		t.Fatalf("plays %d hangups %d", n, a.hangups("fwd-1"))
	}
}

// Asterisk refuses the first words of a call that was answered. They are tried
// again: the person who picked up does not stay in silence.
func TestAnAnsweredCallWhoseFirstWordsFailIsTriedAgain(t *testing.T) {
	foundRigs(t, func(t *testing.T, r foundRig) {
		r.ari.set(func() { r.ari.failPlay, r.ari.failAnswer = true, true })
		o := r.process()
		o.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: r.ch, Args: r.ari.channels[0].Args})
		before := len(r.ari.played())
		r.ari.set(func() { r.ari.failPlay, r.ari.failAnswer = false, false })
		after(menuWait)
		if p := r.ari.played(); len(p) != before+1 || !slices.Equal(p[before], r.first) {
			t.Fatalf("%d prompts after Asterisk works again, want one more", len(p)-before)
		}
	})
}

// The term ends while the database is asked what an answered call is about. The
// call is left for the next leader; without the end of the term, it is hung up
// rather than left silent.
func TestAnAnsweredCallIsNotHungUpBecauseTheTermEnded(t *testing.T) {
	for _, kind := range []string{"alert", "forward"} {
		for _, ends := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				c, a, st := alertRig(t, false)
				st.hangRead = true
				o := Outbound{ARI: a, Alerts: c}
				args := []string{"alert", uuid.NewV7().String()}
				if kind == "forward" {
					f, err := NewForwardCalls(ForwardCallsConfig{ARI: a, Store: &forwardStore{slowRead: true}, Dial: "PJSIP/{number}@sauti-trunk", Gazetteer: gazetteer(t)})
					if err != nil {
						t.Fatal(err)
					}
					o, args = Outbound{ARI: a, Forwards: f}, []string{"forward", uuid.NewV7().String(), "hc_test_1"}
				}
				term, end := context.WithCancel(t.Context())
				if ends {
					time.AfterFunc(time.Second, end)
				}
				handle, wait := o.Lanes(term) // the read ends within the time that a key still has
				handle(Event{Type: EventStasisStart, ChannelID: "ch-1", Args: args})
				wait()
				end()
				if n := a.hangups("ch-1"); (n == 0) != ends {
					t.Errorf("%s, the term ended %v: %d hang-ups", kind, ends, n)
				}
			})
		}
	}
}
