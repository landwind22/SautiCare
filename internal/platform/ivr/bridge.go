package ivr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/responder"
)

// The masked bridge (M2 Part C Task 13; Build Prompt §10.5; ADR-0028).
//
// A responder calls Sauti's number and chooses to be connected (frontdoor.go).
// Sauti recognises them by their number's keyed hash and their open
// assignments, asks for the last 4 digits of the incident number when they
// hold several, and calls the incident's caller, showing Sauti's number. The
// caller can call back the same way: they are recognised by the number they
// reported from and reach the assigned responder (choosing health worker or
// transport when both are assigned).
// The two legs meet in a mixing bridge. Nothing is recorded, every bridge
// call is logged with its times and result, and neither party's number ever
// reaches the other party, a log line or a payload (hard constraint 5): a
// number is opened only to dial it.

// BridgeStore is the store as the masked bridge sees it (op_ivr).
type BridgeStore interface {
	ResponderByPhone(ctx context.Context, macs []crypto.MAC) (uuid.UUID, bool, error)
	BridgeTargetsForResponder(ctx context.Context, responderID uuid.UUID) ([]dispatch.BridgeTarget, error)
	BridgeTargetsForCaller(ctx context.Context, macs []crypto.MAC) ([]dispatch.BridgeTarget, error)
	CallerContact(ctx context.Context, incidentID uuid.UUID) (incident.SealedContact, bool, error)
	ResponderPhone(ctx context.Context, responderID uuid.UUID) (incident.SealedContact, error)
	BeginBridgeCall(ctx context.Context, incidentID uuid.UUID, initiatedBy string) (uuid.UUID, error)
	// BridgeCallLeft is a bridge call that an earlier leader placed.
	BridgeCallLeft(ctx context.Context, id uuid.UUID) (dispatch.BridgeCallLeft, error)
	BridgeCallAnswered(ctx context.Context, id uuid.UUID) error
	FinishBridgeCall(ctx context.Context, id uuid.UUID, result string) error
	// OpenReportsForCaller finds the open incidents reported from a number,
	// assigned or not: first those that nobody has accepted, then the latest.
	OpenReportsForCaller(ctx context.Context, macs []crypto.MAC) ([]dispatch.OpenReport, error)
	// Escalate records an incident.escalated event for reason, once per
	// scope, and with every > 0 once per server-side window of that length.
	Escalate(ctx context.Context, incidentID uuid.UUID, reason, scope string, every time.Duration) error
}

// BridgeARI is Asterisk as the masked bridge uses it: outbound calls plus a
// mixing bridge (ari.Client).
type BridgeARI interface {
	AlertARI
	Continue(ctx context.Context, channelID, dialContext, extension string, priority int) error
	SetCallerID(ctx context.Context, channelID, number string) error
	CreateBridge(ctx context.Context, bridgeID string) error
	AddToBridge(ctx context.Context, bridgeID, channelID string) error
	DestroyBridge(ctx context.Context, bridgeID string) error
	ListChannels(ctx context.Context) ([]ari.Channel, error)
	ListBridges(ctx context.Context) (map[string][]string, error)
}

// BridgeKeys computes the lookup hashes of a number (crypto.Identifiers).
type BridgeKeys interface {
	PhoneLookupMACs(ctx context.Context, p pii.Phone) ([]crypto.MAC, error)
}

// BridgeConfig wires the masked bridge.
type BridgeConfig struct {
	ARI      BridgeARI
	Store    BridgeStore
	Keys     BridgeKeys
	Opener   Opener
	App      string        // the outbound Stasis application (default sauti-alerts)
	Dial     string        // endpoint template with {number}
	CallerID string        // the number the other party sees: Sauti's (placeholder until P0)
	Ring     time.Duration // how long the other party's phone rings (default 30 s)
	// NoAnswerAfter ends a leg nobody answered (default Ring + 5 s).
	NoAnswerAfter time.Duration
	// NoInput is how long a choice waits for a key, counted from the end of
	// its prompt or from the last key (default 15 s, as on the toll-free
	// line): a silent choice is asked again, and after choiceTries a
	// coordinator takes the call.
	NoInput time.Duration
	// PromptMax is the longest a bridge prompt plays (default 30 s). The
	// wait armed when a prompt starts is PromptMax + NoInput, so a prompt
	// whose end event is lost still ends the wait.
	PromptMax time.Duration
	Language  string // responders hear this one; a caller hears the language they reported in
	// Languages are the ones with recordings. A number with nothing to connect
	// hears all of them (default: Language alone).
	Languages []string
	Log       *slog.Logger
	OpTimeout time.Duration
}

// choiceTries is how many times a choice (the last 4 digits, a role, a
// party) may be keyed wrongly or go unanswered before a coordinator takes
// the call.
const choiceTries = 3

// handOverTries is how many times a hand-over that Asterisk did not take is
// tried, readoptAfter apart, before the caller is hung up. An answer may have
// been lost, and then a hang-up at once would cut off a person who is already
// with a coordinator.
const handOverTries = 3

// choicePrompt is each choice's prompt, asked again after a silent try.
// "coordinator" is offered to a number with nothing to connect: 0 reaches a
// coordinator (ADR-0029 rule 1).
var choicePrompt = map[string][]string{"side": {"bridge-choose-side"}, "role": {"bridge-choose-role"}, "last4": {"bridge-last-four"},
	"coordinator": {"bridge-no-assignment", "bridge-coordinator-option"}}

// EventChannelDestroyed: a channel ended, including a leg never answered.
const EventChannelDestroyed = ari.EventChannelDestroyed

