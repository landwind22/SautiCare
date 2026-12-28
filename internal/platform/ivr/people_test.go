package ivr

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/metrics"
)

// ADR-0073: people and telephones, for the time before messages with 912 are
// agreed.

// value is what a registry exports for one metric.
func value(t *testing.T, reg *metrics.Registry, name string) string {
	t.Helper()
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for line := range strings.Lines(w.Body.String()) {
		if v, ok := strings.CutPrefix(line, name+" "); ok {
			return strings.TrimSpace(v)
		}
	}
	return "absent"
}

// complete runs a call to the end of its report, with the dialplan of today.
func complete(t *testing.T, c *Controller, a *fakeARI, ch string) {
	t.Helper()
	completeWith(t, c, a, ch, BridgeContext, ReturnArg)
}

// completeWith is complete with what the dialplan says of itself.
func completeWith(t *testing.T, c *Controller, a *fakeARI, ch string, args ...string) {
	t.Helper()
	send(t, c, Event{Type: EventStasisStart, ChannelID: ch, CallerNumber: "+256772123456", Args: args})
	for range 2 {
		started(t, c, a, ch)
		send(t, c, key(ch, "1"))
	}
}

// A red caller goes to the fallback, which rings the coordinators, and not to
// the closing message. The call is marked, so that it comes back if nobody
// answers. It is no failure of Sauti, so it is counted apart, and the escalation
// is the one that intake recorded.
func TestARedCallerGoesToACoordinator(t *testing.T) {
	s := &scripted{prompts: prompts(), red: true}
	c, a, _ := newController(t, s)
	reg := metrics.NewRegistry()
	c.opt.HandedOver, c.opt.PutThrough = reg.Counter("handed", ""), reg.Counter("put", "")
	complete(t, c, a, "ch1")
	waitFor(t, "the call to end", func() bool { return c.OpenCalls() == 0 })
	if want := []string{"return ch1", "ref ch1 123 456 7894", "continue ch1"}; !slices.Equal(a.requests(), want) {
		t.Errorf("requests %v, want %v", a.requests(), want)
	}
	if a.playCount() != 2 || a.count(&a.hangups) != 0 || len(s.handedOver()) != 0 {
		t.Errorf("%d prompts, hang-ups %v, hand-overs %v", a.playCount(), a.hangups, s.handedOver())
	}
	if put, handed := value(t, reg, "put"), value(t, reg, "handed"); put != "1" || handed != "0" {
		t.Errorf("put through %s, handed over %s", put, handed)
	}
}

// A dialplan from before ADR-0073 brings no call back, and does not say that it
// does. The caller hears the closing message first, and is then put through.
func TestARedCallerMissesNothingWithAnOlderDialplan(t *testing.T) {
	c, a, _ := newController(t, redReport())
	completeWith(t, c, a, "ch1", BridgeContext)
	pb, sounds := a.lastPlay()
	if a.playCount() != 3 || !slices.Contains(sounds, "sauti/en/complete") || len(a.requests()) != 0 {
		t.Fatalf("%d prompts, the last %v, requests %v", a.playCount(), sounds, a.requests())
	}
	started(t, c, a, "ch1")
	send(t, c, Event{Type: EventPlaybackFinished, ChannelID: "ch1", PlaybackID: pb})
	waitFor(t, "the call to end", func() bool { return c.OpenCalls() == 0 })
	if want := []string{"ref ch1 123 456 7894", "continue ch1"}; !slices.Equal(a.requests(), want) {
		t.Errorf("requests %v, want %v", a.requests(), want)
	}
}

