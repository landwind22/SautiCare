package ivr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/config"
	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/metrics"
)

// Outbound voice alerts (M2 Part B Task 10; Build Prompt §10.4; scenario 9).
// The alert ladder: SMS at once (dispatch-worker); a voice call when the
// alert is still pending after voice_fallback_after (20 s, decision 8); the
// USSD menu at any time. ivr-controller owns Asterisk, so it places the
// call: it claims the voice attempt (once per alert, never while dispatch is
// suspended), dials the responder's number into its own Stasis application,
// and on answer speaks the alert — press 1 to accept, 2 to decline (then
// the reason once decision 6 allows it), 3 or * to repeat. Answers go through the
// same dispatch functions as the USSD menu, so the first acceptance per role
// wins across channels. The call records nothing.

// AlertARI is what alert calls need from Asterisk.
type AlertARI interface {
	Originate(ctx context.Context, endpoint, callerID string, args []string, timeout time.Duration) (string, error)
	Answer(ctx context.Context, channelID string) error
	Play(ctx context.Context, channelID, playbackID string, sounds []string) error
	StopPlayback(ctx context.Context, playbackID string) error
	Hangup(ctx context.Context, channelID string) error
}

// AlertStore is the operational store as ivr-controller sees alerts (op_ivr).
type AlertStore interface {
	DueVoiceAlerts(ctx context.Context, after time.Duration, limit int) ([]dispatch.VoiceAlert, error)
	BeginAttempt(ctx context.Context, alert uuid.UUID, purpose, channel string) (uuid.UUID, bool, error)
	FinishAttempt(ctx context.Context, attempt uuid.UUID, status, providerRef string) (bool, error)
	ResponderPhone(ctx context.Context, responderID uuid.UUID) (incident.SealedContact, error)
	VoiceAttemptAnswered(ctx context.Context, attempt uuid.UUID) (dispatch.AnsweredAlert, error)
	AcceptAlert(ctx context.Context, alert, responderID uuid.UUID) (dispatch.AcceptOutcome, error)
	DeclineAlert(ctx context.Context, alert, responderID uuid.UUID, reason string) (string, error)
}

// Opener opens a sealed identifier (crypto.Envelope).
type Opener interface {
	Open(ctx context.Context, s crypto.Sealed, aad crypto.AAD) ([]byte, error)
}

// AlertCallsConfig wires alert calls.
type AlertCallsConfig struct {
	ARI        AlertARI
	Store      AlertStore
	Opener     Opener
	Dial       string        // endpoint template with {number}, e.g. PJSIP/{number}@sauti-trunk (P0 provisions the trunk)
	CallerID   string        // the number responders see (Sauti's public number; placeholder until P0)
	After      time.Duration // voice_fallback_after
	Ring       time.Duration // how long a call rings (default 30 s)
	Copy       config.Responder
	AskReasons bool          // decision 6 approved
	Gazetteer  location.File // wards and landmarks with recordings: where to go, spoken after an accept
	Language   string
	Log        *slog.Logger
	OpTimeout  time.Duration // each store or ARI operation (default 3 s)
	// NoInput is how long an answered call waits for a key after the menu
	// ends (default 10 s): the menu is heard once more, then a closing
	// prompt, then the line is freed (ADR-0029 rule 2).
	NoInput time.Duration
	// PromptMax is the longest one recording plays (default 30 s): a prompt
	// whose end event is lost is treated as ended PromptMax + NoInput after
	// it, or its latest recording, started.
	PromptMax time.Duration
	Lines     *OutgoingLines // how many calls may be open at once (nil: no limit)
	NotPlaced *metrics.Counter
}

type alertCall struct {
	attempt  uuid.UUID
	alert    dispatch.AnsweredAlert
	reasons  bool // the reason list is being heard
	changing bool // another menu was asked for and has not begun: a key is still meant for the one before
	plays    int
	done     bool
	current  string    // the prompt being heard: a key cuts it
	hangupOn string    // the closing prompt: hang up once it has been heard
	replays  int       // menus heard again after no input
	refused  time.Time // when Asterisk first refused the final hang-up
	timer    *time.Timer
	timerGen int // bumped whenever the timer is armed or stopped: a stale one does nothing
}