type bridgeCall struct {
	inbound  string // the channel that called in
	leg      string // the call Sauti placed to the other party
	id       uuid.UUID
	bridgeID string
	by       string // initiated_by
	targets  []dispatch.BridgeTarget
	asResp   []dispatch.BridgeTarget // a responder's own assignments
	asCaller []dispatch.BridgeTarget // the responders coming to this number's incidents
	choosing string                  // "last4", "role", "side" or "coordinator" while a choice is awaited
	incident uuid.UUID               // the incident of the call placed (zero: none known)
	lang     string                  // the language the calling party hears
	digits   string
	tries    int
	answered bool
	done     bool
	plays    int
	current  string
	before   []string // of a call that was found: tones that may play as well
	hangupOn string
	timer    *time.Timer // the other party's ring time
	wait     *time.Timer // a choice's no-input time, or the closing prompt's hang-up backstop
	waitGen  int         // bumped whenever the wait is started again or stopped: a stale timer does nothing
	stranded int         // failed hand-overs: while it is not 0, the end of the wait tries again
	logged   bool        // the answer is in the log of bridge calls
}

// Bridge runs bridge calls: the inbound calls put through to it and the legs
// Sauti places for them, on the outbound application.
type Bridge struct {
	c       BridgeConfig
	mu      sync.Mutex // serialises events and the no-answer timers
	calls   map[string]*bridgeCall
	byID    map[uuid.UUID]*bridgeCall
	left    map[string]bool // while Adopt asks Asterisk what is there: the channels that have ended since
	telling sync.WaitGroup  // the quiet escalations being recorded
}

// NewBridge validates the wiring.
func NewBridge(c BridgeConfig) (*Bridge, error) {
	if c.ARI == nil || c.Store == nil || c.Keys == nil || c.Opener == nil || !strings.Contains(c.Dial, "{number}") || c.CallerID == "" {
		return nil, errors.New("ivr: the bridge needs ARI, a store, keys, an opener, a dial template with {number} and Sauti's number")
	}
	c.Ring, c.Language, c.Log, c.OpTimeout = defaults(c.Ring, c.Language, c.Log, c.OpTimeout)
	if c.App == "" {
		c.App = "sauti-alerts"
	}
	if len(c.Languages) == 0 {
		c.Languages = []string{c.Language}
	}
	if c.NoAnswerAfter <= 0 {
		c.NoAnswerAfter = c.Ring + 5*time.Second
	}
	if c.NoInput <= 0 {
		c.NoInput = 15 * time.Second
	}
	if c.PromptMax <= 0 {
		c.PromptMax = 30 * time.Second
	}
	return &Bridge{c: c, calls: map[string]*bridgeCall{}, byID: map[uuid.UUID]*bridgeCall{}}, nil
}

// Handle runs one event of a bridge call.
func (b *Bridge) Handle(ctx context.Context, e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil {
		return // the term has ended: the next leader owns the calls (Forget)
	}
	if b.left != nil && (e.Type == EventStasisEnd || e.Type == EventHangupRequest || e.Type == EventChannelDestroyed) {
		b.left[e.ChannelID] = true
	}
	switch e.Type {
	case EventStasisStart:
		switch {
		case len(e.Args) == 1 && e.Args[0] == "bridge":
			if b.calls[e.ChannelID] == nil { // Adopt may have found the call before its event came
				b.start(ctx, e)
			}
		case len(e.Args) == 2 && e.Args[0] == "bridge-leg":
			b.legAnswered(ctx, e)
		default:
			_ = b.hangup(ctx, e.ChannelID)
		}
	case EventDTMF:
		// Only a key the choice offers cuts the prompt: any other is not
		// input and leaves the prompt playing.
		if st := b.calls[e.ChannelID]; st != nil && !st.done && e.ChannelID == st.inbound && offered(st.choosing, e.Digit) {
			_ = b.cut(ctx, st)
			b.key(ctx, st, e.Digit)
		}
	case EventPlaybackFinished:
		if st := b.calls[e.ChannelID]; st != nil {
			if st.current == e.PlaybackID {
				st.current = ""
				switch {
				case st.done || st.choosing == "":
				case e.PlaybackState == ari.PlaybackFailed:
					// The choice was never heard: no instructions (F-03).
					b.c.Log.Error("bridge prompt not played; to a coordinator", "playback", e.PlaybackID)
					b.toCoordinator(ctx, st)
				default:
					b.arm(ctx, st, b.c.NoInput) // the prompt was heard: the wait runs from its end
				}
			}
			if st.hangupOn != "" && st.hangupOn == e.PlaybackID {
				b.disarm(st)
				_ = b.hangup(ctx, e.ChannelID)
			}
		}
	case EventChannelDestroyed:
		// The other party's leg ended before any answer (a phone off or
		// unreachable): no answer, at once rather than at the ring timeout.
		if st := b.calls[e.ChannelID]; st != nil && e.ChannelID == st.leg && !st.answered && !st.done {
			delete(b.calls, e.ChannelID)
			st.done = true
			if st.timer != nil {
				st.timer.Stop()
			}
			b.teardown(ctx, st, dispatch.BridgeNoAnswer)
			b.noOneAnswered(ctx, st)
			return
		}
		if st := b.calls[e.ChannelID]; st != nil {
			b.ended(ctx, st, e.ChannelID)
		}
	case EventStasisEnd, EventHangupRequest:
		if st := b.calls[e.ChannelID]; st != nil {
			b.ended(ctx, st, e.ChannelID)
		}
	}
}

func (b *Bridge) op(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, b.c.OpTimeout)
}