// Whatever Asterisk refuses, a red caller hears the closing message once, and
// goes to a coordinator if there is any way to one.
func TestARedCallerMissesNothingWhateverAsteriskRefuses(t *testing.T) {
	const through = "ch1 sauti-ivr-fallback,s,1"
	closing := func(sounds []string) bool { return slices.Contains(sounds, "sauti/en/complete") }
	for name, tc := range map[string]struct {
		mark, transfer, play bool // refused
		said                 bool // the closing message is asked for
		first, then          []string
		hangups              int // after it
	}{
		"the mark":                       {mark: true, said: true, then: []string{through}},
		"the mark and the message":       {mark: true, play: true, first: []string{through}, then: []string{through}},
		"the transfer":                   {transfer: true, said: true, hangups: 1},
		"the mark and the transfer":      {mark: true, transfer: true, said: true, hangups: 1},
		"the transfer and the message":   {transfer: true, play: true, hangups: 1},
		"the mark, transfer and message": {mark: true, transfer: true, play: true, hangups: 1},
	} {
		c, a, _ := newController(t, redReport())
		a.failRef, a.failContinue = tc.mark, tc.transfer
		if tc.play {
			a.failPlay = closing
		}
		complete(t, c, a, "ch1")
		pb, sounds := a.lastPlay()
		if a.playCount() != 3 || !closing(sounds) || !slices.Equal(a.continues, tc.first) || tc.said && a.count(&a.hangups) != 0 {
			t.Errorf("%s: %d prompts, the last %v, continues %v, hang-ups %v", name, a.playCount(), sounds, a.continues, a.hangups)
		}
		if tc.said {
			started(t, c, a, "ch1")
			send(t, c, Event{Type: EventPlaybackFinished, ChannelID: "ch1", PlaybackID: pb})
		}
		waitFor(t, name+": the call to end", func() bool { return c.OpenCalls() == 0 })
		if a.playCount() != 3 || !slices.Equal(a.continues, tc.then) || a.count(&a.hangups) != tc.hangups {
			t.Errorf("%s, at the end: %d prompts, continues %v, hang-ups %v", name, a.playCount(), a.continues, a.hangups)
		}
	}
}

// Asterisk never says that the closing message is over. The caller who is still
// to be put through goes to a coordinator then, and is not cut off.
func TestARedCallerIsPutThroughAlsoIfTheMessageNeverEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, _ := newController(t, redReport())
		a.failRef, a.channels = true, []ari.Channel{{ID: "ch1", App: "sauti-ivr"}}
		c.opt.NoInput = 15 * time.Second
		complete(t, c, a, "ch1")
		time.Sleep(c.opt.PromptMax + c.opt.NoInput)
		synctest.Wait()
		if len(a.continues) != 1 || a.count(&a.hangups) != 0 {
			t.Errorf("continues %v, hang-ups %v", a.continues, a.hangups)
		}
	})
}

func redReport() *scripted { return &scripted{prompts: prompts(), red: true} }

// The fallback brings back a caller whom nobody answered. They hear the closing
// message with the reference, and the call ends after it. No question is asked
// again, and no key does anything.
func TestAnUnansweredCallerHearsTheClosingMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		s    *scripted
		want string
	}{
		"a finished report": {redReport(), "sauti/en/complete"},
		"nothing to say":    {&scripted{prompts: prompts(), noClosing: true}, "sauti/fallback-closing"},
	} {
		c, a, _ := newController(t, tc.s)
		reg := metrics.NewRegistry()
		c.opt.Calls = reg.Counter("calls", "")
		send(t, c, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: "+256772123456", Args: []string{UnansweredArg}})
		pb, sounds := a.lastPlay()
		if !slices.Contains(sounds, tc.want) || !tc.s.phone.IsZero() || value(t, reg, "calls") != "0" {
			t.Fatalf("%s: plays %v, a new session: %v, counted %v", name, sounds, !tc.s.phone.IsZero(), value(t, reg, "calls"))
		}
		started(t, c, a, "ch1")
		send(t, c, key("ch1", "1"), Event{Type: EventPlaybackFinished, ChannelID: "ch1", PlaybackID: pb})
		if len(tc.s.answered()) != 0 || !slices.Equal(a.hangups, []string{"ch1"}) || len(a.continues) != 0 {
			t.Errorf("%s: answers %v, hang-ups %v, continues %v", name, tc.s.answered(), a.hangups, a.continues)
		}
	}
}

