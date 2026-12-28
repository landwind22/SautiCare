package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/health"
	"sautihealth.com/sauti/internal/platform/ivr"
	"sautihealth.com/sauti/internal/platform/metrics"
)

type stream bool

func (s stream) EventsConnected() bool { return bool(s) }

// I4: the voice line is not ready while the ARI event stream is down (no
// call can be served; the dialplan's fallback takes them), even if the
// database is up.
func TestReadinessIncludesTheARIEventStream(t *testing.T) {
	dbUp := func(context.Context) error { return nil }
	for _, tc := range []struct {
		events bool
		code   int
		state  string
	}{{true, http.StatusOK, "ok"}, {false, http.StatusServiceUnavailable, "fail"}} {
		rec := httptest.NewRecorder()
		health.Handler(nil, readiness(dbUp, stream(tc.events))).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		var body struct {
			Checks map[string]string `json:"checks"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != tc.code || body.Checks["ari_events"] != tc.state || body.Checks["operational_db"] != "ok" {
			t.Fatalf("events up=%v: %d %v", tc.events, rec.Code, body.Checks)
		}
		if _, ok := body.Checks["speech_assist"]; ok {
			t.Fatal("speech assist must not join voice-line readiness")
		}
	}
}

func TestReadinessOmitsSpeechAssist(t *testing.T) {
	ready := readiness(func(context.Context) error { return nil }, stream(true))
	if _, ok := ready["speech_assist"]; ok {
		t.Fatal("speech_assist is on /readyz")
	}
}

// The outbound application's events are taken only during a leadership term
// (Asterisk gives an application one websocket; a newer connection takes it
// over), and calls are placed only while that stream is connected
// (CodeRabbit PR #11 4558029983): a call answered while it is down would
// never reach Sauti. Readiness fails on the leader while its stream is down.
// The term returns only once its subscription and both loops have exited
// (CodeRabbit PR #11 4560453586): a later term in this process never runs
// beside a stale websocket.
func TestOutboundCallsOnlyWhileLeaderAndConnected(t *testing.T) {
	outboundPoll = 5 * time.Millisecond
	var up atomic.Bool
	subscribed := make(chan context.Context, 1)
	subDone := make(chan struct{})
	events := func(ctx context.Context, _ func(ari.Event)) error {
		defer close(subDone)
		subscribed <- ctx
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond) // closing the websocket takes a moment
		return ctx.Err()
	}
	type loopRun struct{ started, exited chan struct{} }
	runs := make(chan loopRun, 10)
	loop := func(ctx context.Context) error {
		r := loopRun{make(chan struct{}), make(chan struct{})}
		runs <- r
		close(r.started)
		<-ctx.Done()
		close(r.exited)
		return ctx.Err()
	}
	// both waits for the two loops of one connection to start.
	both := func() [2]loopRun {
		t.Helper()
		var out [2]loopRun
		for i := range out {
			out[i] = within(t, runs, "a loop to start")
		}
		return out
	}
	st := &outboundStatus{connected: up.Load}
	check := outboundReady(st)
	if err := check(context.Background()); err != nil {
		t.Fatalf("not leading: %v", err)
	}
	lctx, end := context.WithCancel(context.Background())
	defer end()
	done := make(chan error, 1)
	go func() { done <- outboundTerm(events, st, ivr.Outbound{}, loop, loop)(lctx) }()
	within(t, subscribed, "the subscription")
	time.Sleep(50 * time.Millisecond)
	if len(runs) != 0 {
		t.Fatal("calls placed before the stream connected")
	}
	if err := check(context.Background()); err == nil {
		t.Fatal("the leader is ready with its outbound stream down")
	}
	up.Store(true)
	first := both()
	if err := check(context.Background()); err != nil {
		t.Fatalf("connected leader not ready: %v", err)
	}
	up.Store(false)
	for i, r := range first {
		within(t, r.exited, fmt.Sprintf("loop %d to stop after the stream dropped", i))
	}
	up.Store(true)
	second := both()
	end()
	within(t, done, "the term to end")
	select {
	case <-subDone:
	default:
		t.Fatal("the term returned while its event subscription was still running")
	}
	for i, r := range second {
		select {
		case <-r.exited:
		default:
			t.Fatalf("the term returned while loop %d was still running", i)
		}
	}
	if err := check(context.Background()); err != nil {
		t.Fatalf("after the term: %v", err)
	}
}

// within waits a bounded time for one value from ch.
func within[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

// ADR-0073: how many calls Sauti may have open on the trunk. Unset, no limit; a
// value that means no line, or none that a trunk has, stops the program.
func TestOutgoingSetting(t *testing.T) {
	for v, want := range map[string]int{"": 0, "1": 1, "20": 20, "500": 500} {
		if got, err := outgoingSetting(v); err != nil || got != want {
			t.Errorf("%q: %d %v, want %d", v, got, err, want)
		}
	}
	for _, v := range []string{"0", "-1", "501", "ten", "5.5", " 5"} {
		if _, err := outgoingSetting(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

// CodeRabbit PR #11 (4560453641): the no-input time of answered forwarding
// and coordinator calls is configurable within bounds; unset, the default.
func TestNoInputSetting(t *testing.T) {
	for v, want := range map[string]time.Duration{"": ivr.DefaultNoInput, "1m": time.Minute, "90s": 90 * time.Second, "5m": 5 * time.Minute} {
		if got, err := noInputSetting(v); err != nil || got != want {
			t.Errorf("%q: %v %v, want %v", v, got, err, want)
		}
	}
	for _, v := range []string{"10s", "59s", "1h", "two minutes", "-2m"} {
		if _, err := noInputSetting(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

// termARI and termStore are just enough of Asterisk and the store for one
// answered alert call; the fake locks what the call's timer goroutine writes.
type termARI struct {
	mu      sync.Mutex
	plays   int
	hangups int
}

func (a *termARI) Originate(context.Context, string, string, []string, time.Duration) (string, error) {
	return "", nil
}
func (a *termARI) Answer(context.Context, string) error { return nil }
func (a *termARI) Play(context.Context, string, string, []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plays++
	return nil
}
func (a *termARI) played() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.plays
}
func (a *termARI) StopPlayback(context.Context, string) error { return nil }
func (a *termARI) Hangup(context.Context, string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hangups++
	return nil
}
func (a *termARI) hungUp() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hangups
}

type termStore struct{ ivr.AlertStore }

func (termStore) VoiceAttemptAnswered(context.Context, uuid.UUID) (dispatch.AnsweredAlert, error) {
	return dispatch.AnsweredAlert{AlertID: uuid.NewV7(), Facts: dispatch.MessageFacts{Reference: "1234567894", Severity: "red"}}, nil
}

type nopOpener struct{}

func (nopOpener) Open(context.Context, crypto.Sealed, crypto.AAD) ([]byte, error) { return nil, nil }

// PR #14 review: a leader term that ends while its stream is down (waiting to
// reconnect) still stops its calls' timers, so no timer of the old term plays
// or closes a call afterwards.
func TestATermEndingWhileDisconnectedStopsTheCallTimers(t *testing.T) {
	a := &termARI{}
	calls, err := ivr.NewAlertCalls(ivr.AlertCallsConfig{ARI: a, Store: termStore{}, Opener: nopOpener{}, Dial: "PJSIP/{number}@trunk",
		After: 20 * time.Second, NoInput: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	calls.Handle(ctx, ari.Event{Type: ari.EventStasisStart, ChannelID: "out-1", Args: []string{"alert", uuid.NewV7().String()}})
	calls.Handle(ctx, ari.Event{Type: ari.EventPlaybackFinished, ChannelID: "out-1", PlaybackID: "out-1-a1"}) // the menu heard: its timer runs
	var down atomic.Bool
	st := &outboundStatus{connected: down.Load}
	lctx, end := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- outboundTerm(func(c context.Context, _ func(ari.Event)) error { <-c.Done(); return c.Err() }, st,
			ivr.Outbound{Alerts: calls})(lctx)
	}()
	end() // the term ends while the stream is still down
	<-done
	time.Sleep(300 * time.Millisecond)
	if n := a.played(); n != 1 {
		t.Fatalf("plays %d: a timer of the ended term played", n)
	}
}

// PR #14 review (round 4): leadership is lost while the term still waits for
// a loop to stop, and another process may already lead. An alert call's
// timer that fires during that wait does nothing: no prompt, no hang-up.
func TestATimerFiringWhileTheTermWaitsForItsLoopsDoesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &termARI{}
		calls, err := ivr.NewAlertCalls(ivr.AlertCallsConfig{ARI: a, Store: termStore{}, Opener: nopOpener{}, Dial: "PJSIP/{number}@trunk",
			After: 20 * time.Second, NoInput: 50 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		up := func() bool { return true }
		answered, release := make(chan struct{}), make(chan struct{})
		events := func(c context.Context, h func(ari.Event)) error {
			h(ari.Event{Type: ari.EventStasisStart, ChannelID: "out-1", Args: []string{"alert", uuid.NewV7().String()}})
			h(ari.Event{Type: ari.EventPlaybackFinished, ChannelID: "out-1", PlaybackID: "out-1-a1"}) // the menu heard: its timer runs
			close(answered)
			<-c.Done()
			return c.Err()
		}
		slowLoop := func(c context.Context) error { <-c.Done(); <-release; return nil }
		lctx, lost := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- outboundTerm(events, &outboundStatus{connected: up}, ivr.Outbound{Alerts: calls}, slowLoop)(lctx)
		}()
		<-answered
		synctest.Wait()         // both events are handled, in the alert calls' own lane
		lost()                  // the database lock is lost
		time.Sleep(time.Second) // the no-input timer fires while the loop is still stopping
		n, hangups := a.played(), a.hungUp()
		close(release)
		<-done
		if n != 1 || hangups != 0 {
			t.Fatalf("plays %d hangups %d: a timer acted after leadership was lost", n, hangups)
		}
	})
}

// lostCallARI is an Asterisk that holds one bridge call nobody serves.
type lostCallARI struct {
	ivr.BridgeARI
	moved chan string
}

func (lostCallARI) StopPlayback(context.Context, string) error { return nil }
func (a lostCallARI) ListChannels(context.Context) ([]ari.Channel, error) {
	return []ari.Channel{{ID: "in-1", App: "sauti-alerts", Args: []string{"bridge"}}}, nil
}
func (a lostCallARI) ListBridges(context.Context) (map[string][]string, error) { return nil, nil }
func (a lostCallARI) Continue(_ context.Context, ch, dialContext, _ string, _ int) error {
	a.moved <- ch + "→" + dialContext
	return nil
}

type nopKeys struct{ ivr.BridgeKeys }
type nopBridgeStore struct{ ivr.BridgeStore }

// ADR-0068: a new leader looks for the bridge calls that the last one left
// behind.
func TestANewTermFindsTheBridgeCallsLeftBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := lostCallARI{moved: make(chan string, 1)}
		b, err := ivr.NewBridge(ivr.BridgeConfig{ARI: a, Store: nopBridgeStore{}, Keys: nopKeys{}, Opener: nopOpener{},
			Dial: "PJSIP/{number}@trunk", CallerID: "+256000000099", Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		term := outboundTerm(func(c context.Context, _ func(ari.Event)) error { <-c.Done(); return c.Err() },
			&outboundStatus{connected: func() bool { return true }}, ivr.Outbound{Bridge: b})
		// The end of a term forgets its calls: a later term of the same process
		// looks as a stranger does.
		for range 2 {
			lctx, end := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- term(lctx) }()
			time.Sleep(time.Minute)
			synctest.Wait()
			end()
			<-done
			if len(a.moved) != 1 || <-a.moved != "in-1→sauti-ivr-fallback" {
				t.Fatal("the caller nobody serves was not handed to a coordinator")
			}
		}
	})
}

// callerlessStore knows a caller with an open report and no helper. It takes a
// while to record an escalation.
type callerlessStore struct {
	ivr.BridgeStore
	recorded atomic.Int32
}

func (*callerlessStore) ResponderByPhone(context.Context, []crypto.MAC) (uuid.UUID, bool, error) {
	return uuid.UUID{}, false, nil
}
func (*callerlessStore) BridgeTargetsForCaller(context.Context, []crypto.MAC) ([]dispatch.BridgeTarget, error) {
	return nil, nil
}
func (*callerlessStore) OpenReportsForCaller(context.Context, []crypto.MAC) ([]dispatch.OpenReport, error) {
	return []dispatch.OpenReport{{IncidentID: uuid.NewV7(), Unaccepted: true}, {IncidentID: uuid.NewV7()}}, nil
}
func (s *callerlessStore) Escalate(ctx context.Context, _ uuid.UUID, _, _ string, _ time.Duration) error {
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		s.recorded.Add(1)
	}
	return ctx.Err()
}

type oneKey struct{ ivr.BridgeKeys }

func (oneKey) PhoneLookupMACs(context.Context, pii.Phone) ([]crypto.MAC, error) {
	return []crypto.MAC{{KeyID: "k", Sum: []byte{1}}}, nil
}

// answeringARI takes every request.
type answeringARI struct{ deafARI }

func (*answeringARI) Answer(context.Context, string) error                 { return nil }
func (*answeringARI) Play(context.Context, string, string, []string) error { return nil }

// A term that ends, as at a stop, waits for the coordinator to be told of a caller
// whom the bridge could connect to nobody.
func TestATermWaitsForTheQuietEscalations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &callerlessStore{}
		b, err := ivr.NewBridge(ivr.BridgeConfig{ARI: &answeringARI{}, Store: store, Keys: oneKey{}, Opener: nopOpener{},
			Dial: "PJSIP/{number}@trunk", CallerID: "+256000000099", Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		term := outboundTerm(func(c context.Context, handle func(ari.Event)) error {
			handle(ari.Event{Type: ivr.EventStasisStart, ChannelID: "in-1", Args: []string{"bridge"}, CallerNumber: "+256772123456"})
			<-c.Done()
			return c.Err()
		}, &outboundStatus{connected: func() bool { return true }}, ivr.Outbound{Bridge: b})
		lctx, end := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- term(lctx) }()
		time.Sleep(time.Second)
		synctest.Wait()
		end()
		<-done
		if n := store.recorded.Load(); n != 2 {
			t.Errorf("the term ended after %d of 2 escalations", n)
		}
	})
}

// The loops of a term may take seconds to stop after it has ended, and the next
// leader serves the calls meanwhile: no old timer acts on them.
func TestATermThatEndsSlowlyLeavesTheBridgeCallsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &deafARI{}
		b, err := ivr.NewBridge(ivr.BridgeConfig{ARI: a, Store: nopBridgeStore{}, Keys: nopKeys{}, Opener: nopOpener{},
			Dial: "PJSIP/{number}@trunk", CallerID: "+256000000099", Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		slow := func(c context.Context) error { <-c.Done(); time.Sleep(time.Minute); return nil }
		term := outboundTerm(func(c context.Context, _ func(ari.Event)) error { <-c.Done(); return c.Err() },
			&outboundStatus{connected: func() bool { return true }}, ivr.Outbound{Bridge: b}, slow)
		lctx, end := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- term(lctx) }()
		time.Sleep(3 * time.Second) // the first of three tries has failed
		synctest.Wait()
		if a.asked.Load() == 0 {
			t.Fatal("the caller nobody serves was not found")
		}
		end()
		synctest.Wait()
		before := a.asked.Load()
		<-done
		if after := a.asked.Load(); after != before {
			t.Fatalf("%d more requests about a call after the term had ended", after-before)
		}
	})
}

// The event stream drops within the term, just after a caller was found whom
// Asterisk does not hand over. The tries go on: the call is still this leader's.
func TestADroppedStreamDoesNotEndTheTries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &deafARI{}
		b, err := ivr.NewBridge(ivr.BridgeConfig{ARI: a, Store: nopBridgeStore{}, Keys: nopKeys{}, Opener: nopOpener{},
			Dial: "PJSIP/{number}@trunk", CallerID: "+256000000099", Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		var up atomic.Bool
		up.Store(true)
		term := outboundTerm(func(c context.Context, _ func(ari.Event)) error { <-c.Done(); return c.Err() },
			&outboundStatus{connected: up.Load}, ivr.Outbound{Bridge: b})
		lctx, end := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- term(lctx) }()
		time.Sleep(3 * time.Second) // the first of three tries has failed
		synctest.Wait()
		up.Store(false)
		time.Sleep(time.Minute)
		synctest.Wait()
		if n := a.asked.Load(); n < 3 {
			t.Fatalf("asked %d times", n)
		}
		end()
		<-done
	})
}

// deafARI holds one bridge call nobody serves, and answers no hand-over.
type deafARI struct {
	lostCallARI
	asked atomic.Int64
}

func (a *deafARI) Continue(context.Context, string, string, string, int) error {
	a.asked.Add(1)
	return context.DeadlineExceeded
}

func (a *deafARI) Hangup(context.Context, string) error {
	a.asked.Add(1)
	return nil
}

// The front door (ADR-0067) is switched on by the settings that let this
// process call out, and only by both.
func TestTheFrontDoorNeedsAWayToCallOut(t *testing.T) {
	for _, tc := range []struct {
		dial, callerID string
		offers         bool
	}{{"PJSIP/{number}@trunk", "+256000000099", true}, {"PJSIP/{number}@trunk", "", false}, {"", "+256000000099", false}} {
		reg := metrics.NewRegistry()
		o := callOptions(reg, nil, nil, time.Minute, slog.New(slog.DiscardHandler), tc.dial, tc.callerID)
		if (o.Offers != nil) != tc.offers {
			t.Errorf("dial %q, caller ID %q: offers %v, want %v", tc.dial, tc.callerID, o.Offers != nil, tc.offers)
		}
		for name, c := range map[string]*metrics.Counter{"sauti_ivr_lookup_failures_total": o.LookupFailures, "sauti_ivr_dropped_at_door_total": o.DroppedAtDoor} {
			c.Add(1)
			if v, _ := reg.Value(name); v != 1 {
				t.Errorf("%s is not exported", name)
			}
		}
	}
}

// noStore is a store that answers no question about a report.
type noStore struct{ ivr.DoorStore }

func (noStore) ResponderByPhone(context.Context, []crypto.MAC) (uuid.UUID, bool, error) {
	return uuid.UUID{}, false, nil
}

func (noStore) BridgeTargetsForCaller(context.Context, []crypto.MAC) ([]dispatch.BridgeTarget, error) {
	return nil, nil
}

func (noStore) OpenReportsForCaller(context.Context, []crypto.MAC) ([]dispatch.OpenReport, error) {
	return []dispatch.OpenReport{{IncidentID: uuid.NewV7(), Unaccepted: true}}, nil
}

func (noStore) ReportWaits(context.Context, dispatch.OpenReport, time.Duration) (bool, error) {
	return false, errors.New("store down")
}

type anyKeys struct{}

func (anyKeys) PhoneLookupMACs(context.Context, pii.Phone) ([]crypto.MAC, error) {
	return []crypto.MAC{{KeyID: "k", Sum: []byte("s")}}, nil
}

// A caller who rings back unhelped, and whose report can ring nobody, is seen
// in the metric that the alert reads, also if the process is stopped meanwhile.
func TestAReportThatCannotRingACoordinatorIsCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := metrics.NewRegistry()
		o := callOptions(reg, noStore{}, anyKeys{}, time.Minute, slog.New(slog.DiscardHandler), "PJSIP/{number}@trunk", "+256000000099")
		if offer, _, err := o.Offers(t.Context(), "+256772000001"); err != nil || offer != ivr.OfferNothing {
			t.Fatalf("offered %v %v", offer, err)
		}
		o.Beside.Wait() // it tries for a while
		if v, _ := reg.Value("sauti_ivr_lookup_failures_total"); v != 1 {
			t.Errorf("%v failures counted, want 1", v)
		}
	})
}

// ADR-0068: the voice line says when it is deaf, when nobody can be rung, and
// when a hand-over is stored nowhere yet.
func TestTheVoiceLineExportsWhetherItWorks(t *testing.T) {
	reg := metrics.NewRegistry()
	var in, out atomic.Bool
	st := &outboundStatus{}
	exportVoice(reg, in.Load, st, ivr.New(nil, nil, slog.New(slog.DiscardHandler), ivr.Options{}))
	expect := func(when string, events, outbound float64) {
		t.Helper()
		for name, want := range map[string]float64{"sauti_ivr_events_connected": events, "sauti_ivr_outbound_ready": outbound,
			"sauti_ivr_calls_open": 0, "sauti_ivr_handovers_unrecorded": 0} {
			if got, ok := reg.Value(name); !ok || got != want {
				t.Errorf("%s: %s = %v, want %v", when, name, got, want)
			}
		}
	}
	expect("not connected, no outbound calls configured", 0, 0)
	st.connected = out.Load
	in.Store(true)
	st.leading.Store(true)
	expect("leading, outbound stream down", 1, 0)
	out.Store(true)
	expect("leading and connected", 1, 1)
	st.leading.Store(false)
	expect("standing by", 1, 0)
}

// syncBuffer is a log that may be read while it is written.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type versions struct {
	answers []string
	asked   int
}

func (v *versions) Version(context.Context) (string, error) {
	a := v.answers[min(v.asked, len(v.answers)-1)]
	v.asked++
	if a == "" {
		return "", errors.New("asterisk: no answer")
	}
	return a, nil
}

// ADR-0068: an Asterisk with known flaws is reported, never refused.
func TestAnUnsupportedAsteriskIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := metrics.NewRegistry()
		var logs syncBuffer
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		v := &versions{answers: []string{"", "22.9.0", "22.10.1", "", "", "", "", ""}}
		go func() {
			defer close(done)
			watchVersion(ctx, v, reg.Gauge("old", "x"), slog.New(slog.NewTextHandler(&logs, nil)))
		}()
		for _, step := range []struct {
			after time.Duration
			want  float64
			lines int
		}{{0, 0, 0}, {versionRetry, 1, 1}, {versionEvery, 0, 1}} {
			time.Sleep(step.after)
			synctest.Wait()
			if got, _ := reg.Value("old"); got != step.want || strings.Count(logs.String(), "22.9.0") != step.lines {
				t.Fatalf("after %v: gauge %v, log %s", step.after, got, logs.String())
			}
		}
		// It stops telling its version: a person hears of that too, once.
		time.Sleep(versionEvery + (versionTries-2)*versionRetry)
		synctest.Wait()
		if got, _ := reg.Value("old"); got != 0 {
			t.Fatalf("reported after %d failures", versionTries-1)
		}
		time.Sleep(versionRetry)
		synctest.Wait()
		if got, _ := reg.Value("old"); got != 1 || strings.Count(logs.String(), "does not tell its version") != 1 {
			t.Fatalf("not reported after %d failures: gauge %v, log %s", versionTries, got, logs.String())
		}
		cancel()
		<-done
	})
}

// heldARI is an Asterisk with one answered call to a health centre that nobody
// serves.
type heldARI struct {
	termARI
	fail atomic.Int32 // how many requests for the live channels fail first
}

func (a *heldARI) ListChannels(context.Context) ([]ari.Channel, error) {
	if a.fail.Add(-1) >= 0 {
		return nil, context.DeadlineExceeded
	}
	return []ari.Channel{{ID: "out-1", App: "sauti-alerts", Args: []string{"forward", uuid.NewV7().String(), "hc_test_1"}, Up: true}}, nil
}

type nopForwards struct{ ivr.ForwardStore }

func (nopForwards) ForwardAcknowledged(context.Context, uuid.UUID, string) (bool, error) {
	return false, nil
}

func (nopForwards) MessageFacts(context.Context, uuid.UUID) (dispatch.MessageFacts, error) {
	time.Sleep(2 * time.Second) // a slow database
	return dispatch.MessageFacts{Reference: "1234567894"}, nil
}

// ADR-0069: a new term looks for the answered calls that nobody serves before it
// places any, and places new ones while it serves them. It serves them for as
// long as it lasts: also once the event stream has dropped and come back.
func TestANewTermServesTheAnsweredCallsLeftBehind(t *testing.T) {
	for _, fails := range []int32{0, 2} {
		synctest.Test(t, func(t *testing.T) {
			a := &heldARI{}
			a.fail.Store(fails)
			f, err := ivr.NewForwardCalls(ivr.ForwardCallsConfig{ARI: a, Store: nopForwards{}, Dial: "PJSIP/{number}@trunk",
				Log: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			var up atomic.Bool
			up.Store(true)
			type first struct {
				looked bool
				said   int
				after  time.Duration
			}
			began, atFirst := time.Now(), make(chan first, 10)
			loop := func(c context.Context) error {
				atFirst <- first{a.fail.Load() < fails, a.played(), time.Since(began)}
				<-c.Done()
				return nil
			}
			term := outboundTerm(func(c context.Context, _ func(ari.Event)) error { <-c.Done(); return c.Err() },
				&outboundStatus{connected: up.Load}, ivr.Outbound{ARI: a, App: "sauti-alerts", Forwards: f, Log: slog.New(slog.DiscardHandler)}, loop)
			lctx, end := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- term(lctx) }()
			time.Sleep(15 * time.Second)
			if got := <-atFirst; got != (first{looked: true}) {
				t.Errorf("the first loop began with %+v, want it at once and after the look", got)
			}
			if a.played() != 1 {
				t.Fatalf("%d messages after 15 s, want 1", a.played())
			}
			up.Store(false)
			time.Sleep(5 * time.Second)
			up.Store(true)
			time.Sleep(5 * time.Minute)
			synctest.Wait()
			if a.played() < 3 || a.hungUp() == 0 {
				t.Errorf("%d messages and %d hang-ups after the stream came back: the call was left in silence", a.played(), a.hungUp())
			}
			end()
			<-done
		})
	}
}
