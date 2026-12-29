// Package ivr is the voice channel adapter (Build Prompt §10.2): it turns
// Asterisk ARI events into intake.Service calls and plays recorded prompts.
// Answers come from the keypad only; nothing is recorded; a caller's number
// is never logged.
package ivr

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/metrics"
)

// Event types re-exported from the ARI client.
type Event = ari.Event

const (
	EventStasisStart        = ari.EventStasisStart
	EventDTMF               = ari.EventDTMF
	EventPlaybackStarted    = ari.EventPlaybackStarted
	EventPlaybackFinished   = ari.EventPlaybackFinished
	EventPlaybackContinuing = ari.EventPlaybackContinuing
	EventStasisEnd          = ari.EventStasisEnd
	EventHangupRequest      = ari.EventHangupRequest
	playbackFailed          = ari.PlaybackFailed
)

// ARI is the subset of the Asterisk client the controller uses.
type ARI interface {
	Answer(ctx context.Context, channelID string) error
	Play(ctx context.Context, channelID, playbackID string, sounds []string) error
	StopPlayback(ctx context.Context, playbackID string) error
	Continue(ctx context.Context, channelID, dialContext, extension string, priority int) error
	Hangup(ctx context.Context, channelID string) error
	ListChannels(ctx context.Context) ([]ari.Channel, error)
	SetReference(ctx context.Context, channelID, ref string) error
	SetReturn(ctx context.Context, channelID string) error
}

// Intake is the voice side of intake.Service.
type Intake interface {
	StartIVR(ctx context.Context, callID string, phone pii.Phone) (intake.IVRTurn, error)
	AnswerIVR(ctx context.Context, call intake.IVRCall, input string) (intake.IVRTurn, error)
	HandOver(ctx context.Context, call intake.IVRCall, reason string) error
	Unanswered(ctx context.Context, callID string) (intake.Prompt, error)
}

// FallbackContext is the dialplan context that takes a call Sauti cannot
// serve: a recorded message, then the on-call coordinators
// (telephony/asterisk/extensions.conf; hard constraint 14).
const FallbackContext = "sauti-ivr-fallback"

// UnansweredArg is what the fallback gives the application with a call that it
// brings back, because no coordinator answered (SetReturn).
const UnansweredArg = "unanswered"

// ReturnArg is the Stasis argument with which the dialplan says that its fallback
// brings calls back. An older one does not, and would lose the closing message.
const ReturnArg = "sauti-return"

// Options tune the call behaviour.
type Options struct {
	// NoInput is how long silence lasts, counted from the end of a prompt,
	// before the prompt is played again. After MaxReprompts a caller who
	// has answered a screen (or resumed past the first) goes to a
	// coordinator; a call silent from the first prompt ends, as a pocket
	// dial (ADR-0029 rule 2; resume brings the caller back), unless
	// SilentToCoordinator is set (the gated flag silent_to_coordinator;
	// ADR-0073): then it goes to a coordinator too.
	NoInput             time.Duration
	MaxReprompts        int
	SilentToCoordinator bool
	// MaxNoMatch is how many invalid answers in a row to one question hand
	// the caller to a coordinator (default 3).
	MaxNoMatch int
	// OpTimeout bounds each intake or ARI operation of a call (default
	// 3 s). A call whose operation runs out of time is handed to a
	// coordinator; other calls are not affected.
	OpTimeout time.Duration
	// PromptMax is the longest a prompt plays (default 30 s): a prompt
	// whose end is never reported is re-played PromptMax + NoInput after it
	// was requested.
	PromptMax time.Duration
	// App is the Stasis application the controller serves (default
	// sauti-ivr): Adopt hands over the calls parked in it.
	App string
	// OnEscalationLost is called when a hand-over escalation is still
	// refused after 10 minutes of retries (the lost-escalation metric).
	OnEscalationLost func()
	// Offers finds what waits for a caller's number before the emergency
	// questions (Offers in this package; nil: nothing ever does).
	Offers OffersFunc
	// Beside is the work that Offers does beside the calls. Wait waits for it.
	Beside *sync.WaitGroup
	// LookupFailures counts callers whose number could not be looked up, and
	// reports that could not ring the coordinator line.
	// DroppedAtDoor counts calls that ended, or went to a coordinator, while
	// an offer was heard: they opened no report of their own.
	LookupFailures, DroppedAtDoor *metrics.Counter
	// Calls counts calls that entered the application, HandedOver those that
	// Sauti put through to a coordinator because it could not go on, PutThrough
	// those that it put through as intended: a red case, or a silent caller.
	Calls, HandedOver, PutThrough *metrics.Counter
}

// maxCallbackDigits bounds a typed callback number (E.164 is at most 15).
const maxCallbackDigits = 16