// A call that a restarted controller found and handed over is served when the
// fallback brings it back: else the caller would hear nothing at all.
func TestAReturningCallIsServedAlsoAfterAnAdoption(t *testing.T) {
	c, a, _ := newController(t, redReport())
	a.channels = []ari.Channel{{ID: "ch1", App: "sauti-ivr"}}
	if err := c.Adopt(t.Context()); err != nil || len(a.continues) != 1 {
		t.Fatalf("adopted: %v, continues %v", err, a.continues)
	}
	send(t, c, Event{Type: EventStasisStart, ChannelID: "ch1"}) // its first start, late: it has moved on
	if a.playCount() != 0 {
		t.Fatalf("the late start was served: %v", a.plays)
	}
	send(t, c, Event{Type: EventStasisStart, ChannelID: "ch1", Args: []string{UnansweredArg}})
	if a.playCount() != 1 {
		t.Error("the returning caller hears nothing")
	}
}

// No coordinator can be reached, and the fallback brings the call back before
// Asterisk has answered the transfer. The call is not lost between the two.
func TestAReturningCallIsServedAlsoWhileTheTransferEnds(t *testing.T) {
	c, a, _ := newController(t, redReport())
	a.onContinue = func() {
		c.Handle(t.Context(), Event{Type: EventStasisEnd, ChannelID: "ch1"})
		c.Handle(t.Context(), Event{Type: EventStasisStart, ChannelID: "ch1", Args: []string{UnansweredArg}})
	}
	complete(t, c, a, "ch1")
	waitFor(t, "the closing message", func() bool { return a.playCount() == 3 })
	pb, sounds := a.lastPlay()
	send(t, c, Event{Type: EventPlaybackFinished, ChannelID: "ch1", PlaybackID: pb})
	if !slices.Contains(sounds, "sauti/en/complete") || !slices.Equal(a.hangups, []string{"ch1"}) || len(a.continues) != 1 {
		t.Errorf("plays %v, hang-ups %v, continues %v", sounds, a.hangups, a.continues)
	}
	waitFor(t, "the call to end", func() bool { return c.OpenCalls() == 0 })
}

// The call came back while the event stream was down. The next look at the
// channels finds it: it hears the closing message, and does not go round again.
func TestAReturningCallWhoseStartWasLostIsServed(t *testing.T) {
	s := redReport()
	c, a, _ := newController(t, s)
	a.channels = []ari.Channel{{ID: "ch1", App: "sauti-ivr"}}
	if err := c.Adopt(t.Context()); err != nil || len(a.continues) != 1 {
		t.Fatalf("adopted: %v, continues %v", err, a.continues)
	}
	a.channels[0].Args = []string{UnansweredArg}
	for range 2 { // the second time it is being served
		if err := c.Adopt(t.Context()); err != nil {
			t.Fatal(err)
		}
		settle(t, c)
	}
	if _, sounds := a.lastPlay(); a.playCount() != 1 || !slices.Contains(sounds, "sauti/en/complete") || len(a.continues) != 1 || len(s.handedOver()) != 1 {
		t.Errorf("%d prompts, the last %v, continues %v, hand-overs %v", a.playCount(), sounds, a.continues, s.handedOver())
	}
}

// The same while the worker that put the call through has not ended yet. It leaves
// the call to the next one, however often the channels are looked at.
func TestAReturningCallWhoseStartWasLostIsServedAfterItsOldWorker(t *testing.T) {
	c, a, _ := newController(t, redReport())
	a.onContinue = func() {
		a.mu.Lock()
		a.channels = []ari.Channel{{ID: "ch1", App: "sauti-ivr", Args: []string{UnansweredArg}}}
		a.mu.Unlock()
		for range 2 {
			if err := c.Adopt(t.Context()); err != nil {
				t.Error(err)
			}
		}
	}
	complete(t, c, a, "ch1")
	waitFor(t, "the closing message", func() bool { return a.playCount() == 3 })
	settle(t, c)
	if _, sounds := a.lastPlay(); a.playCount() != 3 || !slices.Contains(sounds, "sauti/en/complete") || len(a.continues) != 1 {
		t.Errorf("%d prompts, the last %v, continues %v", a.playCount(), sounds, a.continues)
	}
}

