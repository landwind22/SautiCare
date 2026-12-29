package ivr

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/config"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/metrics"
)

// Forwarding calls and coordinator escalation calls (M2 Part B Task 11;
// Build Prompt §10.4; scenarios 7, 8, 11). Like alert calls they run on the
// outbound Stasis application, record nothing, and speak recorded prompts.

// Outbound routes the outbound application's events: an answered call to
// its kind (its first application argument), every other event to all.
type Outbound struct {
	ARI         AlertARI
	App         string // the outbound Stasis application
	Log         *slog.Logger
	Alerts      *AlertCalls
	Forwards    *ForwardCalls
	Coordinator *CoordinatorCalls
	Desk        *DeskCalls // the 912 desk (Option A; ADR-0063)
	Bridge      *Bridge    // the masked bridge's calls (bridge, bridge-leg)
}

type outboundHandler interface {
	Handle(ctx context.Context, e Event)
}

// Handle runs one event to its end; an answered call of no known kind is hung
// up.
func (o Outbound) Handle(ctx context.Context, e Event) {
	for _, h := range o.route(e) {
		h.Handle(ctx, e)
	}
}

// Adopt finds the answered calls that nobody serves: the last leader placed
// them and has gone, or they were answered while the event stream was down.
// Else the person would hear nothing, and their keys would do nothing. It holds
// the lines they are on, so new calls may be placed once it returns. serve then
// begins each call again, because what the person has heard is not known, until
// stream ends. A call that this process serves is left as it is. The bridge has
// an Adopt of its own. ctx is the term's: the calls' timers live as long. An
// error means that Adopt has to run again.
func (o Outbound) Adopt(ctx context.Context) (serve func(stream context.Context), err error) {
	lister, ok := o.ARI.(interface {
		ListChannels(ctx context.Context) ([]ari.Channel, error)
	})
	if !ok {
		return func(context.Context) {}, nil
	}
	chans, err := bounded(ctx, hangupTimeout, lister.ListChannels)
	chans = slices.DeleteFunc(chans, func(ch ari.Channel) bool {
		return ch.App != o.App || !ch.Up || ch.Arg(0) == "bridge" || ch.Arg(0) == "bridge-leg"
	})
	if o.Coordinator != nil {
		o.Coordinator.looked(chans, err == nil)
	}
	if o.Desk != nil && err == nil { // else the calls found before still wait
		o.Desk.looked(chans)
	}
	if err != nil {
		o.Log.Error("answered calls not looked for; trying again", "err", err)
		return nil, err
	}
	kinds := map[string][]ari.Channel{}
	for _, ch := range chans {
		kinds[ch.Arg(0)] = append(kinds[ch.Arg(0)], ch)
	}
	return func(stream context.Context) {
		var all sync.WaitGroup // one slow call holds up no call of another kind
		for _, calls := range kinds {
			all.Go(func() {
				for _, ch := range calls {
					if stream.Err() != nil {
						return // the next look finds the rest
					}
					o.Handle(ctx, Event{Type: EventStasisStart, ChannelID: ch.ID, Args: ch.Args, Found: true})
				}
			})
		}
		all.Wait()
	}, nil
}

// Forget leaves the answered calls to the next leader, at the end of a term.
// The lines of coordinator calls stay held until reconcile, in case that leader
// is this process. The bridge has a Forget of its own.
func (o Outbound) Forget() {
	if o.Alerts != nil {
		o.Alerts.forget()
	}
	if o.Forwards != nil {
		o.Forwards.live.forget()
	}
	if o.Coordinator != nil {
		o.Coordinator.live.forget()
	}
	if o.Desk != nil {
		o.Desk.live.forget()
	}
}

// firstPlay is the number of the prompt before a call's first. A call that was
// found may still play a prompt of the leader before, perhaps this process: the
// numbers must differ, or the end of the one would be taken for the end of the
// other. So each serving of a found call begins at a number of its own.
func firstPlay(e Event) int {
	if e.Found {
		return int(rand.Int64N(1 << 62)) //nolint:gosec // G404: it has to differ, not to be secret
	}
	return 0
}

// alreadyDone reports whether what a found call asks for is recorded already: the
// leader before may have ended after the key and before it said so. Such a call
// says so and ends. If the store does not tell, the call begins again.
func alreadyDone(ctx context.Context, log *slog.Logger, kind string, inc uuid.UUID, ask func(context.Context) (bool, error)) bool {
	done, err := bounded(ctx, factsWait, ask)
	if err != nil {
		log.Error("a "+kind+" call found again may be acknowledged already", "incident", inc, "err", err)
	}
	return done && err == nil
}

// laneDepth is how many events one kind of call may have waiting before the
// event stream itself waits for it.
const laneDepth = 1024

// keyGrace is how long after the end of a term a key that somebody pressed
// before it may still take to be recorded: longer than one store call (3 s), so
// that a key which waits behind a slow one still has its turn.
const keyGrace = 5 * time.Second

// Lanes returns a Handle that gives each kind of call its own queue, so that a
// slow database or Asterisk request for one kind (up to its own deadline)
// never holds back another: a coordinator's key is heard while a bridge call is
// being looked up. One kind's events stay in order. Those still queued when the
// term ends are the next leader's, except a key: the person who pressed it will
// not press it again, and a health centre is called only once. The answer of
// that call may be queued before the key, which means nothing without it. Bridge
// calls are the exception. What is still queued after keyGrace is dropped, and
// the next leader finds each answered call as it is (Adopt).
// wait ends the lanes once the stream has: it returns when the event each is on
// is done.
func (o Outbound) Lanes(ctx context.Context) (handle func(Event), wait func()) {
	return lanesOf(ctx, o.route)
}