// AlertCalls places and runs outbound alert calls.
type AlertCalls struct {
	c     AlertCallsConfig
	mu    sync.Mutex
	calls map[string]*alertCall
	run   sync.Mutex // serialises the calls' events and their no-input timers
	// lead is the context of the latest event (under run): the leader term's, or
	// a key's, which outlives the term a little (Lanes). A timer neither starts
	// nor acts once the term has ended, and its requests run on deadlines
	// derived from lead, so losing the lock aborts them. Between the lock's loss and the term's clean-up (Outbound.Forget) no
	// old timer plays or closes a call the next leader may serve, except a
	// request Asterisk had already received: cancellation cannot retract it.
	lead context.Context
}

// NewAlertCalls validates the wiring.
func NewAlertCalls(c AlertCallsConfig) (*AlertCalls, error) {
	if c.ARI == nil || c.Store == nil || c.Opener == nil || !strings.Contains(c.Dial, "{number}") || c.After <= 0 {
		return nil, errors.New("ivr: alert calls need ARI, a store, an opener, a dial template with {number} and the fallback time")
	}
	if c.Ring <= 0 {
		c.Ring = 30 * time.Second
	}
	if c.Language == "" {
		c.Language = "en"
	}
	if c.OpTimeout <= 0 {
		c.OpTimeout = 3 * time.Second
	}
	if c.NoInput <= 0 {
		c.NoInput = 10 * time.Second
	}
	if c.PromptMax <= 0 {
		c.PromptMax = 30 * time.Second
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	return &AlertCalls{c: c, calls: map[string]*alertCall{}}, nil
}

// RunOnce calls every alert due a voice call; each attempt is claimed before
// the call (never twice) and settled with the call's placement.
func (a *AlertCalls) RunOnce(ctx context.Context) (int, error) {
	due, err := bounded(ctx, a.c.OpTimeout, func(c context.Context) ([]dispatch.VoiceAlert, error) {
		return a.c.Store.DueVoiceAlerts(c, a.c.After, 50)
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, d := range due {
		done, ok := a.c.Lines.take(ctx)
		if !ok {
			return n, nil // not claimed, so it is due again in the next round
		}
		claim, err := bounded(ctx, a.c.OpTimeout, func(c context.Context) (claimed, error) {
			id, fresh, err := a.c.Store.BeginAttempt(c, d.AlertID, dispatch.PurposeAlert, dispatch.ChannelVoice)
			return claimed{id, fresh}, err
		})
		if err != nil || !claim.fresh {
			done()
		}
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
		ref, cerr := bounded(context.WithoutCancel(ctx), originateTimeout, func(c context.Context) (string, error) { return a.dial(c, d.ResponderID, attempt) })
		done()
		status := "sent"
		if cerr != nil {
			status = "unknown"
			if errors.Is(cerr, dispatch.ErrRejected) {
				status = "failed"
			}
			a.c.Log.Error("voice alert not placed", "alert", d.AlertID, "err", cerr)
			countNotPlaced(a.c.NotPlaced, cerr)
		}
		if _, err := bounded(context.WithoutCancel(ctx), a.c.OpTimeout, func(c context.Context) (bool, error) {
			return a.c.Store.FinishAttempt(c, attempt, status, ref)
		}); err != nil {
			return n, err
		}
	}
	return n, nil
}

func (a *AlertCalls) dial(ctx context.Context, responderID, attempt uuid.UUID) (string, error) {
	c, err := a.c.Store.ResponderPhone(ctx, responderID)
	if err != nil {
		return "", err
	}
	raw, err := a.c.Opener.Open(ctx, c.Sealed, c.AAD)
	if err != nil {
		return "", err
	}
	p, err := pii.ParsePhone(string(raw))
	if err != nil {
		return "", fmt.Errorf("%w: the stored number is not a phone number", dispatch.ErrRejected)
	}
	endpoint := strings.ReplaceAll(a.c.Dial, "{number}", p.E164())
	return a.c.ARI.Originate(ctx, endpoint, a.c.CallerID, []string{"alert", attempt.String()}, a.c.Ring)
}

// countNotPlaced counts a call that somebody should have received and that was
// not placed. A number that Sauti cannot use says nothing about the trunk.
func countNotPlaced(m *metrics.Counter, err error) {
	if !errors.Is(err, dispatch.ErrRejected) {
		count(m)
	}
}

// Run calls due alerts every interval until ctx ends (under leadership).
func (a *AlertCalls) Run(ctx context.Context, every time.Duration, onErr func(error)) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := a.RunOnce(ctx); err != nil && ctx.Err() == nil && onErr != nil {
			onErr(err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Handle runs the answered alert calls' events (the alert application's
// event stream). Each operation has its own deadline.
func (a *AlertCalls) Handle(ctx context.Context, e Event) {
	a.run.Lock()
	defer a.run.Unlock()
	a.lead = ctx
	op, cancel := context.WithTimeout(ctx, a.c.OpTimeout)
	defer cancel()
	switch e.Type {
	case EventStasisStart:
		a.mu.Lock()
		served := a.calls[e.ChannelID] != nil
		a.mu.Unlock()
		if served { // Adopt found the call before its event came
			return
		}
		if len(e.Args) != 2 || e.Args[0] != "alert" {
			_ = a.c.ARI.Hangup(op, e.ChannelID)
			return
		}
		attempt, err := uuid.Parse(e.Args[1])
		if err != nil {
			_ = a.c.ARI.Hangup(op, e.ChannelID)
			return
		}
		alert, err := a.c.Store.VoiceAttemptAnswered(op, attempt)
		if err != nil {
			a.c.Log.Error("answered alert call without its alert", "err", err)
			if !termEnded(ctx) {
				_ = hangupFresh(op, a.c.ARI, e.ChannelID) // the store call may have used up op's deadline
			}
			return
		}
		if e.Found {
			a.c.Log.Warn("alert call found with nobody serving it; it begins again", "alert", alert.AlertID)
		}
		// The last leader's menu may still play, and its 1 could be a reason to decline.
		st := &alertCall{attempt: attempt, alert: alert, plays: firstPlay(e), changing: e.Found}
		a.mu.Lock()
		a.calls[e.ChannelID] = st
		a.mu.Unlock()
		// A deadline of its own, like each prompt: a slow database must not take
		// the words away.
		if _, err := bounded(ctx, a.c.OpTimeout, func(c context.Context) (struct{}, error) { return struct{}{}, a.c.ARI.Answer(c, e.ChannelID) }); err != nil {
			a.c.Log.Error("alert call not answered", "alert", alert.AlertID, "err", err) // a prompt that then cannot play is tried again
		}
		if alert.Settled != "" {
			a.finish(e.ChannelID, st, a.resultSounds(alert, alert.Settled)...)
			return
		}
		a.play(e.ChannelID, st, a.alertSounds(alert))
	case EventDTMF:
		a.mu.Lock()
		st := a.calls[e.ChannelID]
		a.mu.Unlock()
		// A key the menu being heard does not offer is ignored: cutting its
		// prompt would leave the responder in silence.
		if st == nil || st.done || st.changing || !a.offers(st, e.Digit) {
			return
		}
		a.disarm(st)
		if err := cut(op, a.c.ARI, &st.current); err != nil {
			a.c.Log.Warn("alert call prompt not stopped", "alert", st.alert.AlertID, "err", err)
		}
		// A deadline of its own: Asterisk must not take the time of the answer.
		answer, done := context.WithTimeout(ctx, a.c.OpTimeout)
		defer done()
		a.key(answer, e.ChannelID, st, e.Digit)
	case EventPlaybackStarted, EventPlaybackContinuing:
		a.mu.Lock()
		st := a.calls[e.ChannelID]
		a.mu.Unlock()
		if st != nil && st.current == e.PlaybackID {
			st.changing = false
			a.arm(e.ChannelID, st, a.c.PromptMax+a.c.NoInput) // per recording, from its start
		}
	case EventPlaybackFinished:
		a.mu.Lock()
		st := a.calls[e.ChannelID]
		a.mu.Unlock()
		if st == nil {
			return
		}
		current := st.current == e.PlaybackID
		if current {
			st.current, st.changing = "", false
		}
		switch {
		case (st.hangupOn != "" && st.hangupOn == e.PlaybackID) || (current && failed(e)):
			a.end(e.ChannelID, st)
		case current && !st.done:
			a.arm(e.ChannelID, st, a.c.NoInput) // the menu was heard: wait for a key
		}
	case EventStasisEnd, EventHangupRequest:
		a.mu.Lock()
		if st := a.calls[e.ChannelID]; st != nil {
			a.disarm(st)
		}
		delete(a.calls, e.ChannelID)
		a.mu.Unlock()
	}
}

// forget stops every call's no-input time and leaves the calls to the next
// leader, which finds them in Asterisk (Outbound.Adopt).
func (a *AlertCalls) forget() {
	a.run.Lock()
	defer a.run.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, st := range a.calls {
		a.disarm(st)
	}
	clear(a.calls)
}

// arm starts the no-input time of a menu just heard, unless the term's
// leadership is already lost.
func (a *AlertCalls) arm(ch string, st *alertCall, after time.Duration) {
	a.disarm(st)
	lead, gen := a.lead, st.timerGen
	if termEnded(lead) {
		return
	}
	st.timer = time.AfterFunc(after, func() { a.noInput(lead, ch, st, gen) })
}

func (a *AlertCalls) disarm(st *alertCall) {
	st.timerGen++
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
}

// noInput: no key since the menu ended. The menu is heard once more; after
// that the call closes, freeing the responder's phone and the trunk, with
// nothing recorded as an answer (ADR-0029 rule 2).
func (a *AlertCalls) noInput(lead context.Context, ch string, st *alertCall, gen int) {
	a.run.Lock()
	defer a.run.Unlock()
	a.mu.Lock()
	live := a.calls[ch] == st
	a.mu.Unlock()
	if !live || st.timerGen != gen || termEnded(lead) {
		return
	}
	if st.done { // the closing prompt's end was never reported, or its hang-up was refused
		a.end(ch, st)
		return
	}
	if st.replays == 0 {
		st.replays++
		op, cancel := context.WithTimeout(lead, a.c.OpTimeout)
		defer cancel()
		if err := cut(op, a.c.ARI, &st.current); err != nil { // its end was never reported: it may still play
			a.c.Log.Warn("alert call prompt not stopped", "alert", st.alert.AlertID, "err", err)
		}
		a.menu(ch, st, st.reasons)
		return
	}
	a.c.Log.Warn("alert call closed after no input", "alert", st.alert.AlertID)
	a.finish(ch, st, a.sound("alert-no-input-closing"))
}

// reasons is the closed list of the responder's role.
func (a *AlertCalls) reasons(st *alertCall) []config.DeclineReason {
	return a.c.Copy.DeclineReasons[string(st.alert.Role)]
}

// offers reports whether the menu being heard takes digit: a reason's number
// in the reasons list, else 1, 2 or 3. * goes back to the alert, or says it again
// (ADR-0029 rule 1).
func (a *AlertCalls) offers(st *alertCall, digit string) bool {
	if digit == "*" {
		return true
	}
	if st.reasons {
		k, err := strconv.Atoi(digit)
		return err == nil && k >= 1 && k <= len(a.reasons(st))
	}
	return digit == "1" || digit == "2" || digit == "3"
}

// key acts on a digit the menu offers (offers).
func (a *AlertCalls) key(ctx context.Context, ch string, st *alertCall, digit string) {
	if st.reasons && digit != "*" {
		k, _ := strconv.Atoi(digit)
		a.decline(ctx, ch, st, a.reasons(st)[k-1].Code)
		return
	}
	switch digit {
	case "1":
		out, err := a.c.Store.AcceptAlert(ctx, st.alert.AlertID, st.alert.ResponderID)
		if err != nil {
			a.c.Log.Error("voice accept failed", "alert", st.alert.AlertID, "err", err)
			a.menuAgain(ch, st)
			return
		}
		a.finish(ch, st, a.resultSounds(st.alert, out.Result)...)
	case "2":
		if !a.c.AskReasons {
			a.decline(ctx, ch, st, "")
			return
		}
		a.menu(ch, st, true)
	case "3", "*":
		a.menuAgain(ch, st)
	}
}

func (a *AlertCalls) decline(ctx context.Context, ch string, st *alertCall, reason string) {
	out, err := a.c.Store.DeclineAlert(ctx, st.alert.AlertID, st.alert.ResponderID, reason)
	if err != nil {
		a.c.Log.Error("voice decline failed", "alert", st.alert.AlertID, "err", err)
		a.menuAgain(ch, st)
		return
	}
	if out != dispatch.OutcomeDeclined {
		// The alert had its answer before this key. The call says what is true
		// now: they accepted by code and are assigned, or the incident is over.
		// A lapsed alert whose role is still open has no answer yet, and the
		// responder hears theirs: someone is still being looked for.
		now, err := bounded(a.lead, a.c.OpTimeout, func(c context.Context) (dispatch.AnsweredAlert, error) {
			return a.c.Store.VoiceAttemptAnswered(c, st.attempt)
		})
		if err != nil {
			a.c.Log.Error("alert not read again after a decline", "alert", st.alert.AlertID, "err", err)
			a.menuAgain(ch, st)
			return
		}
		if now.Settled != "" {
			a.finish(ch, st, a.resultSounds(now, now.Settled)...)
			return
		}
	}
	a.finish(ch, st, a.sound("alert-declined"))
}

// menuAgain replays the alert after an answer the store refused: the key
// cut the menu and stopped its wait, so without it the answered line would
// stay open. Its end re-arms the no-input time, and the call closes as an
// unanswered one does.
func (a *AlertCalls) menuAgain(ch string, st *alertCall) { a.menu(ch, st, false) }

// menu plays the alert, or the reasons for a decline. If Asterisk did not stop the
// menu before (cut), that one plays on, and its keys keep their meaning.
func (a *AlertCalls) menu(ch string, st *alertCall, reasons bool) {
	if st.current != "" {
		a.arm(ch, st, a.c.PromptMax+a.c.NoInput)
		return
	}
	st.changing = st.changing || st.reasons != reasons
	st.reasons = reasons
	if reasons {
		a.play(ch, st, reasonSounds(a.c.Language, a.reasons(st)))
		return
	}
	a.play(ch, st, a.alertSounds(st.alert))
}

// finish plays the result and hangs up once it has been heard
// (PlaybackFinished); a result that cannot be played ends the call at once.
func (a *AlertCalls) finish(ch string, st *alertCall, sounds ...string) {
	st.done = true
	pb, err := a.say(ch, st, sounds)
	if err != nil {
		a.end(ch, st)
		return
	}
	st.hangupOn = pb
	a.arm(ch, st, a.c.PromptMax+a.c.NoInput) // the hang-up happens even if the end event is lost
}

// end hangs up a call whose closing prompt was heard or could not play. A
// hang-up Asterisk refuses is tried again every hangupRetry, through the
// call's timer, until it is taken, the call's end event removes the call,
// or hangupGiveUp has passed (logged). Nothing is requested once the term's
// leadership is lost. Under run.
func (a *AlertCalls) end(ch string, st *alertCall) {
	st.done = true
	a.disarm(st)
	if termEnded(a.lead) {
		return
	}
	hctx, cancel := context.WithTimeout(a.lead, hangupTimeout) // its own deadline: the caller's may be used up
	defer cancel()
	err := a.c.ARI.Hangup(hctx, ch)
	if err == nil || errors.Is(err, ari.ErrNotInStasis) {
		return
	}
	now := time.Now()
	if st.refused.IsZero() {
		st.refused = now
	}
	if now.Sub(st.refused) >= hangupGiveUp {
		a.c.Log.Error("alert call hang-up refused; giving up", "alert", st.alert.AlertID, "err", err)
		return
	}
	a.c.Log.Warn("alert call hang-up refused; retrying", "alert", st.alert.AlertID, "err", err)
	a.arm(ch, st, hangupRetry)
}

// resultSounds says the answer an alert has: after key 1, or at once when a
// call is answered too late to change it.
func (a *AlertCalls) resultSounds(al dispatch.AnsweredAlert, r dispatch.AcceptResult) []string {
	switch r {
	case dispatch.Accepted:
		// Where to go, then how to reach the caller: the bridge
		// (Build Prompt §10.4, §10.5).
		return append(append([]string{a.sound("alert-accepted")}, a.whereToGo(al.Facts)...), a.sound("alert-bridge-instructions"))
	case dispatch.AlreadyTaken:
		return []string{a.sound("alert-already-taken")}
	case dispatch.AlreadyAssigned:
		return []string{a.sound("alert-already-assigned")}
	case dispatch.AlreadyDeclined:
		return []string{a.sound("alert-declined")}
	default:
		// shortcut: an expired certificate (Ineligible) is also told "no longer
		// needed", which is not true (F-31); no recording says why. Add its own
		// once the PI has approved the words.
		return []string{a.sound("alert-no-longer-needed")}
	}
}

// whereToGo speaks the incident number, then the place: the alert channel
// repeats the location after an accept (Build Prompt §10.4).
func (a *AlertCalls) whereToGo(f dispatch.MessageFacts) []string {
	return append(spokenNumber(f.Reference.Spoken()), spokenPlace(a.c.Language, a.c.Gazetteer, f)...)
}

// say starts a prompt, on a deadline of its own: the operation before it may
// have used up the event's. The prompt is the current one whatever Play says:
// its answer may be lost, and Asterisk still plays it.
func (a *AlertCalls) say(ch string, st *alertCall, sounds []string) (string, error) {
	op, cancel := context.WithTimeout(a.lead, a.c.OpTimeout) // aborted if leadership is lost
	defer cancel()
	st.plays++
	st.current = fmt.Sprintf("%s-a%d", ch, st.plays)
	return st.current, a.c.ARI.Play(op, ch, st.current, sounds)
}

// play plays a menu. One that cannot start sends no end event to arm the
// no-input time, so it is armed here: the menu is tried again, then the call
// closes, and an answered line is never left open.
func (a *AlertCalls) play(ch string, st *alertCall, sounds []string) {
	if _, err := a.say(ch, st, sounds); err != nil {
		a.c.Log.Error("alert call prompt not played", "alert", st.alert.AlertID, "err", err)
		a.arm(ch, st, a.c.NoInput)
		return
	}
	// A fallback longer than any recording, in case the prompt's end event
	// is lost (the stream reconnecting); its start and each next recording
	// re-arm it, and its end replaces it with the no-input time.
	a.arm(ch, st, a.c.PromptMax+a.c.NoInput)
}

func (a *AlertCalls) sound(name string) string { return "sauti/" + a.c.Language + "/" + name }

// alertSounds speaks the alert: the incident number digit by digit, its
// colour and category, then the keys.
func (a *AlertCalls) alertSounds(al dispatch.AnsweredAlert) []string {
	out := append([]string{a.sound("alert-intro")}, spokenNumber(al.Facts.Reference.Spoken())...)
	out = append(out, spokenCondition(a.c.Language, al.Facts)...)
	return append(out, a.sound("alert-options"))
}

// reasonSounds asks why, and says each reason after its key, in the order of the
// configured list. In one recording of the whole list, a key could mean another
// reason than the one that was heard (F-27).
func reasonSounds(lang string, reasons []config.DeclineReason) []string {
	out := []string{base(lang) + "decline-why"}
	for i, r := range reasons {
		out = append(out, base(lang)+"press-"+strconv.Itoa(i+1), base(lang)+"decline-reason-"+r.Code)
	}
	return out
}

// AlertSounds lists every recording an alert call can play, for the prompt
// catalogue.
func AlertSounds(tool1 config.Tool1, copy config.Responder) []string {
	var out []string
	for _, lang := range copy.Languages {
		b := "sauti/" + lang + "/"
		out = append(out, b+"alert-intro", b+"alert-options", b+"alert-accepted", b+"alert-bridge-instructions", b+"alert-already-taken",
			b+"alert-already-assigned", b+"alert-no-longer-needed", b+"alert-declined", b+"alert-no-input-closing")
		for _, sev := range []string{"red", "yellow", "green"} {
			out = append(out, b+"alert-colour-"+sev)
		}
		for _, o := range tool1.Category.Options {
			out = append(out, b+"alert-category-"+o.Value)
		}
		for _, reasons := range copy.DeclineReasons {
			out = append(out, reasonSounds(lang, reasons)...)
		}
	}
	return out
}