// The channels are looked at while a call that came back is being ended. It is not
// served a second time.
func TestAReturningCallIsServedOnce(t *testing.T) {
	c, a, _ := newController(t, redReport())
	a.channels = []ari.Channel{{ID: "ch1", App: "sauti-ivr", Args: []string{UnansweredArg}}}
	adopt := func() {
		if err := c.Adopt(t.Context()); err != nil {
			t.Error(err)
		}
	}
	a.onHangup = adopt
	adopt()
	waitFor(t, "the closing message", func() bool { return a.playCount() == 1 })
	pb, _ := a.lastPlay()
	send(t, c, Event{Type: EventPlaybackFinished, ChannelID: "ch1", PlaybackID: pb})
	waitFor(t, "the call to end", func() bool { return c.OpenCalls() == 0 })
	if a.playCount() != 1 || a.count(&a.hangups) != 1 || len(a.continues) != 0 {
		t.Errorf("%d prompts, hang-ups %v, continues %v", a.playCount(), a.hangups, a.continues)
	}
}

// With silent_to_coordinator on, a caller who never presses a key is put through
// after the same two repeats, and the coordinator line is told why. A caller who
// has rung off meanwhile troubles nobody.
func TestASilentCallerIsPutThrough(t *testing.T) {
	for name, tc := range map[string]struct {
		on, gone           bool
		continues, hangups int
		escalated          []string
	}{
		"on":                   {on: true, continues: 1, escalated: []string{"ch1 silent_caller"}},
		"on, but rang off":     {on: true, gone: true},
		"off, as the protocol": {hangups: 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := &scripted{prompts: prompts()}
			a := &fakeARI{channels: []ari.Channel{{ID: "ch1", App: "sauti-ivr"}}}
			reg := metrics.NewRegistry()
			c := New(a, s, slog.New(slog.DiscardHandler), Options{NoInput: 15 * time.Second, MaxReprompts: 2, SilentToCoordinator: tc.on, PutThrough: reg.Counter("put", "")})
			c.Handle(ctx, Event{Type: EventStasisStart, ChannelID: "ch1", CallerNumber: "+256772123456"})
			synctest.Wait()
			for i := range 3 {
				pb, _ := a.lastPlay()
				c.Handle(ctx, Event{Type: EventPlaybackStarted, ChannelID: "ch1", PlaybackID: pb})
				c.Handle(ctx, Event{Type: EventPlaybackFinished, ChannelID: "ch1", PlaybackID: pb})
				synctest.Wait()
				if len(a.continues)+a.count(&a.hangups) != 0 {
					t.Fatalf("%s: ended after %d prompts", name, i+1)
				}
				if i == 2 && tc.gone {
					a.mu.Lock()
					a.channels = []ari.Channel{}
					a.mu.Unlock()
				}
				time.Sleep(15 * time.Second)
				synctest.Wait()
			}
			if len(a.continues) != tc.continues || a.count(&a.hangups) != tc.hangups || !slices.Equal(s.handedOver(), tc.escalated) ||
				value(t, reg, "put") != strconv.Itoa(tc.continues) {
				t.Errorf("%s: continues %v, hang-ups %v, escalations %v, counted %v", name, a.continues, a.hangups, s.handedOver(), value(t, reg, "put"))
			}
		})
	}
}