func lanesOf(ctx context.Context, route func(Event) []outboundHandler) (handle func(Event), wait func()) {
	waiting := func(h outboundHandler, n int64) { // in the lane, or being handled
		switch h := h.(type) {
		case *ForwardCalls:
			h.live.waiting.Add(n)
		case *CoordinatorCalls:
			h.live.waiting.Add(n)
		case *DeskCalls:
			h.live.waiting.Add(n)
		}
	}
	lanes := map[outboundHandler]chan Event{}
	var running sync.WaitGroup
	keys, over := context.WithCancel(context.WithValue(context.WithoutCancel(ctx), termKey{}, ctx))
	context.AfterFunc(ctx, func() { time.AfterFunc(keyGrace, over) })
	return func(e Event) {
			for _, h := range route(e) {
				lane := lanes[h]
				if lane == nil {
					lane = make(chan Event, laneDepth)
					lanes[h] = lane
					_, bridge := h.(*Bridge)
					running.Go(func() {
						for e := range lane {
							switch {
							case keys.Err() != nil: // too late
							case !bridge && (e.Type == EventDTMF || e.Type == EventStasisStart && !forBridge(e)):
								h.Handle(keys, e)
							case ctx.Err() == nil:
								h.Handle(ctx, e)
							}
							waiting(h, -1)
						}
					})
				}
				waiting(h, 1)
				lane <- e
			}
		}, func() {
			for _, lane := range lanes {
				close(lane)
			}
			running.Wait()
			over()
		}
}

// termKey names the context of the leader's term in the longer one that a key
// is handled with.
type termKey struct{}

// termEnded reports whether the leader's term is over. An answered call is then
// not hung up: the next leader serves it (Adopt).
func termEnded(ctx context.Context) bool {
	if term, ok := ctx.Value(termKey{}).(context.Context); ok {
		return term.Err() != nil
	}
	return ctx.Err() != nil
}

// forBridge reports whether an answered call is the bridge's, whether or not
// this process runs one.
func forBridge(e Event) bool {
	return len(e.Args) > 0 && (e.Args[0] == "bridge" || e.Args[0] == "bridge-leg")
}

// unknown ends an answered call of no known kind.
type unknown struct{ ari AlertARI }

func (u unknown) Handle(ctx context.Context, e Event) {
	if u.ari == nil {
		return
	}
	// A call put through with no bridge in this process (no caller ID or
	// dial template configured): a coordinator answers (rule 14).
	if c, ok := u.ari.(interface {
		Continue(ctx context.Context, channelID, dialContext, extension string, priority int) error
	}); ok && len(e.Args) > 0 && e.Args[0] == "bridge" {
		if err := c.Continue(ctx, e.ChannelID, FallbackContext, "s", 1); err == nil {
			return
		}
	}
	_ = u.ari.Hangup(ctx, e.ChannelID) // not a call Sauti placed: end it
}

// route lists the kinds of call that an event concerns.
func (o Outbound) route(e Event) []outboundHandler {
	byKind := map[string]outboundHandler{}
	if o.Alerts != nil {
		byKind["alert"] = o.Alerts
	}
	if o.Forwards != nil {
		byKind["forward"] = o.Forwards
	}
	if o.Coordinator != nil {
		byKind["escalation"] = o.Coordinator
	}
	if o.Desk != nil {
		byKind["ems-desk"] = o.Desk
	}
	if o.Bridge != nil {
		byKind["bridge"], byKind["bridge-leg"] = o.Bridge, o.Bridge
	}
	if e.Type == EventStasisStart {
		if len(e.Args) > 0 {
			if h, ok := byKind[e.Args[0]]; ok {
				return []outboundHandler{h}
			}
		}
		return []outboundHandler{unknown{o.ARI}}
	}
	// Every other event goes to each kind once (the bridge serves two kinds).
	return slices.DeleteFunc([]outboundHandler{o.Alerts, o.Forwards, o.Coordinator, o.Desk, o.Bridge},
		func(h outboundHandler) bool { return reflect.ValueOf(h).IsNil() })
}

// ForwardStore is the store as forwarding calls see it (op_ivr).
type ForwardStore interface {
	DueForwardCalls(ctx context.Context, limit int) ([]dispatch.ForwardCall, error)
	BeginForwardAttempt(ctx context.Context, incidentID uuid.UUID, facility, channel string) (uuid.UUID, bool, error)
	FinishForwardAttempt(ctx context.Context, attempt uuid.UUID, status, providerRef string) (bool, error)
	MessageFacts(ctx context.Context, incidentID uuid.UUID) (dispatch.MessageFacts, error)
	AcknowledgeForward(ctx context.Context, incidentID uuid.UUID, facility string) (bool, error)
	// ForwardAcknowledged reports whether the health centre has acknowledged it.
	ForwardAcknowledged(ctx context.Context, incidentID uuid.UUID, facility string) (bool, error)
}