// start recognises who is calling and what they may be connected to. A
// failure to look them up hands the call to a coordinator (rule 14); only a
// definite "nothing open" is answered as such.
func (b *Bridge) start(ctx context.Context, e Event) {
	st := &bridgeCall{inbound: e.ChannelID, lang: b.c.Language}
	b.calls[e.ChannelID] = st
	octx, cancel := b.op(ctx)
	defer cancel()
	if err := b.c.ARI.Answer(octx, e.ChannelID); err != nil {
		b.c.Log.Error("bridge call not answered", "err", err)
		b.toCoordinator(ctx, st)
		return
	}
	// The caller hears ringing while they are looked up, not dead air
	// (ADR-0029 rule 7). It is the same for every number.
	if err := b.playAs(ctx, st, lookingUp(st.inbound), ari.RingbackTone); err != nil {
		b.c.Log.Warn("bridge ringback not played", "err", err)
	}
	r, err := recognise(octx, b.c.Store, b.c.Keys, e.CallerNumber)
	if err != nil {
		b.c.Log.Error("bridge caller not recognised", "err", err)
		b.toCoordinator(ctx, st)
		return
	}
	st.asResp, st.asCaller = r.asResp, r.asCaller
	switch {
	case len(r.asResp) == 0 && len(r.asCaller) == 0:
		open, err := r.openReports(octx, b.c.Store)
		if err != nil {
			b.c.Log.Error("bridge caller's reports not found", "err", err)
			b.toCoordinator(ctx, st)
			return
		}
		// The same answer, keys and timing for an unknown number, one with
		// nothing open, and one whose report has nobody assigned yet: the
		// bridge never tells who is registered or who has reported
		// (ADR-0028). 0 reaches a coordinator. They asked for a helper who is gone
		// since the front door offered them, and Sauti cannot know for which report:
		// each open one is escalated quietly, off this call's path, so the
		// coordinator line rings.
		for _, o := range open {
			b.telling.Go(func() { b.escalateQuietly(context.WithoutCancel(ctx), o.IncidentID) })
		}
		// Which language they would know is not said either: they hear all.
		st.choosing = "coordinator"
		b.ask(ctx, st, choicePrompt["coordinator"]...)
	case len(r.asResp) > 0 && len(r.asCaller) > 0:
		// A responder who also reported an emergency: which party?
		st.choosing = "side"
		b.ask(ctx, st, choicePrompt["side"]...)
	case len(r.asResp) > 0:
		b.proceed(ctx, st, r.asResp, roleBy(r.asResp[0].Role))
	default:
		b.proceed(ctx, st, r.asCaller, dispatch.BridgeByCaller)
	}
}

// proceed connects at once, or asks which helper (a caller with both roles
// assigned) or which incident (the last 4 digits: a responder with several
// assignments, or a caller whose helpers of one role are on several
// incidents).
func (b *Bridge) proceed(ctx context.Context, st *bridgeCall, targets []dispatch.BridgeTarget, by string) {
	st.targets, st.by, st.tries = targets, by, 0
	b.speakAs(st, targets[0]) // the newest of their reports with a helper
	switch {
	case len(targets) == 1:
		st.choosing = ""
		b.connect(ctx, st, targets[0])
	case by == dispatch.BridgeByCaller && slices.ContainsFunc(targets, func(t dispatch.BridgeTarget) bool { return t.Role != targets[0].Role }):
		st.choosing = "role"
		b.ask(ctx, st, choicePrompt["role"]...)
	default:
		st.choosing = "last4"
		b.ask(ctx, st, choicePrompt["last4"]...)
	}
}

// speakAs takes the language of the report that t is about. The targets of a
// responder have none: they hear the configured one.
func (b *Bridge) speakAs(st *bridgeCall, t dispatch.BridgeTarget) {
	if slices.Contains(b.c.Languages, t.Language) {
		st.lang = t.Language
	}
}

// reach is what a call from one number may be put through to.
type reach struct {
	asResp   []dispatch.BridgeTarget // the callers of the incidents they hold an open assignment on
	asCaller []dispatch.BridgeTarget // the responders assigned to the open incidents the number reported
	self     uuid.UUID               // the responder, if the number is one
	macs     []crypto.MAC            // the number's lookup hashes (nil: withheld or malformed)
}

// openReports finds the open incidents that the number reported.
func (r reach) openReports(ctx context.Context, store BridgeStore) ([]dispatch.OpenReport, error) {
	if len(r.macs) == 0 {
		return nil, nil
	}
	return store.OpenReportsForCaller(ctx, r.macs)
}

// recognise finds what this number may reach. Nobody reaches themselves: an
// incident the responder reported is not one of their callers, and they are
// not one of their own helpers.
func recognise(ctx context.Context, store BridgeStore, keys BridgeKeys, from string) (reach, error) {
	var r reach
	p, perr := pii.ParsePhone(from)
	if perr != nil {
		// A withheld or malformed number is simply not recognised: the
		// caller hears the same "nothing to connect" as an unknown number.
		return r, nil //nolint:nilerr // not recognising a caller is not a failure
	}
	macs, err := keys.PhoneLookupMACs(ctx, p)
	if err != nil {
		return r, err
	}
	r.macs = macs
	self, isResponder, err := store.ResponderByPhone(ctx, macs)
	if err != nil {
		return r, err
	}
	reportedAll, err := store.BridgeTargetsForCaller(ctx, macs)
	if err != nil {
		return r, err
	}
	reported := map[uuid.UUID]bool{}
	for _, t := range reportedAll {
		reported[t.IncidentID] = true
		if !isResponder || t.ResponderID != self {
			r.asCaller = append(r.asCaller, t)
		}
	}
	if isResponder {
		r.self = self
		mine, err := store.BridgeTargetsForResponder(ctx, self)
		if err != nil {
			return r, err
		}
		for _, t := range mine {
			if !reported[t.IncidentID] {
				r.asResp = append(r.asResp, t)
			}
		}
	}
	return r, nil
}

func roleBy(r responder.Role) string {
	if r == responder.RoleTransporter {
		return dispatch.BridgeByTransporter
	}
	return dispatch.BridgeByVHT
}

// offered reports whether the choice under way takes digit: 1 or 2 for a
// party or a role, any digit for the last 4 digits, 0 for a coordinator.
func offered(choosing, digit string) bool {
	switch choosing {
	case "coordinator":
		return digit == "0"
	case "side", "role":
		return digit == "1" || digit == "2"
	case "last4":
		return len(digit) == 1 && digit[0] >= '0' && digit[0] <= '9'
	}
	return false
}

