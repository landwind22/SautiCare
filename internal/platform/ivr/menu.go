package ivr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/ari"
)

// An answered forwarding, coordinator or 912 desk call says one menu: 1
// acknowledges, 3 repeats (ADR-0029 rule 2; ADR-0069). Without a key the menu is
// heard again and then Sauti hangs up. Nothing is acknowledged, so the forward,
// the escalation or the desk's round goes on as for a call that nobody answered.
const (
	// menuWait is how long after the prompt Sauti waits for a key.
	menuWait = 10 * time.Second
	// menuReplays is how many times silence brings the menu back.
	menuReplays = 2
	// menuPromptMax is the longest one recording plays. A prompt whose end
	// event is lost counts as ended menuWait after that.
	menuPromptMax = 30 * time.Second
)

// menuCall is one answered call. All but the first group is under
// menuCalls.run.
type menuCall struct {
	incident     uuid.UUID
	menu         func(ctx context.Context) []string // what the call says, asked for at every hearing
	closing      string                             // heard after key 1, before the hang-up
	acknowledge  func(ctx context.Context) error    // key 1
	acknowledged func(ctx context.Context)          // after key 1 was recorded (nil: nothing more to do)

	plays    int
	replays  int
	begun    time.Time // set once, by start
	done     bool      // acknowledged, perhaps before start: the closing prompt plays, then the call ends
	mute     bool      // Asterisk could not play the menu: the call only waits for its hang-up
	over     bool      // Asterisk has ended it: kept for menuWait, for a key that waits in the lane
	current  string    // the prompt being heard: a key cuts it
	until    time.Time // no key it offers by then: hang up
	refused  time.Time // when Asterisk first refused the hang-up
	timer    *time.Timer
	timerGen int // bumped whenever the timer is armed: a stale one does nothing
}

// menuCalls runs one kind's answered calls.
type menuCalls struct {
	ari       AlertARI
	log       *slog.Logger
	kind      string // for the logs
	tag       string // the kind's letter in playback IDs
	opTimeout time.Duration
	limit     time.Duration   // the longest a call goes without a key it offers
	fixed     bool            // limit is the call's whole time: no key moves it
	freed     func(ch string) // the call is over
	waiting   atomic.Int64    // events of this kind not handled yet (Lanes)

	run   sync.Mutex // serialises the calls' events and their timers
	mu    sync.Mutex // guards calls; RunOnce also ends calls, without run
	calls map[string]*menuCall
}

// start answers a call and says its menu. A call that is already served is
// left alone: Adopt may find it before its event comes, or while that event is
// being handled. So prepare, which reads what the call is about, runs under the
// same lock. It returns nil for a call that it has ended or left.
func (m *menuCalls) start(ctx context.Context, e Event, prepare func() *menuCall) {
	m.run.Lock()
	defer m.run.Unlock()
	ch := e.ChannelID
	if m.call(ch) != nil {
		return
	}
	st := prepare()
	if st == nil {
		return
	}
	if e.Found {
		m.log.Warn(m.kind+" call found with nobody serving it; it begins again", "incident", st.incident)
	}
	st.begun, st.plays = time.Now(), firstPlay(e)
	st.until = st.begun.Add(m.limit)
	m.mu.Lock()
	m.calls[ch] = st
	m.mu.Unlock()
	if _, err := bounded(ctx, m.opTimeout, func(c context.Context) (struct{}, error) { return struct{}{}, m.ari.Answer(c, ch) }); err != nil {
		m.log.Error(m.kind+" call not answered", "incident", st.incident, "err", err) // a menu that then cannot play is tried again
	}
	if st.done {
		m.say(ctx, ch, st, []string{st.closing})
		return
	}
	m.say(ctx, ch, st, st.menu(ctx))
}