// ForwardCallsConfig wires forwarding calls.
type ForwardCallsConfig struct {
	ARI       AlertARI
	Store     ForwardStore
	Dial      string // endpoint template with {number}
	CallerID  string
	Gazetteer location.File // facilities' public numbers; the places the call says
	Ring      time.Duration
	Language  string
	Log       *slog.Logger
	OpTimeout time.Duration
	NoInput   time.Duration // the longest an answered call goes without a key it offers (default DefaultNoInput)
	Lines     *OutgoingLines
	NotPlaced *metrics.Counter
}

// ForwardCalls calls forwarded health centres: press 1 to acknowledge.
type ForwardCalls struct {
	c    ForwardCallsConfig
	live *menuCalls
}

// NewForwardCalls validates the wiring.
func NewForwardCalls(c ForwardCallsConfig) (*ForwardCalls, error) {
	if c.ARI == nil || c.Store == nil || !strings.Contains(c.Dial, "{number}") {
		return nil, errors.New("ivr: forwarding calls need ARI, a store and a dial template with {number}")
	}
	c.Ring, c.Language, c.Log, c.OpTimeout = defaults(c.Ring, c.Language, c.Log, c.OpTimeout)
	if c.NoInput <= 0 {
		c.NoInput = DefaultNoInput
	}
	return &ForwardCalls{c: c, live: &menuCalls{ari: c.ARI, log: c.Log, kind: "forwarding", tag: "f", opTimeout: c.OpTimeout, limit: c.NoInput,
		calls: map[string]*menuCall{}}}, nil
}

// DefaultNoInput is the longest an answered forwarding or coordinator call
// may go without a key it offers before Sauti hangs up (CodeRabbit PR #11):
// an unattended answer cannot hold a coordinator line (or a channel) for ever.
// Most silent calls end sooner, after menuReplays; a long menu is cut off here
// during its last hearing. The escalation, still unacknowledged, rings again
// at its retry interval.
const DefaultNoInput = 2 * time.Minute

func defaults(ring time.Duration, lang string, log *slog.Logger, op time.Duration) (time.Duration, string, *slog.Logger, time.Duration) {
	if ring <= 0 {
		ring = 30 * time.Second
	}
	if lang == "" {
		lang = "en"
	}
	if log == nil {
		log = slog.Default()
	}
	if op <= 0 {
		op = 3 * time.Second
	}
	return ring, lang, log, op
}