// evNoInput is the controller's own event: a call's no-input timer fired.
const evNoInput = "SautiNoInput"

// item is one event queued for a call's worker; gen identifies the timer
// that queued a no-input event, so a stale one is ignored.
type item struct {
	ev  Event
	gen int
}

// call is one voice call's state, owned by its worker goroutine.
type call struct {
	ch        string
	phone     pii.Phone
	offered   Offer     // being heard at the front door: no report yet
	offerEnds time.Time // when the questions begin at the latest
	turn      intake.IVRTurn
	digits    string
	seq       int
	current   string // playback ID of the prompt last requested
	started   bool   // current has started: keys answer it from now on
	playing   bool   // current is playing: a key stops it (barge-in)
	hangupOn  string // playback after which to hang up
	told      bool   // the closing message was asked for: it is not said twice
	throughOn bool   // after it, the caller is put through all the same
	returns   bool   // the dialplan brings the call back if nobody answers (ReturnArg)
	reprompts int
	invalid   int // invalid answers in a row to the question shown
	timer     *time.Timer
	timerGen  int
	begun     bool
	ended     bool
	refused   time.Time          // when Asterisk first refused to hang up this call, whose end has come (end)
	silent    bool               // put through because the caller never pressed a key
	pending   *pendingEscalation // its escalation, registered before its hand-over began (adoption)
}

// worker runs one call: its events in order, one at a time, on its own
// goroutine, so a slow call never holds up another.
type worker struct {
	mu    sync.Mutex
	queue []item
	wake  chan struct{}
	call  *call
	back  bool // it serves a call that no coordinator answered (UnansweredArg)
}

func (w *worker) push(it item) {
	w.mu.Lock()
	w.queue = append(w.queue, it)
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *worker) pop(ctx context.Context) (item, bool) {
	for {
		w.mu.Lock()
		if len(w.queue) > 0 {
			it := w.queue[0]
			w.queue = w.queue[1:]
			w.mu.Unlock()
			return it, true
		}
		w.mu.Unlock()
		select {
		case <-w.wake:
		case <-ctx.Done():
			return item{}, false
		}
	}
}

// Controller runs voice calls.
type Controller struct {
	ari     ARI
	in      Intake
	log     *slog.Logger
	opt     Options
	mu      sync.Mutex // guards workers and adopted only: no call's work runs under it
	workers map[string]*worker
	adopted map[string]bool // channels Adopt handed over that the last list still showed
	adoptMu sync.Mutex      // one Adopt at a time
	// discoverMu is held by Adopt from its channel list through its
	// orphans' registration, and by FlushLost: a flush either reports the
	// orphans being discovered or runs first, and Adopt then reports them.
	discoverMu sync.Mutex
	pending    atomic.Int64   // events queued and not yet handled
	running    sync.WaitGroup // workers, so Run returns after their hand-overs
	retries    sync.WaitGroup // hand-over escalations being retried
	pendingMu  sync.Mutex
	escalating map[string]*pendingEscalation // per call ID, the one recorder of its escalation not yet recorded
	flushed    bool                          // FlushLost ran: the process is exiting
	readopting atomic.Bool                   // a re-adoption is scheduled
}

// New builds a controller.
func New(a ARI, in Intake, log *slog.Logger, opt Options) *Controller {
	if opt.NoInput <= 0 {
		opt.NoInput = 15 * time.Second
	}
	if opt.MaxReprompts < 0 {
		opt.MaxReprompts = 0
	}
	if opt.OpTimeout <= 0 {
		opt.OpTimeout = 3 * time.Second
	}
	if opt.MaxNoMatch <= 0 {
		opt.MaxNoMatch = 3
	}
	if opt.PromptMax <= 0 {
		opt.PromptMax = 30 * time.Second
	}
	if opt.App == "" {
		opt.App = "sauti-ivr"
	}
	return &Controller{ari: a, in: in, log: log, opt: opt, workers: map[string]*worker{}, adopted: map[string]bool{},
		escalating: map[string]*pendingEscalation{}}
}

// escalate records the hand-over's escalation. It is registered before the
// first attempt, so a shutdown deadline passing during it is reported
// (FlushLost); after the flush no attempt starts, and the call's escalation
// is reported lost at once. A refused attempt is retried in the background.
func (c *Controller) escalate(ctx context.Context, st *call) {
	c.pendingMu.Lock()
	p := st.pending
	if p == nil {
		var fresh bool
		if p, fresh = c.registerLocked(st); !fresh {
			c.pendingMu.Unlock()
			return // the call's recorder is still at work (an earlier hand-over of it)
		}
	}
	if c.flushed {
		c.lostLocked(p, errStopping)
		c.settledLocked(p)
		c.pendingMu.Unlock()
		return
	}
	c.pendingMu.Unlock()
	hctx, cancel := c.op(ctx)
	err := c.in.HandOver(hctx, p.call, p.reason)
	cancel()
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	switch {
	case err == nil:
		c.settledLocked(p)
	case c.flushed: // the process is exiting: no retry would outlive it
		c.lostLocked(p, err)
		c.settledLocked(p)
	default:
		c.log.Error("ivr hand-over escalation failed; retrying", "channel", st.ch, "err", err)
		c.retries.Go(func() { c.retryHandOver(ctx, p) })
	}
}