// handle runs one later event of an answered call. ctx is the leadership
// term's: the timers it arms say nothing more once it has ended.
func (m *menuCalls) handle(ctx context.Context, e Event) {
	m.run.Lock()
	defer m.run.Unlock()
	st := m.call(e.ChannelID)
	if e.Type == EventStasisEnd || e.Type == EventHangupRequest {
		if st != nil && st.timer != nil {
			st.timer.Stop()
		}
		m.release(e.ChannelID)
		return
	}
	if st == nil {
		return
	}
	switch e.Type {
	case EventDTMF:
		if !st.done && outboundKey(e.Digit) {
			m.key(ctx, e.ChannelID, st, e.Digit)
		}
	case EventPlaybackStarted, EventPlaybackContinuing:
		if st.current == e.PlaybackID {
			m.wait(ctx, e.ChannelID, st, menuPromptMax+menuWait) // per recording, from its start
		}
	case EventPlaybackFinished:
		if st.current != e.PlaybackID {
			return
		}
		st.current = ""
		if failed(e) {
			m.log.Error(m.kind+" call prompt not played", "incident", st.incident)
		}
		if st.done || failed(e) {
			st.mute = true // if the hang-up is refused, it is tried again and the prompt is not
			m.hangUp(ctx, e.ChannelID, st)
			return
		}
		m.wait(ctx, e.ChannelID, st, menuWait)
	}
}

// key acts on a key the menu offers. An acknowledgement the store refuses is
// answered with the menu, never with silence: the key can be pressed again.
func (m *menuCalls) key(ctx context.Context, ch string, st *menuCall, digit string) {
	op, cancel := context.WithTimeout(ctx, m.opTimeout)
	defer cancel()
	if st.replays = 0; !m.fixed {
		st.until = time.Now().Add(m.limit)
	}
	_ = cut(op, m.ari, &st.current)
	st.current = "" // say does not wait a second time for Asterisk to stop it
	if digit == "1" {
		// A deadline of its own: Asterisk must not take the time of the answer.
		_, err := bounded(ctx, m.opTimeout, func(c context.Context) (struct{}, error) { return struct{}{}, st.acknowledge(c) })
		if err == nil {
			st.done = true
			m.say(ctx, ch, st, []string{st.closing})
			if st.acknowledged != nil {
				st.acknowledged(ctx)
			}
			return
		}
		if errors.Is(err, incident.ErrIllegalTransition) {
			// Sauti has ended the incident during the call: the key can never be
			// recorded, and what the call says is no longer true.
			m.log.Info(m.kind+" call acknowledged an incident that is over", "incident", st.incident)
			st.done = true
			m.hangUp(ctx, ch, st)
			return
		}
		m.log.Error(m.kind+" acknowledgement failed", "incident", st.incident, "err", err)
	}
	if st.mute { // nothing can be said again
		m.hangUp(ctx, ch, st)
		return
	}
	m.say(ctx, ch, st, st.menu(ctx))
}

// silent runs when nobody has pressed a key the call offers. A process that no
// longer leads does nothing: the next leader serves the call (Outbound.Adopt).
// A key's own context lasts longer than the term, and may have armed the timer.
func (m *menuCalls) silent(ctx context.Context, ch string, st *menuCall, gen int) {
	m.run.Lock()
	defer m.run.Unlock()
	if m.call(ch) != st || st.timerGen != gen || termEnded(ctx) {
		return
	}
	if st.over {
		if m.waiting.Load() > 0 { // perhaps the key
			m.arm(ctx, ch, st, menuWait)
			return
		}
		m.release(ch)
		return
	}
	if st.done || st.mute || st.replays == menuReplays || !time.Now().Before(st.until) {
		if m.hangUp(ctx, ch, st) && !st.done {
			m.log.Warn(m.kind+" call hung up after no input", "incident", st.incident)
		}
		return
	}
	st.replays++
	m.say(ctx, ch, st, st.menu(ctx))
}