// RunOnce calls every forwarded facility not yet called, once each.
func (f *ForwardCalls) RunOnce(ctx context.Context) (int, error) {
	due, err := bounded(ctx, f.c.OpTimeout, func(c context.Context) ([]dispatch.ForwardCall, error) {
		return f.c.Store.DueForwardCalls(c, 50)
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, d := range due {
		claim, err := bounded(ctx, f.c.OpTimeout, func(c context.Context) (claimed, error) {
			id, fresh, err := f.c.Store.BeginForwardAttempt(c, d.IncidentID, d.FacilityID, dispatch.ChannelVoice)
			return claimed{id, fresh}, err
		})
		if err != nil {
			return n, err
		}
		if !claim.fresh {
			continue
		}
		attempt := claim.id
		n++
		// The one call is claimed: it is placed also when the term has just ended.
		// The next leader hears its answer.
		ref, cerr := bounded(context.WithoutCancel(ctx), originateTimeout, func(c context.Context) (string, error) { return f.dial(c, d) })
		status := "sent"
		if cerr != nil {
			status = "unknown"
			if errors.Is(cerr, dispatch.ErrRejected) {
				status = "failed"
			}
			f.c.Log.Error("forwarding call not placed", "incident", d.IncidentID, "facility", d.FacilityID, "err", cerr)
			countNotPlaced(f.c.NotPlaced, cerr)
		}
		if _, err := bounded(context.WithoutCancel(ctx), f.c.OpTimeout, func(c context.Context) (bool, error) {
			return f.c.Store.FinishForwardAttempt(c, attempt, status, ref)
		}); err != nil {
			return n, err
		}
	}
	return n, nil
}

func (f *ForwardCalls) dial(ctx context.Context, d dispatch.ForwardCall) (string, error) {
	for _, fac := range f.c.Gazetteer.Facilities {
		if fac.ID != d.FacilityID {
			continue
		}
		p, err := pii.ParsePhone(fac.Phone)
		if err != nil {
			return "", fmt.Errorf("%w: facility %s has no usable number", dispatch.ErrRejected, fac.ID)
		}
		return f.c.ARI.Originate(ctx, strings.ReplaceAll(f.c.Dial, "{number}", p.E164()), f.c.CallerID,
			[]string{"forward", d.IncidentID.String(), d.FacilityID}, f.c.Ring)
	}
	return "", fmt.Errorf("%w: facility %q is not in the gazetteer in force", dispatch.ErrRejected, d.FacilityID)
}

// Run calls forwarded facilities every interval until ctx ends.
func (f *ForwardCalls) Run(ctx context.Context, every time.Duration, onErr func(error)) error {
	return every_(ctx, every, func() error { _, err := f.RunOnce(ctx); return err }, onErr)
}

// Handle runs answered forwarding calls.
func (f *ForwardCalls) Handle(ctx context.Context, e Event) {
	if e.Type != EventStasisStart {
		f.live.handle(ctx, e)
		return
	}
	if len(e.Args) != 3 {
		_ = hangupFresh(ctx, f.c.ARI, e.ChannelID)
		return
	}
	inc, err := uuid.Parse(e.Args[1])
	if err != nil {
		_ = hangupFresh(ctx, f.c.ARI, e.ChannelID)
		return
	}
	facility := e.Args[2]
	f.live.start(ctx, e, func() *menuCall {
		facts, ok := factsOrEnd(ctx, f.c.ARI, f.c.Store, f.c.Log, f.c.OpTimeout, e.ChannelID, inc)
		if !ok {
			return nil
		}
		return &menuCall{incident: inc, closing: base(f.c.Language) + "forward-acknowledged",
			done: e.Found && alreadyDone(ctx, f.c.Log, "forwarding", inc, func(c context.Context) (bool, error) {
				return f.c.Store.ForwardAcknowledged(c, inc, facility)
			}),
			menu: func(context.Context) []string { return f.sounds(facts) },
			acknowledge: func(c context.Context) error {
				_, err := f.c.Store.AcknowledgeForward(c, inc, facility)
				return err
			}}
	})
}

// factsOrEnd reads what an answered call is about. Without it the call can say
// nothing, so it is hung up rather than left silent, unless the term has ended:
// the next leader serves it then (Adopt).
func factsOrEnd(ctx context.Context, a AlertARI, store interface {
	MessageFacts(ctx context.Context, incidentID uuid.UUID) (dispatch.MessageFacts, error)
}, log *slog.Logger, d time.Duration, ch string, inc uuid.UUID) (dispatch.MessageFacts, bool) {
	facts, err := bounded(ctx, d, func(c context.Context) (dispatch.MessageFacts, error) { return store.MessageFacts(c, inc) })
	if err != nil {
		log.Error("answered call without its incident", "incident", inc, "err", err)
		if !termEnded(ctx) {
			_ = hangupFresh(ctx, a, ch)
		}
	}
	return facts, err == nil
}

func (f *ForwardCalls) sounds(facts dispatch.MessageFacts) []string {
	b := base(f.c.Language)
	out := append([]string{b + "forward-intro"}, spokenNumber(facts.Reference.Spoken())...)
	out = append(out, spokenCondition(f.c.Language, facts)...)
	out = append(out, spokenPlace(f.c.Language, f.c.Gazetteer, facts)...)
	return append(out, b+"forward-options")
}

// CoordinatorStore is the store as coordinator calls see it (op_ivr).
type CoordinatorStore interface {
	ClaimCoordinatorCalls(ctx context.Context, retry time.Duration, limit int) ([]dispatch.CoordinatorCall, error)
	// CoordinatorCallWaits is how long the call that is due longest has been due.
	CoordinatorCallWaits(ctx context.Context, retry time.Duration) (time.Duration, error)
	AcknowledgeCoordinatorCall(ctx context.Context, incidentID uuid.UUID, seq int64) error
	// EscalationAcknowledged reports whether a coordinator has acknowledged the
	// incident's escalations up to seq.
	EscalationAcknowledged(ctx context.Context, incidentID uuid.UUID, seq int64) (bool, error)
	MessageFacts(ctx context.Context, incidentID uuid.UUID) (dispatch.MessageFacts, error)
}

// CoordinatorARI is what coordinator calls need from Asterisk: alert calls'
// operations, and whether a channel still exists (a new term checks the lines
// it holds).
type CoordinatorARI interface {
	AlertARI
	ChannelExists(ctx context.Context, channelID string) (bool, error)
}

// CoordinatorCallsConfig wires coordinator escalation calls.
type CoordinatorCallsConfig struct {
	ARI       CoordinatorARI
	Store     CoordinatorStore
	Endpoint  string // the coordinator line (SAUTI_COORDINATOR_DIAL; a placeholder until P0)
	CallerID  string
	Gazetteer location.File // the places the call says
	Retry     time.Duration // ring again until acknowledged (default 2 min)
	Ring      time.Duration
	Lines     int              // calls the coordinator line takes at once (SAUTI_COORDINATOR_LINES; default 1)
	Now       func() time.Time // the clock (default time.Now)
	Language  string
	Log       *slog.Logger
	OpTimeout time.Duration
	NoInput   time.Duration // the longest an answered call goes without a key it offers (default DefaultNoInput)
	// BackupEndpoint is tier 2 (SAUTI_COORDINATOR_BACKUP_DIAL): rung as well
	// once an escalation has rung BackupAfterCalls times unanswered
	// (escalation.backup_after_calls; default 3). "" is no tier 2.
	BackupEndpoint   string
	BackupAfterCalls int
	// Callers names the callers that the fallback dialplan is putting through to
	// this same line (CallersPutThrough; ADR-0073). Each holds a call of the line,
	// so that Sauti's own call does not make it busy for them. nil: not asked.
	Callers   func(ctx context.Context) ([]string, error)
	NotPlaced *metrics.Counter
}

// callerHolds is the longest that an emergency waits because callers who are put
// through hold the line: three rings of 30 s, and the messages between them. It
// is measured on the emergency that waits longest, by the store's clock. So
// neither a long conversation, nor one caller after another, nor a change of
// leader holds it back for longer: the line is then rung as if no caller held it,
// and after a few rings the backup line too.
const callerHolds = 2 * time.Minute

// CallersPutThrough reads from Asterisk which calls are in the fallback dialplan.
func CallersPutThrough(list func(context.Context) ([]ari.Channel, error)) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		chans, err := list(ctx)
		var out []string
		for _, ch := range chans {
			if ch.Context == FallbackContext && ch.App == "" {
				out = append(out, ch.ID)
			}
		}
		return out, err
	}
}