// registerLocked registers a call's escalation as not yet recorded, so
// FlushLost reports it, and reports whether it is new: a call keeps one
// recorder (its first attempt, then its retries) until the escalation is
// recorded or reported lost, however often it is handed over meanwhile.
// Under pendingMu.
func (c *Controller) registerLocked(st *call) (*pendingEscalation, bool) {
	if p := c.escalating[st.ch]; p != nil {
		return p, false
	}
	p := &pendingEscalation{ch: st.ch, call: st.turn.Call, reason: incident.ReasonVoiceHandedOver}
	if st.silent {
		p.reason = incident.ReasonSilentCaller
	}
	c.escalating[st.ch] = p
	return p, true
}

// settledLocked ends p's registration: recorded, or reported lost. Under
// pendingMu.
func (c *Controller) settledLocked(p *pendingEscalation) {
	if c.escalating[p.ch] == p {
		delete(c.escalating, p.ch)
	}
}

// errStopping is the loss reported for an escalation the flush stopped.
var errStopping = errors.New("ivr-controller stopped before the escalation was recorded")

// pendingEscalation is a hand-over escalation being retried.
type pendingEscalation struct {
	ch       string
	call     intake.IVRCall
	reason   string
	reported bool // its loss is logged and counted (once)
}

// FlushLost reports every hand-over escalation not yet recorded (an
// adoption's orphan still queued, a first attempt in flight or a retry) as
// lost, at once: logged with its call and incident IDs and counted. main
// calls it when the shutdown deadline passes before the retries end, then
// returns, so an exit never drops one silently. From then on no escalation
// starts: a later hand-over is reported lost instead. An attempt that
// succeeds later is not counted again; recovering it is a no-op.
func (c *Controller) FlushLost() {
	c.discoverMu.Lock() // waits for orphans being discovered to be registered (bounded: one list request)
	defer c.discoverMu.Unlock()
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	c.flushed = true // from now on no hand-over escalation starts
	for _, p := range c.escalating {
		c.lostLocked(p, errStopping)
	}
}

// lostLocked reports p lost once; c.pendingMu is held.
func (c *Controller) lostLocked(p *pendingEscalation, err error) {
	if p.reported {
		return
	}
	p.reported = true
	// IDs only: the runbook recovers it from the call ID and the reason.
	c.log.Error("ivr hand-over escalation lost", "call", p.ch, "incident", p.call.IncidentID, "reason", p.reason, "err", err)
	if c.opt.OnEscalationLost != nil {
		c.opt.OnEscalationLost()
	}
}

// OpenCalls is how many calls the controller is serving.
func (c *Controller) OpenCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.workers)
}

// UnrecordedHandOvers is how many hand-over escalations are not yet stored.
// They live in this process only, so a person should hear of one that stays
// here before a restart can lose it.
func (c *Controller) UnrecordedHandOvers() int {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	return len(c.escalating)
}

// Wait returns once every call's worker, every hand-over escalation still being
// retried, and what the front door does beside its calls has finished.
func (c *Controller) Wait() {
	c.running.Wait()
	c.retries.Wait()
	if c.opt.Beside != nil {
		c.opt.Beside.Wait()
	}
}

// adoptGrace is how long after a (re)connect Adopt runs: a call whose
// StasisStart is already on the new stream gets its worker first and is
// served, not handed over.
const adoptGrace = time.Second

// readoptAfter is how long after a failed hand-over (the transfer and the
// hang-up both refused) the controller adopts again: the call is still in
// the application with no worker, and the stream may never drop to trigger
// an adoption.
const readoptAfter = 5 * time.Second

// Run streams ARI events into the controller until ctx ends. After every
// (re)connect it adopts the calls it lost; when ctx ends it waits for the
// live calls to be handed over.
func (c *Controller) Run(ctx context.Context, client *ari.Client) error {
	defer c.Wait()
	return client.Stream(ctx, func() {
		c.running.Go(func() { c.onConnect(ctx) })
	}, func(e ari.Event) { c.Handle(ctx, e) })
}

// onConnect adopts the calls lost while the stream was down. A failure is
// tried again: the stream may never drop to bring another chance.
func (c *Controller) onConnect(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(adoptGrace):
	}
	if err := c.Adopt(ctx); err != nil {
		c.log.Error("ivr adopt after (re)connect failed; trying again", "err", err)
		c.readopt(ctx)
	}
}