// key takes a key the choice offers: the party (a responder who also
// reported an emergency), the role (a caller with both roles assigned) or one
// of the last 4 digits (a responder with several assignments). It is input:
// the wait starts again from it.
func (b *Bridge) key(ctx context.Context, st *bridgeCall, digit string) {
	b.arm(ctx, st, b.c.NoInput)
	switch st.choosing {
	case "coordinator":
		b.toCoordinator(ctx, st)
		return
	case "side":
		if digit == "1" {
			b.proceed(ctx, st, st.asResp, roleBy(st.asResp[0].Role))
		} else {
			b.proceed(ctx, st, st.asCaller, dispatch.BridgeByCaller)
		}
		return
	case "role":
		want := map[string]responder.Role{"1": responder.RoleVHT, "2": responder.RoleTransporter}[digit]
		var match []dispatch.BridgeTarget
		for _, t := range st.targets {
			if t.Role == want {
				match = append(match, t)
			}
		}
		if len(match) == 0 {
			b.again(ctx, st, choicePrompt["role"]...)
			return
		}
		// Helpers of that role on several incidents: which incident?
		b.proceed(ctx, st, match, st.by)
		return
	}
	st.digits += digit
	if len(st.digits) < 4 {
		return
	}
	var match []dispatch.BridgeTarget
	for _, t := range st.targets {
		if strings.HasSuffix(string(t.Reference), st.digits) {
			match = append(match, t)
		}
	}
	st.digits = ""
	if len(match) == 1 {
		st.choosing = ""
		if st.by != dispatch.BridgeByCaller {
			st.by = roleBy(match[0].Role) // a responder's role on that incident
		}
		b.connect(ctx, st, match[0])
		return
	}
	b.again(ctx, st, "bridge-last-four-again")
}

// again counts a wrong or silent try: the choice is asked again, and after
// choiceTries a coordinator takes the call (rule 14).
func (b *Bridge) again(ctx context.Context, st *bridgeCall, sounds ...string) {
	st.digits = ""
	if st.tries++; st.tries >= choiceTries {
		b.toCoordinator(ctx, st)
		return
	}
	b.ask(ctx, st, sounds...)
}

// ask plays a choice's prompt and starts its wait, long enough for the
// prompt and the no-input time after it. A prompt that cannot be played
// leaves the caller without instructions, so a coordinator takes the call at
// once (rule 14), whatever tries remain.
func (b *Bridge) ask(ctx context.Context, st *bridgeCall, sounds ...string) {
	langs := []string{st.lang}
	if st.choosing == "coordinator" {
		langs = b.c.Languages
	}
	var media []string
	for _, lang := range langs {
		for _, s := range sounds {
			media = append(media, base(lang)+s)
		}
	}
	if err := b.play(ctx, st, media...); err != nil {
		b.c.Log.Error("bridge prompt not played; to a coordinator", "prompt", sounds[0], "err", err)
		b.toCoordinator(ctx, st)
		return
	}
	b.arm(ctx, st, time.Duration(len(langs))*b.c.PromptMax+b.c.NoInput)
}

// arm starts the call's wait again, ending d from now. It runs under b.mu,
// and so does the timer's work (noInput). ctx is the leader's term.
func (b *Bridge) arm(ctx context.Context, st *bridgeCall, d time.Duration) {
	b.disarm(st)
	gen := st.waitGen
	st.wait = time.AfterFunc(d, func() { b.noInput(ctx, st, gen) })
}

// disarm stops the call's wait; a timer already firing finds its generation
// gone and does nothing.
func (b *Bridge) disarm(st *bridgeCall) {
	st.waitGen++
	if st.wait != nil {
		st.wait.Stop()
		st.wait = nil
	}
}

// noInput ends a wait that ran out: a choice heard no key it offers (a
// silent try: asked again, or a coordinator after choiceTries), a closing
// prompt's end never arrived (the call is hung up all the same), or something
// that Asterisk refused is tried again.
func (b *Bridge) noInput(ctx context.Context, st *bridgeCall, gen int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if st.waitGen != gen || ctx.Err() != nil { // after its term the next leader owns the call (Forget)
		return
	}
	st.wait = nil
	switch {
	case st.stranded > 0:
		b.toCoordinator(ctx, st)
	case st.hangupOn != "":
		_ = b.hangup(ctx, st.inbound)
	case !st.done && st.answered && st.current != "":
		go b.quietAgain(ctx, st, st.current)
	case !st.done && st.choosing != "":
		octx, cancel := b.op(ctx)
		defer cancel()
		_ = b.cut(octx, st)
		b.again(ctx, st, choicePrompt[st.choosing]...)
	}
}

// connect logs the bridge call, puts the caller in a mixing bridge with a
// hold prompt and calls the other party, showing Sauti's number.
func (b *Bridge) connect(ctx context.Context, st *bridgeCall, t dispatch.BridgeTarget) {
	b.disarm(st)     // the choice is made
	b.speakAs(st, t) // perhaps not the report whose language the choice was asked in
	octx, cancel := b.op(ctx)
	defer cancel()
	id, err := b.c.Store.BeginBridgeCall(octx, t.IncidentID, st.by)
	if err != nil {
		b.c.Log.Error("bridge call not begun", "incident", t.IncidentID, "err", err)
		b.toCoordinator(ctx, st)
		return
	}
	st.id, st.bridgeID, st.incident = id, bridgePrefix+id.String(), t.IncidentID
	b.byID[id] = st
	endpoint, err := b.endpoint(octx, st.by, t)
	if err == nil {
		err = b.c.ARI.CreateBridge(octx, st.bridgeID)
	}
	if err == nil {
		// Rule 5: the calling party presents Sauti's number from here on, so
		// joining the bridge never sends the other party theirs as a
		// connected-line update.
		err = b.c.ARI.SetCallerID(octx, st.inbound, b.c.CallerID)
	}
	if err == nil {
		// Asterisk takes a channel's requests in turn: a tone still playing
		// would hold up the join for ever.
		if err = b.cut(octx, st); err == nil {
			err = b.c.ARI.AddToBridge(octx, st.bridgeID, st.inbound)
		}
	}
	if err != nil {
		b.fail(ctx, st, err)
		return
	}
	// The connecting prompt, then ringback until the other party answers
	// (never dead air, which a basic-phone user takes for a dropped call).
	if err := b.playAs(ctx, st, ringing(st.inbound), base(st.lang)+"bridge-connecting", ari.RingbackTone); err != nil {
		// The other party is called all the same; the caller hears silence
		// until the answer.
		b.c.Log.Warn("bridge connecting prompt not played", "bridge_call", id, "err", err)
	}
	octx2, cancel2 := context.WithTimeout(ctx, originateTimeout)
	defer cancel2()
	leg, err := b.c.ARI.Originate(octx2, endpoint, b.c.CallerID, []string{"bridge-leg", id.String()}, b.c.Ring)
	if err != nil {
		b.fail(ctx, st, err)
		return
	}
	st.leg = leg
	b.calls[leg] = st
	st.timer = time.AfterFunc(b.c.NoAnswerAfter, func() { b.noAnswer(ctx, st) })
	b.c.Log.Info("bridge call placed", "bridge_call", id, "incident", t.IncidentID, "by", st.by)
}