// ringMargin is how long after the ring time an unanswered call still holds
// its line (the far end may answer at the last moment).
const ringMargin = 10 * time.Second

// CoordinatorCalls rings the coordinator line about every escalation,
// durable and retried until a coordinator presses 1 (rule 3.14).
type CoordinatorCalls struct {
	c    CoordinatorCallsConfig
	live *menuCalls
	mu   sync.Mutex
	// busy holds a line per call placed: until the ring time has passed
	// unanswered, or while it is answered (zero time) until it ends — its
	// StasisEnd, a hang-up after no input, or a new term finding the channel
	// gone (reconcile).
	busy map[string]time.Time
	// rounds holds each incident's tier-2 rounds still live (the line and
	// the backup rung together), by the seq they announce, so an
	// acknowledgement hangs up only the calls it covers, and a call placed
	// after it is hung up at once.
	// shortcut: rounds never acknowledged stay until the process restarts
	// (at most maxRounds per incident); prune by age if tier 2 rings often.
	rounds map[uuid.UUID][]*tierRound
	// unknown is since when Asterisk has not said which calls it holds (zero: it
	// has). One that an earlier leader placed may be on the line.
	unknown time.Time
}

// leftByCallers is how many of the free calls of the line are left once each
// caller who is put through has one. All are if Asterisk or the store does not
// answer, or if an emergency has waited long enough. Fewer would not do: the
// gravest case is rung about first, and not the one that has waited.
func (k *CoordinatorCalls) leftByCallers(ctx context.Context, free int) int {
	if k.c.Callers == nil {
		return free
	}
	ids, err := bounded(ctx, k.c.OpTimeout, k.c.Callers)
	if err != nil {
		k.c.Log.Error("Asterisk did not say which callers are put through; ringing the coordinator line", "err", err)
		return free
	}
	if len(ids) == 0 {
		return free
	}
	waited, err := bounded(ctx, k.c.OpTimeout, func(c context.Context) (time.Duration, error) {
		return k.c.Store.CoordinatorCallWaits(c, k.c.Retry)
	})
	if err != nil {
		k.c.Log.Error("the store did not say how long the coordinator line has not been rung; ringing it", "err", err)
		return free
	}
	if waited >= callerHolds {
		return free
	}
	return max(free-len(ids), 0)
}

// lineUnknownFor is how long a line that may be in use is not rung. After that
// it is: a coordinator who is rung during a call hears of the emergency, and one
// who is not rung does not.
const lineUnknownFor = 15 * time.Second