// readopt schedules one adoption readoptAfter from now, however many
// hand-overs fail meanwhile; it runs one at a time with the others (adoptMu)
// and is scheduled again while hand-overs keep failing. It stops with ctx:
// after shutdown nothing is retried, and FlushLost reports any escalation
// the last adoption left unrecorded.
func (c *Controller) readopt(ctx context.Context) {
	if !c.readopting.CompareAndSwap(false, true) {
		return
	}
	c.running.Go(func() {
		t := time.NewTimer(readoptAfter)
		defer t.Stop()
		select {
		case <-ctx.Done():
			c.readopting.Store(false)
			return
		case <-t.C:
		}
		c.readopting.Store(false)
		if err := c.Adopt(ctx); err != nil {
			c.log.Error("ivr re-adoption failed; trying again", "err", err)
			c.readopt(ctx)
		}
	})
}

// Adopt hands every call parked in the controller's application with no
// worker to the fallback. Such a call lost its worker in a restart, or its
// events while the stream was down, and would otherwise hear silence
// (hard constraint 14).
func (c *Controller) Adopt(ctx context.Context) error {
	// One adoption at a time: two reconnects in quick succession must not
	// both hand the same orphan over (review R1).
	c.adoptMu.Lock()
	defer c.adoptMu.Unlock()
	c.discoverMu.Lock()
	discovering := true
	defer func() {
		if discovering {
			c.discoverMu.Unlock()
		}
	}()
	octx, cancel := c.op(ctx)
	chans, err := c.ari.ListChannels(octx)
	cancel()
	if err != nil {
		return err
	}
	c.mu.Lock()
	listed := map[string]bool{}
	var orphans []string
	for _, ch := range chans {
		if ch.App != c.opt.App {
			continue
		}
		listed[ch.ID] = true
		// No coordinator answered this one, and its start was lost with the stream:
		// it is served here, or it would go round again. The worker that put it
		// through may not have ended yet: run then starts the next one.
		if slices.Contains(ch.Args, UnansweredArg) {
			if w := c.workers[ch.ID]; w == nil || !w.back {
				c.handleLocked(ctx, Event{Type: EventStasisStart, ChannelID: ch.ID, Args: ch.Args})
			}
			continue
		}
		// A channel already handed over is skipped while a list still shows
		// it; its StasisStart may also still be in flight.
		if c.workers[ch.ID] == nil && !c.adopted[ch.ID] {
			c.adopted[ch.ID] = true
			orphans = append(orphans, ch.ID)
		}
	}
	for ch := range c.adopted {
		if !listed[ch] {
			delete(c.adopted, ch) // it has left the application
		}
	}
	c.mu.Unlock()
	// Every orphan's escalation is registered before the first is handled
	// and before a flush can run (discoverMu): should the shutdown deadline
	// pass while they are handled one by one, FlushLost reports the queued
	// ones too; after a flush, each is reported lost at once. An orphan whose
	// recorder is still at work (an earlier adoption) keeps that one.
	queued := make([]*call, len(orphans))
	c.pendingMu.Lock()
	for i, ch := range orphans {
		// The channel ID is the call ID: HandOver finds the incident from it.
		queued[i] = &call{ch: ch, turn: intake.IVRTurn{Call: intake.IVRCall{CallID: ch}}}
		if p, fresh := c.registerLocked(queued[i]); fresh {
			queued[i].pending = p
		}
		if c.flushed {
			c.lostLocked(c.escalating[ch], errStopping)
		}
	}
	c.pendingMu.Unlock()
	c.discoverMu.Unlock()
	discovering = false
	for _, st := range queued {
		ch := st.ch
		c.log.Warn("ivr call found without a worker; handing over", "channel", ch)
		if !c.handOver(ctx, st) {
			// Still in the application: the next adoption tries again.
			c.mu.Lock()
			delete(c.adopted, ch)
			c.mu.Unlock()
		}
	}
	return nil
}

// Handle queues one event for its call and returns at once. Events of one
// call are handled in order by that call's worker; a StasisStart starts the
// worker, and events of an unknown call are dropped.
func (c *Controller) Handle(ctx context.Context, e Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handleLocked(ctx, e)
}

// handleLocked is Handle under c.mu.
func (c *Controller) handleLocked(ctx context.Context, e Event) {
	w := c.workers[e.ChannelID]
	if w == nil {
		back := slices.Contains(e.Args, UnansweredArg)
		if e.Type != EventStasisStart || c.adopted[e.ChannelID] && !back {
			return
		}
		if !back { // else it was counted when it first came
			count(c.opt.Calls)
		}
		w = &worker{wake: make(chan struct{}, 1), call: &call{ch: e.ChannelID}, back: back}
		c.workers[e.ChannelID] = w
		c.running.Add(1)
		go c.run(ctx, w)
	}
	c.pending.Add(1)
	w.push(item{ev: e})
}