// endpoint opens the other party's number only to dial it.
func (b *Bridge) endpoint(ctx context.Context, by string, t dispatch.BridgeTarget) (string, error) {
	var c incident.SealedContact
	var err error
	if by == dispatch.BridgeByCaller {
		c, err = b.c.Store.ResponderPhone(ctx, t.ResponderID)
	} else {
		var ok bool
		c, ok, err = b.c.Store.CallerContact(ctx, t.IncidentID)
		if err == nil && !ok {
			err = errors.New("the incident has no number to call back")
		}
	}
	if err != nil {
		return "", err
	}
	raw, err := b.c.Opener.Open(ctx, c.Sealed, c.AAD)
	if err != nil {
		return "", err
	}
	p, err := pii.ParsePhone(string(raw))
	if err != nil {
		return "", fmt.Errorf("%w: the stored number is not a phone number", dispatch.ErrRejected)
	}
	return strings.ReplaceAll(b.c.Dial, "{number}", p.E164()), nil
}

// legAnswered joins the answered party to the bridge.
func (b *Bridge) legAnswered(ctx context.Context, e Event) {
	id, err := uuid.Parse(e.Args[1])
	st := b.byID[id]
	if err != nil || st == nil || st.done {
		_ = b.hangup(ctx, e.ChannelID) // not a call this process placed, or already over
		return
	}
	if st.answered {
		return // Adopt found the answer before its event came
	}
	st.leg, st.answered = e.ChannelID, true
	b.calls[e.ChannelID] = st
	if st.timer != nil {
		st.timer.Stop()
	}
	b.quiet(ctx, st)
	octx, cancel := b.op(ctx)
	defer cancel()
	if err := b.c.ARI.AddToBridge(octx, st.bridgeID, e.ChannelID); err != nil {
		b.fail(ctx, st, err)
		return
	}
	b.logAnswer(ctx, st)
}

// logAnswer records the answer. A record that fails is tried again when the
// call ends (finish).
func (b *Bridge) logAnswer(ctx context.Context, st *bridgeCall) {
	if _, err := bounded(context.WithoutCancel(ctx), b.c.OpTimeout, func(c context.Context) (struct{}, error) {
		return struct{}{}, b.c.Store.BridgeCallAnswered(c, st.id)
	}); err != nil {
		b.c.Log.Error("bridge answer not logged", "bridge_call", st.id, "err", err)
		return
	}
	st.logged = true
}

// ended: either party hung up — the other is hung up and the call logged.
func (b *Bridge) ended(ctx context.Context, st *bridgeCall, ch string) {
	delete(b.calls, ch)
	b.disarm(st)
	if st.done {
		return
	}
	st.done = true
	if st.timer != nil {
		st.timer.Stop()
	}
	result := dispatch.BridgeNoAnswer
	if st.answered {
		result = dispatch.BridgeConnected
	}
	b.teardown(ctx, st, result)
	if other := map[bool]string{true: st.leg, false: st.inbound}[ch == st.inbound]; other != "" {
		_ = b.hangup(ctx, other)
	}
}

// noAnswer: the other party's phone rang out.
func (b *Bridge) noAnswer(ctx context.Context, st *bridgeCall) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if st.done || st.answered || ctx.Err() != nil {
		return
	}
	st.done = true
	b.teardown(ctx, st, dispatch.BridgeNoAnswer)
	if st.leg != "" {
		_ = b.hangup(ctx, st.leg)
	}
	b.noOneAnswered(ctx, st)
}

// quietWindow bounds the quiet escalation of an open report found on the
// bridge: at most once per incident per window, measured by the database's
// clock, however often the number calls (quietScope is its key).
const (
	quietWindow = 10 * time.Minute
	quietScope  = "bridge-open"
)

func (b *Bridge) escalateQuietly(ctx context.Context, id uuid.UUID) {
	if _, err := bounded(ctx, b.c.OpTimeout, func(c context.Context) (struct{}, error) {
		return struct{}{}, b.c.Store.Escalate(c, id, incident.ReasonBridgeUnanswered, quietScope, quietWindow)
	}); err != nil {
		b.c.Log.Error("bridge escalation not recorded", "incident", id, "err", err)
	}
}

// Wait returns once each quiet escalation is recorded or has failed. Call it when no
// more events come: a process that ends before would lose them, and nobody would
// hear of these callers.
func (b *Bridge) Wait() { b.telling.Wait() }

// noOneAnswered ends a call whose other party did not answer. A responder
// hears so; a caller, who reached nobody, goes to a coordinator.
func (b *Bridge) noOneAnswered(ctx context.Context, st *bridgeCall) {
	if st.by == dispatch.BridgeByCaller {
		b.unanswered(ctx, st, st.incident)
		return
	}
	b.closing(ctx, st, "bridge-no-answer")
}

// unanswered hands a caller who reached nobody to a coordinator, with the
// incident escalated so the coordinator line rings even if the transfer
// fails (ADR-0029 rule 3). A failed escalation is logged; the transfer goes
// ahead.
func (b *Bridge) unanswered(ctx context.Context, st *bridgeCall, id uuid.UUID) {
	_ = b.escalate(ctx, st, id)
	b.toCoordinator(ctx, st)
}