// say plays sounds in place of a prompt that may still play (its end event was
// lost). The deadline is its own: the operation before it may have used up the
// event's.
func (m *menuCalls) say(ctx context.Context, ch string, st *menuCall, sounds []string) {
	op, cancel := context.WithTimeout(ctx, m.opTimeout)
	defer cancel()
	_ = cut(op, m.ari, &st.current)
	st.plays++
	pb := fmt.Sprintf("%s-%s%d", ch, m.tag, st.plays)
	st.refused = time.Time{} // the call goes on: a later hang-up has all its tries
	st.current = pb          // whatever Play says: its answer may be lost, and the prompt still plays
	if err := m.ari.Play(op, ch, pb, sounds); err != nil {
		if errors.Is(err, ari.ErrNotInStasis) {
			m.linger(ctx, ch, st)
			return
		}
		m.log.Error(m.kind+" call prompt not played", "incident", st.incident, "err", err)
		if st.done {
			m.hangUp(ctx, ch, st)
			return
		}
		m.wait(ctx, ch, st, menuWait) // no end event will come
		return
	}
	m.wait(ctx, ch, st, menuPromptMax+menuWait) // in case the end event is lost
}

// wait runs silent after d, or at the end of the call's time if that is sooner.
func (m *menuCalls) wait(ctx context.Context, ch string, st *menuCall, d time.Duration) {
	m.arm(ctx, ch, st, min(d, time.Until(st.until)))
}

func (m *menuCalls) arm(ctx context.Context, ch string, st *menuCall, d time.Duration) {
	if st.timer != nil {
		st.timer.Stop()
	}
	st.timerGen++
	gen := st.timerGen
	st.timer = time.AfterFunc(d, func() { m.silent(ctx, ch, st, gen) })
}

// hangUp ends a call. The line is free once Asterisk has taken the hang-up
// (reported), because the StasisEnd may never reach this process. A refused hang-up is tried again for
// hangupGiveUp; then the line stays held until the call's end or the next
// reconcile. Once the term has ended, the next leader may serve the call: then
// only a call whose answer is stored is hung up.
func (m *menuCalls) hangUp(ctx context.Context, ch string, st *menuCall) bool {
	if !st.done && termEnded(ctx) {
		return false
	}
	err := hangupFresh(ctx, m.ari, ch)
	if err == nil && !st.done {
		m.linger(ctx, ch, st)
		return true
	}
	if err == nil || errors.Is(err, ari.ErrNotInStasis) {
		m.release(ch)
		return true
	}
	now := time.Now()
	if st.refused.IsZero() {
		st.refused = now
	}
	m.log.Error("hanging up a "+m.kind+" call failed", "incident", st.incident, "err", err)
	if now.Sub(st.refused) < hangupGiveUp {
		m.arm(ctx, ch, st, hangupRetry)
	}
	return false
}

// linger frees the line of a call that is over. A key that was pressed before
// may still wait in the lane, so the call's state stays until its end event. If
// that never comes, it stays for menuWait, and then until the lane is empty.
func (m *menuCalls) linger(ctx context.Context, ch string, st *menuCall) {
	st.over = true
	m.free(ch)
	m.arm(ctx, ch, st, menuWait)
}

// serves reports whether this process serves the call and its time is not over.
func (m *menuCalls) serves(ch string) bool {
	st := m.call(ch)
	return st != nil && time.Since(st.begun) < m.limit
}

func (m *menuCalls) call(ch string) *menuCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls[ch]
}

// forget leaves every call to the next leader, which finds them in Asterisk.
func (m *menuCalls) forget() {
	m.run.Lock()
	defer m.run.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, st := range m.calls {
		if st.timer != nil {
			st.timer.Stop()
		}
	}
	clear(m.calls)
}

// release forgets a call that is over. Its timer then finds nothing to do.
func (m *menuCalls) release(ch string) {
	m.mu.Lock()
	delete(m.calls, ch)
	m.mu.Unlock()
	m.free(ch)
}

func (m *menuCalls) free(ch string) {
	if m.freed != nil {
		m.freed(ch)
	}
}