// enqueue queues a no-input event for a call still running.
func (c *Controller) enqueue(ch string, it item) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.workers[ch]; w != nil {
		c.pending.Add(1)
		w.push(it)
	}
}

func (c *Controller) run(ctx context.Context, w *worker) {
	defer c.running.Done()
	st := w.call
	for !st.ended {
		it, ok := w.pop(ctx)
		if !ok {
			// Stopping with the call live: a coordinator takes it, unless its
			// end had come. Each step has its own OpTimeout, outliving ctx (c.op).
			if st.refused.IsZero() {
				c.handOver(ctx, st)
			} else {
				c.silentHangup(ctx, st)
			}
			break
		}
		c.step(ctx, st, it)
		c.pending.Add(-1)
	}
	c.stopTimer(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.workers[st.ch] == w {
		delete(c.workers, st.ch)
	}
	w.mu.Lock()
	rest := w.queue
	w.queue = nil
	w.mu.Unlock()
	c.pending.Add(-int64(len(rest)))
	// The fallback may have brought the call back before this worker ended: the
	// next one serves it from there.
	back := slices.IndexFunc(rest, func(it item) bool {
		return it.ev.Type == EventStasisStart && slices.Contains(it.ev.Args, UnansweredArg)
	})
	if back < 0 {
		return
	}
	for _, it := range rest[back:] {
		if it.ev.Type != evNoInput { // that timer was this worker's
			c.handleLocked(ctx, it.ev)
		}
	}
}

// op is the context of one intake or ARI operation: its own deadline, and
// not cancelled with the event stream, so an operation under way finishes
// or fails cleanly.
func (c *Controller) op(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), c.opt.OpTimeout)
}

func (c *Controller) step(ctx context.Context, st *call, it item) {
	e := it.ev
	switch e.Type {
	case EventStasisStart:
		if !st.begun { // a repeated StasisStart never opens a second session
			st.begun = true
			c.start(ctx, st, e)
		}
	case EventDTMF:
		c.dtmf(ctx, st, e.Digit)
	case EventPlaybackStarted, EventPlaybackContinuing:
		if e.PlaybackID == st.current {
			st.started, st.playing = true, true
			// The backstop runs per recording, from its start: a long
			// sequence (the reference, then a message) is never cut off.
			c.startTimer(st, c.opt.PromptMax+c.opt.NoInput)
		}
	case EventPlaybackFinished:
		if e.PlaybackID != st.current {
			return // a prompt stopped or replaced earlier
		}
		st.started, st.playing = true, false
		switch {
		case st.hangupOn == e.PlaybackID:
			c.afterClosing(ctx, st)
		case e.PlaybackState == ari.PlaybackFailed:
			// The caller heard nothing: a failure, not silence (F-03).
			c.log.Error("ivr prompt failed to play", "channel", st.ch, "playback", e.PlaybackID)
			if st.offered != OfferNothing {
				c.undecided(ctx, st)
				return
			}
			c.handOver(ctx, st)
		case !st.turn.Prompt.End:
			c.startTimer(st, c.opt.NoInput) // silence is counted from the end of the prompt
		}
	case evNoInput:
		switch {
		case it.gen != st.timerGen:
		case !st.refused.IsZero():
			c.silentHangup(ctx, st)
		case st.turn.Prompt.End:
			if !c.gone(ctx, st) { // the closing prompt's end was never reported
				c.afterClosing(ctx, st)
			}
		case st.offered != OfferNothing:
			c.undecided(ctx, st)
		default:
			c.noInput(ctx, st)
		}
	case EventStasisEnd, EventHangupRequest:
		c.leftAtDoor(st)
		st.ended = true
	}
}

func (c *Controller) start(ctx context.Context, st *call, e Event) {
	// The channel is the call ID: a start that fails after the session
	// opened is escalated under it, so HandOver finds that incident.
	st.turn.Call.CallID = st.ch
	st.returns = slices.Contains(e.Args, ReturnArg)
	if slices.Contains(e.Args, UnansweredArg) {
		c.unanswered(ctx, st)
		return
	}
	octx, cancel := c.op(ctx)
	err := c.ari.Answer(octx, st.ch)
	cancel()
	if err != nil {
		c.log.Error("ivr answer failed", "channel", st.ch, "err", err)
		c.handOver(ctx, st)
		return
	}
	// A withheld or unparseable number is unknown: the caller is asked for a
	// callback number and dispatch proceeds on location (Build Prompt §10.2).
	if st.phone, err = pii.ParsePhone(e.CallerNumber); err != nil {
		st.phone = pii.Phone{}
	}
	if !c.offer(ctx, st, e) {
		c.report(ctx, st)
	}
}