// escalate records, once per call, that its caller reached nobody. The next
// leader may have to try again, and it knows a placed call by its ID.
func (b *Bridge) escalate(ctx context.Context, st *bridgeCall, id uuid.UUID) error {
	scope := st.id.String()
	if st.id == (uuid.UUID{}) {
		scope = st.inbound // no call was placed
	}
	_, err := bounded(context.WithoutCancel(ctx), b.c.OpTimeout, func(c context.Context) (struct{}, error) {
		return struct{}{}, b.c.Store.Escalate(c, id, incident.ReasonBridgeUnanswered, "bridge:"+scope, 0)
	})
	if err != nil {
		b.c.Log.Error("bridge escalation not recorded", "incident", id, "err", err)
	}
	return err
}

// fail ends a bridge call that could not be placed: a coordinator takes the
// caller (rule 14), and an answered other party is not left in silence. What
// failed because the term ended is left alone: the next leader finds both
// (Adopt), and may already have put them through.
func (b *Bridge) fail(ctx context.Context, st *bridgeCall, err error) {
	if ctx.Err() != nil {
		b.c.Log.Warn("bridge call left to the next leader", "bridge_call", st.id, "err", err)
		b.leave(ctx, st)
		return
	}
	b.c.Log.Error("bridge call failed", "bridge_call", st.id, "err", err)
	if st.timer != nil {
		st.timer.Stop()
	}
	b.teardown(ctx, st, dispatch.BridgeFailed)
	if st.leg != "" {
		_ = b.hangup(ctx, st.leg)
	}
	b.toCoordinator(ctx, st)
}

// toCoordinator hands the caller to the dialplan's fallback, which rings a
// coordinator. If Asterisk does not take that, it is tried again; in the end
// the call is hung up, so that the caller can dial again, and the incident, if
// one is known, is escalated.
func (b *Bridge) toCoordinator(ctx context.Context, st *bridgeCall) {
	st.done = true
	b.disarm(st)
	octx, cancel := b.op(ctx)
	defer cancel()
	// Asterisk says yes to a hand-over at once, but does it only when nothing
	// plays any more, and the ringing tone has no end.
	err := b.cut(octx, st)
	if err == nil {
		err = b.c.ARI.Continue(octx, st.inbound, FallbackContext, "s", 1)
	}
	switch {
	case errors.Is(err, ari.ErrNotInStasis):
		// It has ended, or somebody has already taken it: never hang up a
		// caller who was put through.
		b.c.Log.Warn("bridge call already left the application; not hung up", "channel", st.inbound)
		delete(b.calls, st.inbound)
	case err == nil:
		st.stranded = 0
	case ctx.Err() != nil:
		b.c.Log.Warn("bridge hand-over left to the next leader", "channel", st.inbound, "err", err)
		b.leave(ctx, st)
	default:
		if st.stranded++; st.stranded >= handOverTries {
			b.c.Log.Error("bridge hand-over to a coordinator failed; hanging up if the caller is still here", "channel", st.inbound, "tries", st.stranded, "err", err)
			if st.stranded == handOverTries && st.incident != (uuid.UUID{}) {
				_ = b.escalate(ctx, st, st.incident)
			}
			if b.hangUpStranded(ctx, st) {
				return
			}
		}
		b.c.Log.Warn("bridge hand-over to a coordinator failed; trying again", "channel", st.inbound, "err", err)
		b.arm(ctx, st, readoptAfter)
	}
}

// hangUpStranded ends a call that cannot be handed over, if Asterisk says that
// it is still here: the answer to the last hand-over may have been lost, and
// the caller be talking to a coordinator. It reports whether the call is over
// for this process.
func (b *Bridge) hangUpStranded(ctx context.Context, st *bridgeCall) bool {
	octx, cancel := b.op(ctx)
	defer cancel()
	chans, err := b.c.ARI.ListChannels(octx)
	if err != nil {
		return false
	}
	if !slices.ContainsFunc(chans, func(ch ari.Channel) bool { return ch.ID == st.inbound && ch.App == b.c.App }) {
		delete(b.calls, st.inbound)
		return true
	}
	if err := b.hangup(ctx, st.inbound); err != nil && !errors.Is(err, ari.ErrNotInStasis) {
		return false
	}
	st.stranded = 0
	return true
}

// Forget stops the timers of every call and forgets the calls. outboundTerm
// calls it when the leader's term ends: the next leader finds the calls (Adopt)
// and owns their timing, and an old timer would hang up on a person whom that
// leader has already put through.
func (b *Bridge) Forget() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, st := range b.calls {
		b.disarm(st)
		if st.timer != nil {
			st.timer.Stop()
		}
		st.done = true // for a timer that is already waiting for b.mu
	}
	clear(b.calls)
	clear(b.byID)
}

// bridgePrefix begins the ID of each mixing bridge; the bridge call's ID ends it.
const bridgePrefix = "bridge-"

// AdoptLost runs Adopt once after the event stream (re)connects, and again
// until Asterisk answers. It is one of the outbound leader's loops, which
// start again with the stream. The calls that it adopts belong to the term:
// their tries go on after stream has ended.
func (b *Bridge) AdoptLost(term, stream context.Context) error {
	for wait := adoptGrace; ; wait = readoptAfter {
		select {
		case <-stream.Done():
			return stream.Err()
		case <-time.After(wait):
		}
		err := b.Adopt(term)
		if err == nil {
			return nil
		}
		b.c.Log.Error("bridge calls not adopted; trying again", "err", err)
	}
}

