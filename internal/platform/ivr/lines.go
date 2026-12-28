package ivr

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sautihealth.com/sauti/internal/platform/ari"
)

// OutgoingPrefix begins the channel ID of every call that Sauti places on the
// trunk (ari.Config.ChannelPrefix), so that any instance can count them. The
// calls to the 912 desk have a prefix of their own (deskPrefix).
const OutgoingPrefix = "sauti-out-"

// OutgoingLines keeps lines of the trunk free for callers (SAUTI_OUTBOUND_LINES;
// ADR-0073). Alerts and calls to the 912 desk wait while max calls of Sauti are
// open, before their attempt is claimed. An alert that waits until its responder
// has no time left is not rung: they had the SMS, and the next one is asked. A
// desk that is not rung in time is telephoned by a coordinator (DeskCalls).
//
// Three kinds count but never wait: a coordinator call and a connection of the
// masked bridge, because a person is waiting, and a forwarding call, because the
// health centre has a minute to answer before the next one is asked. nil is no
// limit.
type OutgoingLines struct {
	max  int
	list func(context.Context) ([]ari.Channel, error)
	log  *slog.Logger

	mu     sync.Mutex // held while Asterisk is asked
	placed int        // calls being placed, which Asterisk may not list yet
	// waited is when a call last had to wait, in Unix nanoseconds. A call that gets
	// a line does not clear it: another may be waiting still. The metrics read it,
	// and must not wait for Asterisk.
	waited atomic.Int64
}

// stillWaiting is how long a call that had to wait counts as waiting: it asks
// again every few seconds, unless its incident is over.
const stillWaiting = 30 * time.Second

// NewOutgoingLines counts with list, which names every live channel.
func NewOutgoingLines(most int, list func(context.Context) ([]ari.Channel, error), log *slog.Logger) (*OutgoingLines, error) {
	if most < 1 || list == nil || log == nil {
		return nil, errors.New("ivr: a limit on outgoing calls needs at least one line, the live channels and a log")
	}
	return &OutgoingLines{max: most, list: list, log: log}, nil
}

// take holds a line for one call. The caller runs done once Asterisk has taken
// the call or refused it. ok is false while there is no line: try again later.
// If Asterisk does not say which calls are open, the call may be placed: one too
// many costs a caller a second try, one too few costs a responder the alert.
func (l *OutgoingLines) take(ctx context.Context) (done func(), ok bool) {
	if l == nil {
		return func() {}, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	chans, err := bounded(ctx, 3*time.Second, l.list)
	if err != nil {
		l.log.Error("Asterisk did not say which calls are open; placing the call", "err", err)
	}
	open := l.placed
	for _, ch := range chans {
		if strings.HasPrefix(ch.ID, OutgoingPrefix) || strings.HasPrefix(ch.ID, deskPrefix) {
			open++
		}
	}
	if err == nil && open >= l.max {
		if !l.Full() {
			l.log.Warn("every line for outgoing calls is in use; calls wait", "lines", l.max)
		}
		l.waited.Store(time.Now().UnixNano())
		return nil, false
	}
	l.placed++
	return sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.placed--
	}), true
}

// Full reports whether a call waits for a line.
func (l *OutgoingLines) Full() bool {
	if l == nil {
		return false
	}
	at := l.waited.Load()
	return at != 0 && time.Since(time.Unix(0, at)) < stillWaiting
}