func (c *Controller) dtmf(ctx context.Context, st *call, digit string) {
	if st.turn.Prompt.End || !st.started {
		// Before the current prompt has begun, a key belongs to the one
		// before it (still being stopped, or queued ahead): ARI plays
		// prompts in order, so taking it would answer a question the
		// caller has not heard.
		return
	}
	st.refused = time.Time{} // somebody is there: the call goes on
	if st.playing {
		c.stopPlayback(ctx, st) // barge-in: the first key ends the prompt
	}
	c.stopTimer(st)
	switch {
	case st.offered == OfferConnection && digit == "1":
		c.connect(ctx, st)
		return
	case st.offered != OfferNothing:
		c.report(ctx, st)
		return
	}
	if st.turn.Call.Shown == intake.KindCallback {
		switch {
		case digit == "#":
			input := st.digits
			st.digits = ""
			c.answer(ctx, st, input)
		case digit == "*": // clears the digits and says the question again (ADR-0029 rule 1)
			st.digits = ""
			c.play(ctx, st, Sounds(st.turn.Prompt), false)
		case st.digits == "" && digit == "1" && st.turn.Call.HasPhone:
			c.answer(ctx, st, "1")
		default:
			if len(st.digits) < maxCallbackDigits {
				st.digits += digit
			}
			c.startTimer(st, c.opt.NoInput)
		}
		return
	}
	c.answer(ctx, st, digit)
}

func (c *Controller) stopPlayback(ctx context.Context, st *call) {
	st.playing = false
	octx, cancel := c.op(ctx)
	defer cancel()
	if err := c.ari.StopPlayback(octx, st.current); err != nil {
		c.log.Warn("ivr stop playback failed", "channel", st.ch, "err", err)
	}
}

func (c *Controller) answer(ctx context.Context, st *call, input string) {
	octx, cancel := c.op(ctx)
	defer cancel()
	turn, err := c.in.AnswerIVR(octx, st.turn.Call, input)
	if err != nil {
		c.log.Error("ivr intake failed", "channel", st.ch, "err", err)
		c.handOver(ctx, st)
		return
	}
	// The same question back with a notice is a no-match.
	noMatch := turn.Prompt.Notice != "" && turn.Prompt.Kind == st.turn.Call.Shown
	st.turn, st.reprompts, st.digits = turn, 0, ""
	if !noMatch {
		st.invalid = 0
	} else if st.invalid++; st.invalid >= c.opt.MaxNoMatch {
		c.handOver(ctx, st)
		return
	}
	c.follow(ctx, st)
}

// follow does what the call's turn says: it plays the prompt, or puts the caller
// through.
func (c *Controller) follow(ctx context.Context, st *call) {
	if st.turn.PutThrough {
		c.putThrough(ctx, st)
		return
	}
	c.play(ctx, st, Sounds(st.turn.Prompt), st.turn.Prompt.End)
}

var errNoReturn = errors.New("the dialplan is older than this controller")

// putThrough gives a red caller to a coordinator, who hears of the case from its
// own escalation (red_report). If nobody answers, the call comes back for the
// closing message (unanswered), so that the caller is told no less than without
// a coordinator. If Asterisk will not bring it back, they hear it first.
func (c *Controller) putThrough(ctx context.Context, st *call) {
	count(c.opt.PutThrough)
	err := errNoReturn
	if st.returns {
		octx, cancel := c.op(ctx)
		err = c.ari.SetReturn(octx, st.ch)
		cancel()
	}
	if err != nil {
		c.log.Error("ivr call will not come back if nobody answers; saying the closing message first", "channel", st.ch, "err", err)
		st.throughOn = true
		c.close(ctx, st)
		return
	}
	c.transfer(ctx, st)
}

// close says the closing message of the report.
func (c *Controller) close(ctx context.Context, st *call) {
	st.told = true
	c.play(ctx, st, Sounds(st.turn.Prompt), true)
}

// afterClosing ends the call, or puts it through if that is still to come.
func (c *Controller) afterClosing(ctx context.Context, st *call) {
	if st.throughOn {
		st.throughOn = false
		c.transfer(ctx, st)
		return
	}
	c.end(ctx, st)
}

// unanswered says the closing message to a caller whom no coordinator answered.
// If there is none to say, they hear the fallback's own.
func (c *Controller) unanswered(ctx context.Context, st *call) {
	octx, cancel := c.op(ctx)
	defer cancel()
	pr, err := c.in.Unanswered(octx, st.ch)
	if err != nil {
		c.log.Error("ivr closing message not found", "channel", st.ch, "err", err)
		st.turn.Prompt = intake.Prompt{End: true}
		c.play(ctx, st, []string{fallbackClosing}, true)
		return
	}
	st.turn.Prompt = pr
	c.play(ctx, st, Sounds(pr), true)
}