// Adopt takes over the bridge calls that an earlier leader left behind.
// Asterisk keeps a call in the application when the process serving it ends,
// so a caller still being asked something, or waiting for an answer, would
// hear silence: a coordinator takes them (hard constraint 14). Two people who
// are already talking are left to talk; their call is logged and torn down as
// usual when one of them hangs up. A party who answered Sauti's call while
// nobody listened is joined to it if it is still open here, and hung up if not.
// An error means that Adopt has to run again.
func (b *Bridge) Adopt(ctx context.Context) error {
	b.mu.Lock()
	b.left = map[string]bool{}
	b.mu.Unlock()
	octx, cancel := b.op(ctx)
	defer cancel()
	chans, err := b.c.ARI.ListChannels(octx)
	var bridges map[string][]string
	if err == nil {
		bridges, err = b.c.ARI.ListBridges(octx)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	left := b.left
	b.left = nil
	if err == nil {
		err = ctx.Err() // the term has ended meanwhile: the next leader owns the calls
	}
	if err != nil {
		return err // who is talking is unknown: cut nobody off
	}
	// A channel that ended meanwhile sends no other event: it is not there.
	chans = slices.DeleteFunc(chans, func(ch ari.Channel) bool { return left[ch.ID] })
	for id, members := range bridges {
		bridges[id] = slices.DeleteFunc(members, func(ch string) bool { return left[ch] })
	}
	var unrecorded error
	for _, ch := range chans {
		if ch.App != b.c.App || ch.Arg(0) != "bridge" || b.calls[ch.ID] != nil {
			continue
		}
		st := &bridgeCall{inbound: ch.ID, lang: b.c.Language}
		b.calls[ch.ID] = st
		for bridgeID, members := range bridges {
			id, err := uuid.Parse(strings.TrimPrefix(bridgeID, bridgePrefix))
			if err != nil || !slices.Contains(members, ch.ID) {
				continue
			}
			st.id, st.bridgeID, st.current = id, bridgeID, ringing(ch.ID)
			if i := slices.IndexFunc(members, func(m string) bool { return m != ch.ID }); i >= 0 {
				st.leg, st.answered = members[i], true
			}
		}
		if st.id == (uuid.UUID{}) {
			// In no bridge: still being looked up, or its bridge was destroyed before
			// the ringing had stopped. Both tones are known by name.
			st.current, st.before = lookingUp(ch.ID), []string{ringing(ch.ID)}
		}
		if st.answered {
			b.byID[st.id], b.calls[st.leg] = st, st
			b.quiet(ctx, st)     // the last leader may have ended before it stopped the ringing
			b.logAnswer(ctx, st) // or logged the answer
			b.c.Log.Info("bridge call taken over; both parties are talking", "bridge_call", st.id)
			continue
		}
		b.c.Log.Warn("bridge call found with nobody serving it; to a coordinator", "channel", ch.ID)
		if st.id != (uuid.UUID{}) { // else the caller was still being asked something: no call was placed
			unrecorded = errors.Join(unrecorded, b.recordLeft(ctx, st))
			delete(bridges, st.bridgeID)
		}
		b.toCoordinator(ctx, st) // whether or not it could be recorded
	}
	for _, ch := range chans {
		if ch.App != b.c.App || ch.Arg(0) != "bridge-leg" || !ch.Up || b.calls[ch.ID] != nil && b.calls[ch.ID].answered {
			continue
		}
		id, err := uuid.Parse(ch.Arg(1))
		if st := b.byID[id]; err == nil && st != nil && !st.done {
			b.legAnswered(ctx, Event{ChannelID: ch.ID, Args: ch.Args})
			continue
		}
		b.c.Log.Warn("answered party found with nobody to talk to; hung up", "channel", ch.ID)
		_ = b.hangup(ctx, ch.ID)
	}
	// A bridge that nobody serves and no caller waits in: they have gone, or
	// were handed over before their incident could be escalated.
	for bridgeID := range bridges {
		name, ours := strings.CutPrefix(bridgeID, bridgePrefix)
		if id, err := uuid.Parse(name); ours && err == nil && b.byID[id] == nil {
			unrecorded = errors.Join(unrecorded, b.recordLeft(ctx, &bridgeCall{id: id, bridgeID: bridgeID}))
		}
	}
	return unrecorded
}

// recordLeft escalates the incident of a call that an earlier leader placed,
// then logs the call's end and destroys its bridge. The bridge comes last: its
// name is all that leads the next try, or the next leader, to the incident.
func (b *Bridge) recordLeft(ctx context.Context, st *bridgeCall) error {
	left, err := bounded(context.WithoutCancel(ctx), b.c.OpTimeout, func(c context.Context) (dispatch.BridgeCallLeft, error) {
		return b.c.Store.BridgeCallLeft(c, st.id)
	})
	if err != nil {
		b.c.Log.Error("incident of a bridge call not read; not escalated yet", "bridge_call", st.id, "err", err)
		return err
	}
	// A caller who is not there any more may have talked, or been told already.
	if left.Incident != (uuid.UUID{}) && (st.inbound != "" || left.Waiting) {
		st.incident = left.Incident
		if err := b.escalate(ctx, st, left.Incident); err != nil {
			return err
		}
	}
	result := dispatch.BridgeFailed
	if st.logged = left.Answered; st.logged {
		result = dispatch.BridgeConnected
	}
	b.teardown(ctx, st, result)
	return nil
}

// teardown logs the result and destroys the bridge, each in a time of its
// own: a slow log write must not leave the bridge behind.
func (b *Bridge) teardown(ctx context.Context, st *bridgeCall, result string) {
	bg := context.WithoutCancel(ctx)
	if st.id != (uuid.UUID{}) {
		answer := result == dispatch.BridgeConnected && !st.logged
		if err := b.finish(bg, st.id, answer, result); err != nil {
			b.c.Log.Error("bridge call end not logged; trying again", "bridge_call", st.id, "err", err)
			go b.finishLater(bg, st.id, answer, result)
		}
		delete(b.byID, st.id)
	}
	if st.leg != "" {
		delete(b.calls, st.leg)
	}
	if st.bridgeID != "" {
		if _, err := bounded(ctx, b.c.OpTimeout, func(c context.Context) (struct{}, error) {
			return struct{}{}, b.c.ARI.DestroyBridge(c, st.bridgeID)
		}); err != nil {
			b.c.Log.Warn("bridge not destroyed", "bridge_call", st.id, "err", err)
		}
	}
}

// finish logs how a bridge call ended. The log takes no "connected" without the
// answer, so that goes first if it is not there yet. A repeat changes nothing.
func (b *Bridge) finish(ctx context.Context, id uuid.UUID, answer bool, result string) error {
	if answer {
		if _, err := bounded(ctx, b.c.OpTimeout, func(c context.Context) (struct{}, error) {
			return struct{}{}, b.c.Store.BridgeCallAnswered(c, id)
		}); err != nil {
			return err
		}
	}
	_, err := bounded(ctx, b.c.OpTimeout, func(c context.Context) (struct{}, error) {
		return struct{}{}, b.c.Store.FinishBridgeCall(c, id, result)
	})
	return err
}

// finishFor is how long the end of a call is tried again while the database
// does not take it: a failover is over by then.
const finishFor = 10 * time.Minute

// finishLater keeps trying finish, off the call's path.
func (b *Bridge) finishLater(ctx context.Context, id uuid.UUID, answer bool, result string) {
	until := time.Now().Add(finishFor) // a local timer, not a recorded time
	for {
		time.Sleep(readoptAfter)
		err := b.finish(ctx, id, answer, result)
		if err == nil {
			return
		}
		if time.Now().After(until) {
			b.c.Log.Error("bridge call end lost", "bridge_call", id, "result", result, "err", err)
			return
		}
	}
}

func (b *Bridge) closing(ctx context.Context, st *bridgeCall, sound string) {
	octx, cancel := b.op(ctx)
	defer cancel()
	_ = b.cut(octx, st)
	st.plays++
	pb := fmt.Sprintf("%s-b%d", st.inbound, st.plays)
	if err := b.c.ARI.Play(octx, st.inbound, pb, []string{base(st.lang) + sound}); err != nil {
		if !errors.Is(err, ari.ErrNotInStasis) {
			_ = b.hangup(ctx, st.inbound)
		}
		return
	}
	st.hangupOn, st.current = pb, pb
	// The hang-up follows the prompt's end event; should that be lost, the
	// call still ends.
	b.arm(ctx, st, b.c.PromptMax+b.c.NoInput)
}

// play plays media to the calling party in place of what they hear now: the
// prompt a key cuts.
func (b *Bridge) play(ctx context.Context, st *bridgeCall, media ...string) error {
	st.plays++
	return b.playAs(ctx, st, fmt.Sprintf("%s-b%d", st.inbound, st.plays), media...)
}

// lookingUp is the playback of the tone that a caller hears while their number
// is looked up, and ringing the one while the other phone rings. The next
// leader can name both, and so stop them (Adopt).
func lookingUp(channel string) string { return channel + "-lookup" }
func ringing(channel string) string   { return channel + "-ringing" }

func (b *Bridge) playAs(ctx context.Context, st *bridgeCall, pb string, media ...string) error {
	octx, cancel := b.op(ctx)
	defer cancel()
	if err := b.cut(octx, st); err != nil {
		return err
	}
	st.current = pb // whatever Play says: its answer may be lost, and the tone still plays
	return b.c.ARI.Play(octx, st.inbound, pb, media)
}

// cut stops what the calling party hears. A ringing tone that plays on would
// hold up all that comes after it, so what could not be stopped stays the
// current playback, to be stopped later.
func (b *Bridge) cut(ctx context.Context, st *bridgeCall) error {
	stop := func(pb string) error {
		if err := b.c.ARI.StopPlayback(ctx, pb); err != nil && !errors.Is(err, ari.ErrNotInStasis) {
			return err
		}
		return nil
	}
	for ; len(st.before) > 0; st.before = st.before[1:] {
		if err := stop(st.before[0]); err != nil {
			return err
		}
	}
	if st.current == "" {
		return nil
	}
	if err := stop(st.current); err != nil {
		return err
	}
	st.current = ""
	return nil
}

// leave leaves the caller to the next leader, once the term has ended. That may
// be an older release, which does not know the tone of a lookup: it is stopped
// here, or that leader's hand-over would wait for its end.
func (b *Bridge) leave(ctx context.Context, st *bridgeCall) {
	octx, cancel := b.op(context.WithoutCancel(ctx))
	defer cancel()
	if err := b.cut(octx, st); err != nil {
		b.c.Log.Warn("tone not stopped at the end of the term", "channel", st.inbound, "err", err)
	}
}

// quiet stops the ringing of a call whose other party has answered. It is
// tried until it stops: the two would have to talk over it.
func (b *Bridge) quiet(ctx context.Context, st *bridgeCall) {
	octx, cancel := b.op(ctx)
	defer cancel()
	if err := b.cut(octx, st); err != nil {
		b.c.Log.Warn("ringing tone not stopped; trying again", "bridge_call", st.id, "err", err)
		b.arm(ctx, st, readoptAfter)
	}
}

// quietAgain is the next try. Asterisk is asked without the lock: it may be
// slow, and the other calls must not wait for a tone.
func (b *Bridge) quietAgain(ctx context.Context, st *bridgeCall, pb string) {
	octx, cancel := b.op(ctx)
	defer cancel()
	err := b.c.ARI.StopPlayback(octx, pb)
	if err == nil || errors.Is(err, ari.ErrNotInStasis) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if st.done || st.current != pb {
		return // the call or the tone has ended meanwhile
	}
	b.c.Log.Warn("ringing tone still not stopped; trying again", "bridge_call", st.id, "err", err)
	b.arm(ctx, st, readoptAfter)
}

// hangup is asked for within the term only, like every request that ends or
// moves a call: after it the next leader may have put the person through.
func (b *Bridge) hangup(ctx context.Context, ch string) error {
	octx, cancel := b.op(ctx)
	defer cancel()
	return b.c.ARI.Hangup(octx, ch)
}

// BridgeSounds lists the bridge's recordings, for the prompt catalogue.
func BridgeSounds(langs []string) []string {
	var out []string
	for _, lang := range langs {
		for _, s := range []string{"bridge-connecting", "bridge-no-assignment", "bridge-coordinator-option", "bridge-last-four",
			"bridge-last-four-again", "bridge-choose-role", "bridge-choose-side", "bridge-no-answer"} {
			out = append(out, "sauti/"+lang+"/"+s)
		}
	}
	return out
}