// A caller who is being put through holds the coordinator's line, so that
// Sauti's own call about the same case does not make it busy for them. An
// emergency waits for that two minutes at most, whoever holds the line and
// whichever process leads. Then the line is rung as if no caller held it: with one
// call only, a newer and graver case could take the place of the one that waits.
func TestTheLineIsLeftToACallerWhoIsPutThrough(t *testing.T) {
	caller := ari.Channel{ID: "caller", Context: FallbackContext}
	for name, tc := range map[string]struct {
		channels  []ari.Channel
		waits     time.Duration
		failWaits error
		failList  int
		lines     int
		want      int // of the two that are due
	}{
		"while they are put through":     {channels: []ari.Channel{caller}, waits: callerHolds - time.Second},
		"after two minutes":              {channels: []ari.Channel{caller}, waits: callerHolds, want: 1},
		"with a second line":             {channels: []ari.Channel{caller}, lines: 2, want: 1},
		"a second line, and two minutes": {channels: []ari.Channel{caller}, lines: 2, waits: callerHolds, want: 2},
		"two callers and two lines":      {channels: []ari.Channel{caller, caller}, lines: 2},
		"the same after two minutes":     {channels: []ari.Channel{caller, caller}, lines: 2, waits: callerHolds, want: 2},
		"they are gone":                  {want: 1},
		"other calls":                    {channels: []ari.Channel{{ID: "back", Context: FallbackContext, App: "sauti-ivr"}, {ID: "c", Context: "from-trunk"}}, want: 1},
		"when Asterisk does not say":     {channels: []ari.Channel{caller}, failList: 1, want: 1},
		"when the store does not answer": {channels: []ari.Channel{caller}, failWaits: errors.New("no answer"), want: 1},
	} {
		a := &alertARI{channels: tc.channels, failList: tc.failList}
		st := &coordStore{calls: []dispatch.CoordinatorCall{tierCall(uuid.NewV7(), 1), tierCall(uuid.NewV7(), 2)}, acked: map[uuid.UUID]int64{},
			waits: tc.waits, failWaits: tc.failWaits}
		// A new process each time: nothing that it remembers counts.
		k, err := NewCoordinatorCalls(CoordinatorCallsConfig{ARI: a, Store: st, Endpoint: "PJSIP/coordinators", Lines: tc.lines,
			Log: slog.New(slog.DiscardHandler), Callers: CallersPutThrough(a.ListChannels)})
		if err != nil {
			t.Fatal(err)
		}
		if n, err := k.RunOnce(t.Context()); n != tc.want || err != nil || len(a.originated) != tc.want {
			t.Errorf("%s: rang %d (%d calls), %v, want %d", name, n, len(a.originated), err, tc.want)
		}
	}
}

func outgoing(t *testing.T, a *alertARI, most int) *OutgoingLines {
	t.Helper()
	l, err := NewOutgoingLines(most, a.ListChannels, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// Only the calls that Sauti placed count, and one that is being placed counts
// before Asterisk lists it.
func TestOutgoingLinesAreCounted(t *testing.T) {
	a := &alertARI{channels: []ari.Channel{{ID: "1766900000.17", App: "sauti-ivr"}, {ID: OutgoingPrefix + "a"}, {ID: "ems-desk-x-1"}}}
	l := outgoing(t, a, 3)
	done, ok := l.take(t.Context())
	if !ok || l.Full() {
		t.Fatal("two of three lines are in use, and the third was refused")
	}
	if _, ok := l.take(t.Context()); ok || !l.Full() {
		t.Error("a fourth call was allowed")
	}
	done()
	done() // a second time changes nothing
	if _, ok := l.take(t.Context()); !ok {
		t.Error("the line was not given back")
	}
	if !l.Full() {
		t.Error("the call that got the line hides that another one waits")
	}
	if _, ok := l.take(t.Context()); ok {
		t.Error("the line was given back twice")
	}
	a.failList = 1
	if _, ok := l.take(t.Context()); !ok {
		t.Error("a call was held back although Asterisk did not say that the lines are full")
	}
	var none *OutgoingLines
	if _, ok := none.take(t.Context()); !ok || none.Full() {
		t.Error("no limit is a limit")
	}
	for _, most := range []int{0, -1} {
		if _, err := NewOutgoingLines(most, a.ListChannels, slog.Default()); err == nil {
			t.Errorf("a limit of %d was accepted", most)
		}
	}
}

// A call that waited and is not needed any more must not leave the gauge at 1.
func TestACallThatNoLongerWaitsIsNotCountedAsWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := outgoing(t, &alertARI{channels: []ari.Channel{{ID: OutgoingPrefix + "a"}}}, 1)
		if _, ok := l.take(t.Context()); ok || !l.Full() {
			t.Fatal("the call did not wait")
		}
		time.Sleep(stillWaiting - time.Second)
		if !l.Full() {
			t.Error("the call no longer waits, a second before it would")
		}
		time.Sleep(2 * time.Second)
		if l.Full() {
			t.Error("a call that has not asked again still waits")
		}
	})
}