func (c *Controller) noInput(ctx context.Context, st *call) {
	// A number typed in full with no # is submitted, not lost (ADR-0029 rule 2).
	if _, err := pii.ParsePhone(st.digits); err == nil {
		c.answer(ctx, st, st.digits)
		return
	}
	if st.reprompts >= c.opt.MaxReprompts {
		// Past the first screen the caller has engaged (answered it, or
		// resumed a report): silence is not a pocket dial.
		if st.turn.Call.Shown != intake.KindLanguage {
			c.handOver(ctx, st)
			return
		}
		if !c.opt.SilentToCoordinator {
			c.silentHangup(ctx, st)
		} else if !c.gone(ctx, st) { // or they rang off and Sauti was not told: nobody waits
			st.silent = true
			count(c.opt.PutThrough)
			c.escalate(ctx, st)
			c.transfer(ctx, st)
		}
		return
	}
	st.reprompts++
	st.digits = ""
	c.play(ctx, st, Sounds(st.turn.Prompt), false)
}

// play requests a prompt. Keys are taken once it has started; the no-input
// timer starts when it finishes. A closing prompt that cannot be played is
// followed by an immediate hang-up (its PlaybackFinished would never come);
// a question that cannot be played hands the caller to a coordinator.
func (c *Controller) play(ctx context.Context, st *call, sounds []string, end bool) {
	st.seq++
	pb := st.ch + "-" + strconv.Itoa(st.seq)
	st.current, st.started, st.playing = pb, false, false
	c.stopTimer(st)
	if end {
		st.hangupOn = pb
	}
	octx, cancel := c.op(ctx)
	defer cancel()
	if err := c.ari.Play(octx, st.ch, pb, sounds); errors.Is(err, ari.ErrNotInStasis) {
		c.log.Warn("ivr call already left the application", "channel", st.ch)
		c.leftAtDoor(st)
		c.stopTimer(st)
		st.ended = true
		return
	} else if err != nil {
		c.log.Error("ivr play failed", "channel", st.ch, "err", err)
		switch {
		case end:
			c.afterClosing(ctx, st)
		case st.offered != OfferNothing:
			c.report(ctx, st)
		default:
			c.handOver(ctx, st)
		}
		return
	}
	// The backstop: if the prompt's end is never reported, silence is still
	// counted (PlaybackFinished re-arms the timer at NoInput).
	c.startTimer(st, c.opt.PromptMax+c.opt.NoInput)
}

// handOver passes a call Sauti cannot serve to the dialplan's fallback (a
// recorded message, then the on-call coordinators; hard constraint 14). The
// incident and every answer given so far are already persisted, and a
// redial resumes them. The escalation is recorded first, so the coordinator
// line rings even if the transfer fails; one the store refuses is retried in
// the background, never holding the caller back. The fallback masks the
// caller ID: the coordinator sees Sauti's number and "SAUTI" with the
// reference, never the caller's. If the transfer fails, the call is hung up
// rather than left in silence.
// It reports false only when the call is still in the application: the
// transfer and the hang-up both failed.
func (c *Controller) handOver(ctx context.Context, st *call) bool {
	c.stopTimer(st)
	c.leftAtDoor(st)
	count(c.opt.HandedOver)
	c.escalate(ctx, st)
	return c.transfer(ctx, st)
}

// transfer passes the call to the fallback dialplan. It reports as handOver does.
// A red caller whom Asterisk does not put through hears the closing message, if
// they have not heard it yet, before the call ends.
func (c *Controller) transfer(ctx context.Context, st *call) bool {
	c.stopTimer(st)
	c.present(ctx, st)
	octx, cancel := c.op(ctx)
	defer cancel()
	if err := c.ari.Continue(octx, st.ch, FallbackContext, "s", 1); errors.Is(err, ari.ErrNotInStasis) {
		// Another actor has already moved the call on (a second hand-over,
		// the dialplan) or it has ended: never hang up a caller put through.
		c.log.Warn("ivr call already left the application; not hung up", "channel", st.ch)
		st.ended = true
		return true
	} else if err != nil && st.turn.PutThrough && !st.told {
		c.log.Error("ivr red caller not put through; saying the closing message", "channel", st.ch, "err", err)
		c.close(ctx, st)
		return true
	} else if err != nil {
		c.log.Error("ivr hand-over to the fallback failed; hanging up", "channel", st.ch, "err", err)
		if !c.hangup(ctx, st) {
			st.ended = true
			c.readopt(ctx) // still in the application, with no worker
			return false
		}
		return true
	}
	c.log.Warn("ivr call handed to the coordinator fallback", "channel", st.ch)
	st.ended = true
	return true
}