// looked records whether Asterisk said which calls it holds (Outbound.Adopt).
// The lines of the calls that it found are held before the line may be rung
// again. Serving a call frees its line at the end, also if the call is gone by
// then; if it is never served, because the event stream drops, reconcile does.
func (k *CoordinatorCalls) looked(found []ari.Channel, ok bool) {
	served := map[string]bool{}
	for _, ch := range found {
		served[ch.ID] = k.live.call(ch.ID) != nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if !ok {
		if k.unknown.IsZero() {
			k.unknown = k.c.Now()
		}
		return
	}
	k.unknown = time.Time{}
	for _, ch := range found {
		if ch.Arg(0) == "escalation" && ch.Arg(5) != backupArg && !served[ch.ID] {
			k.busy[ch.ID] = time.Time{} // answered: it holds its line for longer than it would ring
		}
	}
}

// NewCoordinatorCalls validates the wiring.
func NewCoordinatorCalls(c CoordinatorCallsConfig) (*CoordinatorCalls, error) {
	if c.ARI == nil || c.Store == nil || c.Endpoint == "" {
		return nil, errors.New("ivr: coordinator calls need ARI, a store and the coordinator line")
	}
	if c.Retry <= 0 {
		c.Retry = 2 * time.Minute
	}
	if c.Lines <= 0 {
		c.Lines = 1
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	c.Ring, c.Language, c.Log, c.OpTimeout = defaults(c.Ring, c.Language, c.Log, c.OpTimeout)
	if c.NoInput <= 0 {
		c.NoInput = DefaultNoInput
	}
	if c.BackupAfterCalls <= 0 {
		c.BackupAfterCalls = 3
	}
	k := &CoordinatorCalls{c: c, busy: map[string]time.Time{}, rounds: map[uuid.UUID][]*tierRound{}}
	k.live = &menuCalls{ari: c.ARI, log: c.Log, kind: "coordinator", tag: "c", opTimeout: c.OpTimeout, limit: c.NoInput, freed: k.freeLine,
		calls: map[string]*menuCall{}}
	return k, nil
}

// RunOnce rings the coordinator line about each escalation due now.
// Only as many escalations are claimed as the line has free: a line is
// never rung twice at once, and the most severe escalation goes first.
func (k *CoordinatorCalls) RunOnce(ctx context.Context) (int, error) {
	now := k.c.Now()
	k.mu.Lock()
	for ch, until := range k.busy {
		if !until.IsZero() && now.After(until) {
			delete(k.busy, ch)
		}
	}
	free := k.c.Lines - len(k.busy)
	unknown := !k.unknown.IsZero() && now.Sub(k.unknown) < lineUnknownFor
	k.mu.Unlock()
	if free <= 0 || unknown {
		return 0, nil
	}
	if free = k.leftByCallers(ctx, free); free == 0 {
		return 0, nil
	}
	due, err := bounded(ctx, k.c.OpTimeout, func(c context.Context) ([]dispatch.CoordinatorCall, error) {
		return k.c.Store.ClaimCoordinatorCalls(c, k.c.Retry, free)
	})
	if err != nil {
		return 0, err
	}
	for _, d := range due {
		args := []string{"escalation", d.IncidentID.String(), strconv.FormatInt(d.Seq, 10), reasonPairs(d.Reasons, d.Roles), string(d.Reference)}
		// Tier 2: after BackupAfterCalls unanswered rings the backup rings
		// too, from the next ring on (Calls counts the ring being placed). It
		// takes none of the line's calls.
		endpoints := []string{k.c.Endpoint}
		if k.c.BackupEndpoint != "" && d.Calls > k.c.BackupAfterCalls {
			endpoints = append(endpoints, k.c.BackupEndpoint)
		}
		var round *tierRound
		if len(endpoints) > 1 {
			round = k.beginRound(d.IncidentID, d.Seq)
		}
		for i, endpoint := range endpoints {
			if round != nil && round.isAcked(&k.mu) {
				break // acknowledged on an earlier call of this round
			}
			legArgs := args
			if i > 0 {
				legArgs = append(slices.Clone(args), backupArg)
			}
			ch, err := bounded(ctx, originateTimeout, func(c context.Context) (string, error) {
				return k.c.ARI.Originate(c, endpoint, k.c.CallerID, legArgs, k.c.Ring)
			})
			if err != nil {
				// The claim stands: the line is rung again after the retry interval.
				k.c.Log.Error("coordinator call not placed", "incident", d.IncidentID, "calls", d.Calls, "tier", i+1, "err", err)
				countNotPlaced(k.c.NotPlaced, err)
				continue
			}
			// The round was acknowledged while this call was placed: hang it
			// up. A call to the line whose hang-up fails is still ringing and
			// keeps its reservation below.
			if round != nil && !k.addLeg(round, ch) && (k.hangUpLeg(ctx, ch) || i > 0) {
				continue
			}
			if i > 0 {
				continue
			}
			k.mu.Lock()
			// The answer may already have been handled (StasisStart can arrive
			// before Originate returns): its mark stands, or the reservation
			// would lapse while the call is under way.
			if until, answered := k.busy[ch]; !answered || !until.IsZero() {
				k.busy[ch] = now.Add(k.c.Ring + ringMargin)
			}
			k.mu.Unlock()
		}
	}
	return len(due), nil
}

// backupArg marks a tier-2 call in its arguments.
const backupArg = "backup"

// pair is one thing a coordinator call announces: a reason and the role it
// was recorded for ("" for none).
type pair struct{ reason, role string }

// roleCodes are the roles an escalation may carry (incident.ParseEscalated),
// one character each in the call's arguments.
var roleCodes = map[string]byte{"": '-', "vht": 'v', "transporter": 't'}

// reasonPairs carries the claimed (reason, role) pairs in the call's
// arguments, most urgent first: two characters each, the reason's place in
// the registry (base 32) and the role, so every pair the registry allows
// fits one argument. Free of any text; a reason outside the registry is
// spoken as "other".
func reasonPairs(reasons, roles []string) string {
	type code struct{ rank, role int }
	var codes []code
	for i, r := range reasons {
		role := ""
		if i < len(roles) {
			role = roles[i]
		}
		rc, ok := roleCodes[role]
		if !ok {
			rc = '-' // not a role an escalation may carry: the reason alone
		}
		codes = append(codes, code{incident.ReasonRank(r), strings.IndexByte("-vt", rc)})
	}
	slices.SortFunc(codes, func(a, b code) int { return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.role, b.role)) })
	var b strings.Builder
	for _, c := range slices.Compact(codes) {
		b.WriteString(strconv.FormatInt(int64(c.rank), 32))
		b.WriteByte("-vt"[c.role])
	}
	return b.String()
}