// The metrics page is read while Asterisk is slow to say which calls are open:
// that is when its other signals matter most.
func TestTheMetricsDoNotWaitForAsterisk(t *testing.T) {
	var l *OutgoingLines
	l, err := NewOutgoingLines(1, func(context.Context) ([]ari.Channel, error) {
		read := make(chan bool, 1)
		go func() { read <- l.Full() }()
		select {
		case <-read:
		case <-time.After(2 * time.Second):
			t.Error("the metrics waited for Asterisk")
		}
		return nil, nil
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := l.take(t.Context()); !ok {
		t.Error("the call had to wait for a free line")
	}
}

// With every line in use, an alert and a desk call are not claimed, so that each
// is placed once a line is free. The coordinator line and a health centre are
// rung all the same: a person waits for the one, and the other has a minute to
// answer.
func TestCallsWaitForALine(t *testing.T) {
	full := []ari.Channel{{ID: OutgoingPrefix + "a"}}
	t.Run("alert", func(t *testing.T) {
		calls, a, st := alertRig(t, false)
		calls.c.Lines = outgoing(t, a, 1)
		waits(t, a, full, calls.RunOnce, func() int { return len(st.claimed) })
	})
	t.Run("forward", func(t *testing.T) {
		g := gazetteer(t)
		a := &alertARI{}
		st := &forwardStore{due: []dispatch.ForwardCall{{IncidentID: uuid.NewV7(), FacilityID: g.Facilities[0].ID}}, claimed: map[string]bool{}}
		calls, err := NewForwardCalls(ForwardCallsConfig{ARI: a, Store: st, Dial: "PJSIP/{number}@sauti-trunk", Gazetteer: g, Lines: outgoing(t, a, 1)})
		if err != nil {
			t.Fatal(err)
		}
		a.channels = full
		if n, err := calls.RunOnce(t.Context()); n != 1 || err != nil || len(st.claimed) != 1 || len(a.originated) != 1 {
			t.Errorf("rang %d, %v, %d claims", n, err, len(st.claimed))
		}
	})
	t.Run("desk", func(t *testing.T) {
		d, a, st := desk(t, gazetteer(t))
		d.c.Lines = outgoing(t, &a.alertARI, 1)
		waits(t, &a.alertARI, full, d.RunOnce, func() int { return st.count("ems_desk_called") })
	})
	t.Run("coordinator", func(t *testing.T) {
		a := &alertARI{channels: full}
		k, _ := tierRig(t, a, 1, dispatch.CoordinatorCall{IncidentID: uuid.NewV7(), Seq: 1, Reference: "1234567894", Calls: 1})
		if n, err := k.RunOnce(t.Context()); n != 1 || err != nil || len(a.originated) != 1 {
			t.Errorf("rang %d %v", n, err)
		}
	})
}

func waits(t *testing.T, a *alertARI, full []ari.Channel, run func(context.Context) (int, error), claims func() int) {
	t.Helper()
	a.channels = full
	if n, err := run(t.Context()); n != 0 || err != nil || claims() != 0 || len(a.originated) != 0 {
		t.Fatalf("without a line: %d calls, %v, %d claims, %v", n, err, claims(), a.originated)
	}
	a.channels = nil
	if n, err := run(t.Context()); n != 1 || err != nil || claims() != 1 || len(a.originated) != 1 {
		t.Fatalf("with a line: %d calls, %v, %d claims, %v", n, err, claims(), a.originated)
	}
}