// retryHandOver records a refused hand-over escalation, every 5 s for up to
// 10 minutes. It is the call's only recorder until it ends (escalating, per
// call ID), and the store's idempotency key, made from the call ID, keeps
// the escalation to one event. A durable retry is
// not possible: the store that refused it is the only place it could go,
// and a database outage pages through P0 alerting.
//
// When the controller stops (ctx ends), one last try is made at once and, if
// it fails, the loss is logged and counted before Wait returns, so an exit
// never drops a retry silently.
func (c *Controller) retryHandOver(ctx context.Context, p *pendingEscalation) {
	defer func() {
		c.pendingMu.Lock()
		c.settledLocked(p)
		c.pendingMu.Unlock()
	}()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	until := time.Now().Add(10 * time.Minute) // a local timer, not a recorded time
	for {
		stopping := false
		select {
		case <-t.C:
		case <-ctx.Done():
			stopping = true
		}
		octx, cancel := c.op(ctx)
		err := c.in.HandOver(octx, p.call, p.reason)
		cancel()
		if err == nil {
			return
		}
		if stopping || !time.Now().Before(until) {
			c.pendingMu.Lock()
			c.lostLocked(p, err)
			c.pendingMu.Unlock()
			return
		}
	}
}

// present gives the fallback the reference to show the coordinator after
// "SAUTI". A failure is logged and the hand-over goes ahead (the coordinator
// then sees "SAUTI" alone): reaching a person comes first (hard constraint
// 14). The caller ID is the dialplan's to mask, never this request's.
func (c *Controller) present(ctx context.Context, st *call) {
	ref := st.turn.Call.Reference
	if ref == "" {
		return
	}
	octx, cancel := c.op(ctx)
	defer cancel()
	if err := c.ari.SetReference(octx, st.ch, ref.Spoken()); err != nil {
		c.log.Error("ivr hand-over reference not set", "channel", st.ch, "err", err)
	}
}

// silentHangup ends a call that has sent no event for a while. Its silence
// may mean another instance (whose newer stream took the application) or
// the dialplan has taken it: a call no longer in this application is left
// alone, never hung up on a coordinator (review R1). If Asterisk cannot be
// asked, the call is hung up as before.
func (c *Controller) silentHangup(ctx context.Context, st *call) {
	if !c.gone(ctx, st) {
		c.end(ctx, st)
	}
}

// gone ends st if Asterisk says that the call is no longer in the application.
func (c *Controller) gone(ctx context.Context, st *call) bool {
	octx, cancel := c.op(ctx)
	defer cancel()
	chans, err := c.ari.ListChannels(octx)
	if err != nil || slices.ContainsFunc(chans, func(ch ari.Channel) bool { return ch.ID == st.ch && ch.App == c.opt.App }) {
		return false
	}
	c.log.Warn("ivr call already left the application", "channel", st.ch)
	c.stopTimer(st)
	st.ended = true
	return true
}

// endGiveUp is how long the controller tries to end a call that Asterisk does
// not hang up.
const endGiveUp = 10 * time.Minute

// end hangs up a call for which nothing is left to do. While Asterisk refuses,
// the caller waits in silence on a line that stays in use, so it is tried again
// every hangupRetry until endGiveUp has passed. The worker stays meanwhile: an
// adoption would put this caller through to a coordinator.
func (c *Controller) end(ctx context.Context, st *call) {
	if c.hangup(ctx, st) {
		return
	}
	if st.refused.IsZero() {
		st.refused = time.Now()
	}
	if time.Since(st.refused) >= endGiveUp {
		c.log.Error("ivr hang-up refused; giving up", "channel", st.ch)
		st.ended = true
		return
	}
	c.startTimer(st, hangupRetry)
}

// hangup asks Asterisk once, and reports whether the call has ended.
func (c *Controller) hangup(ctx context.Context, st *call) bool {
	c.stopTimer(st)
	octx, cancel := c.op(ctx)
	defer cancel()
	if err := c.ari.Hangup(octx, st.ch); err != nil && !errors.Is(err, ari.ErrNotInStasis) {
		c.log.Error("ivr hangup failed", "channel", st.ch, "err", err)
		return false
	}
	st.ended = true
	return true
}

func (c *Controller) stopTimer(st *call) {
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
	st.timerGen++
}

// startTimer arms the no-input timer; when it fires it queues an event to
// the call's own worker, never touching the call from the timer goroutine.
func (c *Controller) startTimer(st *call, after time.Duration) {
	c.stopTimer(st)
	if st.offered != OfferNothing {
		after = min(after, time.Until(st.offerEnds)) // however late the events of its prompt come
	}
	gen, ch := st.timerGen, st.ch
	st.timer = time.AfterFunc(after, func() {
		c.enqueue(ch, item{ev: Event{Type: evNoInput, ChannelID: ch}, gen: gen})
	})
}