// pairsOf reads reasonPairs back; anything else is spoken as "other".
func pairsOf(arg string) []pair {
	var out []pair
	for i := 0; i+1 < len(arg); i += 2 {
		p := pair{reason: "other"}
		if n, err := strconv.ParseInt(arg[i:i+1], 32, 8); err == nil && int(n) < len(incident.EscalationReasons) {
			p.reason = incident.EscalationReasons[n]
		}
		for role, c := range roleCodes {
			if arg[i+1] == c {
				p.role = role
			}
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// Run rings due escalations every interval until ctx ends. It first frees
// the lines of calls that ended unheard (reconcile): Run starts with every
// leadership term and every reconnection of the event stream, exactly when
// end events may have been missed.
func (k *CoordinatorCalls) Run(ctx context.Context, every time.Duration, onErr func(error)) error {
	k.reconcile(ctx)
	return every_(ctx, every, func() error { _, err := k.RunOnce(ctx); return err }, onErr)
}

// reconcile checks every line this process holds against Asterisk. A call's
// StasisEnd goes only to the process holding the outbound websocket, so a
// call that ended while another process led, or while the stream was down,
// would hold its line for ever (with one line, no escalation would ring
// again). A channel Asterisk reports gone (404) frees its line; one that
// still exists keeps it, and so does one Asterisk cannot be asked about: a
// line in use is never rung twice.
func (k *CoordinatorCalls) reconcile(ctx context.Context) {
	k.mu.Lock()
	held := slices.Collect(maps.Keys(k.busy))
	k.mu.Unlock()
	for _, ch := range held {
		live, err := bounded(ctx, k.c.OpTimeout, func(c context.Context) (bool, error) { return k.c.ARI.ChannelExists(c, ch) })
		switch {
		case err != nil:
			if ctx.Err() == nil {
				k.c.Log.Error("coordinator line not checked against Asterisk; kept", "err", err)
			}
		case !live:
			k.live.release(ch)
		}
	}
}

// freeLine frees the line of a call that is over.
func (k *CoordinatorCalls) freeLine(ch string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.busy, ch)
}

// Handle runs answered coordinator calls.
func (k *CoordinatorCalls) Handle(ctx context.Context, e Event) {
	if e.Type != EventStasisStart {
		k.live.handle(ctx, e)
		return
	}
	backup := len(e.Args) == 6 && e.Args[5] == backupArg
	if len(e.Args) != 5 && !backup {
		_ = hangupFresh(ctx, k.c.ARI, e.ChannelID)
		return
	}
	inc, err1 := uuid.Parse(e.Args[1])
	seq, err2 := strconv.ParseInt(e.Args[2], 10, 64)
	if err1 != nil || err2 != nil {
		_ = hangupFresh(ctx, k.c.ARI, e.ChannelID)
		return
	}
	pairs, reference := pairsOf(e.Args[3]), incident.Reference(e.Args[4])
	k.live.start(ctx, e, func() *menuCall {
		// Answered: the line is busy until the call ends, whether or not RunOnce
		// has stored the call yet (CodeRabbit PR #11). The backup line is another
		// phone: its call holds none of the line's calls. A call that is served
		// already does not come here: its line may be free again.
		if !backup {
			k.mu.Lock()
			k.busy[e.ChannelID] = time.Time{}
			k.mu.Unlock()
		}
		if e.Found { // the round of its two tiers was the last leader's
			k.addLeg(k.beginRound(inc, seq), e.ChannelID)
		}
		return &menuCall{incident: inc, closing: base(k.c.Language) + "escalation-acknowledged",
			// On this call, or on the other tier's.
			done: e.Found && alreadyDone(ctx, k.c.Log, "coordinator", inc, func(c context.Context) (bool, error) {
				return k.c.Store.EscalationAcknowledged(c, inc, seq)
			}),
			menu:         k.menu(inc, reference, pairs),
			acknowledge:  func(c context.Context) error { return k.c.Store.AcknowledgeCoordinatorCall(c, inc, seq) },
			acknowledged: func(c context.Context) { k.hangUpOtherLegs(c, inc, seq, e.ChannelID) }}
	})
}

// hangUpOtherLegs ends the other tier's call about an acknowledged incident.
func (k *CoordinatorCalls) hangUpOtherLegs(ctx context.Context, inc uuid.UUID, seq int64, acked string) {
	k.mu.Lock()
	var legs []string
	var live []*tierRound
	for _, r := range k.rounds[inc] {
		if r.seq > seq {
			live = append(live, r) // a newer escalation, not acknowledged
			continue
		}
		r.acked, r.ackedBy = true, acked
		legs = append(legs, r.legs...)
	}
	k.rounds[inc] = live
	k.mu.Unlock()
	for _, ch := range legs {
		if ch != acked {
			k.hangUpLeg(ctx, ch)
		}
	}
}

// tierRound is one tier-2 round: the calls placed for one claimed seq.
type tierRound struct {
	seq     int64
	legs    []string
	acked   bool
	ackedBy string // the call that acknowledged it: never hung up for it
}

// maxRounds bounds the rounds kept per incident.
const maxRounds = 4

func (k *CoordinatorCalls) beginRound(inc uuid.UUID, seq int64) *tierRound {
	k.mu.Lock()
	defer k.mu.Unlock()
	r := &tierRound{seq: seq}
	k.rounds[inc] = append(k.rounds[inc], r)
	if n := len(k.rounds[inc]); n > maxRounds {
		k.rounds[inc] = k.rounds[inc][n-maxRounds:]
	}
	return r
}

func (r *tierRound) isAcked(mu *sync.Mutex) bool {
	mu.Lock()
	defer mu.Unlock()
	return r.acked
}

// addLeg records a call placed for the round. It reports false for a call
// to hang up: the round was acknowledged meanwhile, on another call.
func (k *CoordinatorCalls) addLeg(r *tierRound, ch string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r.acked {
		return ch == r.ackedBy
	}
	r.legs = append(r.legs, ch)
	return true
}

// hangUpLeg ends another call of an acknowledged round and reports whether
// Asterisk took the hang-up. Its line is freed only then; a call still live
// keeps its line and its no-input time.
func (k *CoordinatorCalls) hangUpLeg(ctx context.Context, ch string) bool {
	if _, err := bounded(context.WithoutCancel(ctx), k.c.OpTimeout, func(c context.Context) (struct{}, error) { return struct{}{}, k.c.ARI.Hangup(c, ch) }); err != nil {
		k.c.Log.Error("hanging up the other coordinator call failed; its line stays held", "err", err)
		return false
	}
	k.live.release(ch)
	return true
}

// factsWait bounds how long a coordinator who has picked up waits for the
// incident to be read (ADR-0029 rule 7: a sound within 1-2 s).
const factsWait = time.Second

// menu is what an answered call says, asked for at every hearing. A store that
// does not answer in time never holds the call back: the reference and the
// reasons are said without the facts, and the next hearing asks for them again.
func (k *CoordinatorCalls) menu(inc uuid.UUID, reference incident.Reference, pairs []pair) func(context.Context) []string {
	var facts dispatch.MessageFacts
	var known bool
	return func(ctx context.Context) []string {
		if !known {
			f, err := bounded(ctx, factsWait, func(c context.Context) (dispatch.MessageFacts, error) { return k.c.Store.MessageFacts(c, inc) })
			if err != nil {
				k.c.Log.Error("a coordinator call says no severity or place", "incident", inc, "err", err)
			} else {
				facts, known = f, true
			}
		}
		return k.sounds(reference, facts, pairs)
	}
}

// sounds say which incident, how severe and where, then every reason.
func (k *CoordinatorCalls) sounds(reference incident.Reference, facts dispatch.MessageFacts, pairs []pair) []string {
	b := base(k.c.Language)
	out := append([]string{b + "escalation-intro"}, spokenNumber(reference.Spoken())...)
	out = append(out, spokenCondition(k.c.Language, facts)...)
	out = append(out, spokenPlace(k.c.Language, k.c.Gazetteer, facts)...)
	for _, p := range pairs {
		out = append(out, escalationReasonSound(k.c.Language, p.reason))
		if p.role != "" {
			out = append(out, b+"role-"+p.role) // which role nobody can reach
		}
	}
	return append(out, b+"escalation-options")
}

// originateTimeout bounds placing an outbound call (Asterisk creates the
// channel and answers at once; the ring itself is not waited for).
const originateTimeout = 10 * time.Second

// claimed is an attempt claim's result.
type claimed struct {
	id    uuid.UUID
	fresh bool
}

// bounded runs one store or ARI operation under a deadline of its own: the
// leader's context brings cancellation, never a deadline, so a database or
// Asterisk that hangs would otherwise stall the worker for the whole term.
func bounded[T any](ctx context.Context, d time.Duration, f func(context.Context) (T, error)) (T, error) {
	c, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return f(c)
}

// endAfter plays a closing prompt and returns its playback ID, to hang up on
// once it has been heard (ARI plays asynchronously: hanging up at once would
// cut it off); a prompt that cannot be played ends the call at once. A channel
// that has left the application is somebody else's by now, perhaps a
// coordinator's: it is left alone.
func endAfter(ctx context.Context, a AlertARI, ch, pb string, sounds []string) string {
	err := a.Play(ctx, ch, pb, sounds)
	if err == nil {
		return pb
	}
	if !errors.Is(err, ari.ErrNotInStasis) {
		_ = hangupFresh(ctx, a, ch)
	}
	return ""
}

// hangupTimeout bounds a hang-up made on a deadline of its own.
const hangupTimeout = 3 * time.Second

// hangupRetry is how often a call's final hang-up that Asterisk refused is
// tried again, and hangupGiveUp for how long.
const (
	hangupRetry  = 5 * time.Second
	hangupGiveUp = 2 * time.Minute
)

// hangupFresh hangs up on a deadline of its own: the operation before it
// (a playback or a store call) may have used up ctx's, and a refused
// hang-up would leave the line open.
func hangupFresh(ctx context.Context, a AlertARI, ch string) error {
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hangupTimeout)
	defer cancel()
	return a.Hangup(hctx, ch)
}

// outboundKey reports whether a forwarding or coordinator call takes digit:
// 1 acknowledges, 3 repeats. Any other key is ignored, leaving the prompt
// playing rather than cutting it to silence.
func outboundKey(digit string) bool { return digit == "1" || digit == "3" }

// failed reports a prompt Asterisk could not play (F-03). On an outbound
// call nobody heard what to do: the call ends unanswered, and the alert,
// forward or escalation goes on as for a call that was not picked up (its
// attempt was settled when the call was placed).
func failed(e Event) bool { return e.PlaybackState == playbackFailed }

// cut stops the prompt being heard when a key the menu offers is pressed, so
// the answer is spoken at once rather than queued behind it. It fails if the
// prompt may play on, and *current keeps its name.
func cut(ctx context.Context, a AlertARI, current *string) error {
	if *current == "" {
		return nil
	}
	if err := a.StopPlayback(ctx, *current); err != nil && !errors.Is(err, ari.ErrNotInStasis) { // it had ended
		return err
	}
	*current = ""
	return nil
}

// escalationReasonSound is the reason's recording; a reason outside the
// registry is spoken as "other".
func escalationReasonSound(lang, reason string) string {
	if !slices.Contains(incident.EscalationReasons, reason) {
		reason = "other"
	}
	return "sauti/" + lang + "/escalation-reason-" + reason
}

// OutboundSounds lists the recordings forwarding and coordinator calls play,
// for the prompt catalogue.
func OutboundSounds(copy config.Responder) []string {
	var out []string
	for _, lang := range copy.Languages {
		b := "sauti/" + lang + "/"
		out = append(out, b+"forward-intro", b+"forward-options", b+"forward-acknowledged",
			b+"escalation-intro", b+"escalation-options", b+"escalation-acknowledged", b+"escalation-reason-other",
			b+"role-vht", b+"role-transporter", b+"ems-desk-intro", b+"ems-desk-options", b+"ems-desk-confirmed")
		for _, r := range incident.EscalationReasons {
			out = append(out, b+"escalation-reason-"+r)
		}
	}
	return out
}

func every_(ctx context.Context, every time.Duration, f func() error, onErr func(error)) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := f(); err != nil && ctx.Err() == nil && onErr != nil {
			onErr(err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}
