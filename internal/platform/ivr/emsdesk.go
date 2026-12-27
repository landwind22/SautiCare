package ivr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// Calls to the 912 desk (Option A; ADR-0063). For each red incident Sauti rings
// the dispatch centre of the ward and says the number, the severity, the
// category and the place. A person presses 1. It is information for 912 and
// not a request: dispatch goes on by itself and never waits for these calls.

// DeskStore is the store as desk calls see it (op_ivr).
type DeskStore interface {
	DueDeskCalls(ctx context.Context, retry, maxAge time.Duration, limit int) ([]opstore.DeskCall, error)
	FlagIncident(ctx context.Context, id uuid.UUID, version int64, flag, idem string) (bool, error)
	MessageFacts(ctx context.Context, incidentID uuid.UUID) (dispatch.MessageFacts, error)
}

// DeskARI is the telephone exchange as desk calls see it.
type DeskARI interface {
	AlertARI
	OriginateAs(ctx context.Context, channelID, endpoint, callerID string, args []string, timeout time.Duration) error
	ChannelExists(ctx context.Context, channelID string) (bool, error)
}

// DeskCallsConfig wires desk calls.
type DeskCallsConfig struct {
	ARI       DeskARI
	Store     DeskStore
	Dial      string // endpoint template with {number}
	CallerID  string
	Gazetteer location.File // the wards' dispatch centres and their numbers
	Ring      time.Duration
	Language  string
	Log       *slog.Logger
	OpTimeout time.Duration
	Talk      time.Duration // how long an answered call may last in all (default DefaultDeskTalk)
	Retry     time.Duration // from one call about an incident to the next (default DefaultDeskRetry)
	MaxCalls  int           // then the desk counts as unanswered (default DefaultDeskCalls)
}

// The defaults are PENDING agreement with 912.
const (
	DefaultDeskTalk  = 90 * time.Second
	DefaultDeskRetry = 3 * time.Minute
	DefaultDeskCalls = 3
	// deskMargin is for placing a call and hanging it up.
	deskMargin = 30 * time.Second
	// deskMaxAge keeps a start after a long stop from ringing about old incidents.
	deskMaxAge = time.Hour
)

type deskCall struct {
	incident uuid.UUID
	facts    dispatch.MessageFacts
	plays    int
	done     bool
	current  string
	hangupOn string
	timer    *time.Timer // set under DeskCalls.mu
}

// DeskCalls rings the 912 desk: press 1 to confirm, 3 to hear it again.
type DeskCalls struct {
	c     DeskCallsConfig
	mu    sync.Mutex
	calls map[string]*deskCall
}

// NewDeskCalls validates the wiring.
func NewDeskCalls(c DeskCallsConfig) (*DeskCalls, error) {
	if c.ARI == nil || c.Store == nil || !strings.Contains(c.Dial, "{number}") {
		return nil, errors.New("ivr: desk calls need ARI, a store and a dial template with {number}")
	}
	c.Ring, c.Language, c.Log, c.OpTimeout = defaults(c.Ring, c.Language, c.Log, c.OpTimeout)
	if c.Talk <= 0 {
		c.Talk = DefaultDeskTalk
	}
	if c.Retry <= 0 {
		c.Retry = DefaultDeskRetry
	}
	if c.MaxCalls <= 0 {
		c.MaxCalls = DefaultDeskCalls
	}
	// The call before is due to be over when the next one begins. over checks it.
	if c.Retry < c.Ring+c.Talk+deskMargin {
		return nil, fmt.Errorf("ivr: desk calls need at least %s between two calls", c.Ring+c.Talk+deskMargin)
	}
	return &DeskCalls{c: c, calls: map[string]*deskCall{}}, nil
}

// RunOnce rings about every incident that is due. The flag is recorded before
// the call, and only if the incident is as it was read. So two instances never
// ring twice, and nobody is rung who has confirmed meanwhile. An incident that
// has changed is looked at again in the next round.
func (d *DeskCalls) RunOnce(ctx context.Context) (int, error) {
	due, err := bounded(ctx, d.c.OpTimeout, func(c context.Context) ([]opstore.DeskCall, error) {
		return d.c.Store.DueDeskCalls(c, d.c.Retry, deskMaxAge, 50)
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, x := range due {
		facts, err := bounded(ctx, d.c.OpTimeout, func(c context.Context) (dispatch.MessageFacts, error) {
			return d.c.Store.MessageFacts(c, x.IncidentID)
		})
		if err != nil {
			return n, err
		}
		if x.Calls > 0 && !d.over(ctx, x) {
			continue
		}
		number, ok := d.number(facts.Ward)
		if !ok || x.Calls >= d.c.MaxCalls {
			fresh, err := d.claim(ctx, x, incident.FlagDeskUnanswered, "ems-desk:unanswered")
			if err != nil {
				return n, err
			}
			if fresh {
				d.c.Log.Error("the 912 desk did not confirm an incident", "incident", x.IncidentID, "calls", x.Calls, "has_number", ok)
			}
			continue
		}
		fresh, err := d.claim(ctx, x, incident.FlagDeskCalled, fmt.Sprintf("ems-desk:call:%d", x.Calls+1))
		if err != nil {
			return n, err
		}
		if !fresh {
			continue
		}
		n++
		if _, err := bounded(ctx, originateTimeout, func(c context.Context) (struct{}, error) {
			return struct{}{}, d.c.ARI.OriginateAs(c, deskChannel(x.IncidentID, x.Calls+1), strings.ReplaceAll(d.c.Dial, "{number}", number), d.c.CallerID, []string{"ems-desk", x.IncidentID.String()}, d.c.Ring)
		}); err != nil {
			d.c.Log.Error("desk call not placed", "incident", x.IncidentID, "err", err) // the next one is due after Retry
		}
	}
	return n, nil
}

// deskChannel is the ID of the n-th call about an incident. It is the same in
// every process, so a later one can find a call that an earlier one placed.
func deskChannel(id uuid.UUID, n int) string { return fmt.Sprintf("ems-desk-%s-%d", id, n) }

// over reports whether the call before is gone from the exchange. One that is
// still open is past its time: a crash lost its timer, or a hang-up failed. It
// is ended here, and the next round looks again. Without an answer from the
// exchange nobody is rung twice, and nobody is called silent.
func (d *DeskCalls) over(ctx context.Context, x opstore.DeskCall) bool {
	ch := deskChannel(x.IncidentID, x.Calls)
	live, err := bounded(ctx, d.c.OpTimeout, func(c context.Context) (bool, error) { return d.c.ARI.ChannelExists(c, ch) })
	switch {
	case err != nil:
		d.c.Log.Error("the exchange did not say whether a desk call is over", "incident", x.IncidentID, "err", err)
	case live:
		d.c.Log.Warn("ending a desk call that is past its time", "incident", x.IncidentID)
		if err := hangupFresh(ctx, d.c.ARI, ch); err != nil {
			d.c.Log.Error("a desk call could not be ended", "incident", x.IncidentID, "err", err)
		}
	default:
		return true
	}
	return false
}

// claim records what follows from x, if x still holds.
func (d *DeskCalls) claim(ctx context.Context, x opstore.DeskCall, flag, idem string) (bool, error) {
	fresh, err := bounded(context.WithoutCancel(ctx), d.c.OpTimeout, func(c context.Context) (bool, error) {
		return d.c.Store.FlagIncident(c, x.IncidentID, x.Version, flag, idem)
	})
	if errors.Is(err, incident.ErrVersionConflict) || errors.Is(err, incident.ErrIllegalTransition) {
		return false, nil
	}
	return fresh, err
}

// number is the public number of the ward's dispatch centre.
func (d *DeskCalls) number(ward string) (string, bool) {
	hub, ok := d.c.Gazetteer.HubForWard(ward)
	if !ok || !hub.Active {
		return "", false
	}
	p, err := pii.ParsePhone(hub.Phone)
	return p.E164(), err == nil
}

// Run rings at each interval until ctx ends.
func (d *DeskCalls) Run(ctx context.Context, every time.Duration, onErr func(error)) error {
	return every_(ctx, every, func() error { _, err := d.RunOnce(ctx); return err }, onErr)
}

// Handle runs answered desk calls.
func (d *DeskCalls) Handle(ctx context.Context, e Event) {
	op, cancel := context.WithTimeout(ctx, d.c.OpTimeout)
	defer cancel()
	if e.Type == EventStasisStart {
		d.answered(ctx, op, e)
		return
	}
	d.mu.Lock()
	st := d.calls[e.ChannelID]
	d.mu.Unlock()
	if st == nil {
		return
	}
	switch e.Type {
	case EventDTMF:
		if st.done || !outboundKey(e.Digit) {
			return
		}
		cut(op, d.c.ARI, &st.current)
		if e.Digit == "3" {
			d.play(op, e.ChannelID, st, d.sounds(st.facts))
			return
		}
		_, err := d.c.Store.FlagIncident(op, st.incident, 0, incident.FlagDeskSeen, "ems-desk:seen")
		if errors.Is(err, incident.ErrIllegalTransition) {
			// Sauti has ended the incident during the call. Nothing is stored, so
			// the desk must not hear that it is.
			d.c.Log.Info("the desk confirmed an incident that is over", "incident", st.incident)
			_ = hangupFresh(op, d.c.ARI, e.ChannelID)
			return
		}
		if err != nil {
			d.c.Log.Error("the desk's confirmation was not recorded", "incident", st.incident, "err", err)
			return // no closing words: the desk may press again
		}
		st.done = true
		st.plays++
		st.hangupOn = endAfter(op, d.c.ARI, e.ChannelID, fmt.Sprintf("%s-d%d", e.ChannelID, st.plays), []string{base(d.c.Language) + "ems-desk-confirmed"})
		st.current = st.hangupOn
	case EventPlaybackFinished:
		current := st.current == e.PlaybackID
		if current {
			st.current = ""
		}
		if (st.hangupOn != "" && st.hangupOn == e.PlaybackID) || (current && failed(e)) {
			_ = hangupFresh(op, d.c.ARI, e.ChannelID)
		}
	case EventStasisEnd, EventHangupRequest:
		d.mu.Lock()
		if st.timer != nil {
			st.timer.Stop()
		}
		delete(d.calls, e.ChannelID)
		d.mu.Unlock()
	}
}

func (d *DeskCalls) answered(ctx, op context.Context, e Event) {
	if len(e.Args) == 2 {
		if id, err := uuid.Parse(e.Args[1]); err == nil {
			if facts, err := d.c.Store.MessageFacts(op, id); err == nil {
				st := &deskCall{incident: id, facts: facts}
				d.mu.Lock()
				d.calls[e.ChannelID] = st
				d.mu.Unlock()
				d.limit(ctx, e.ChannelID, st)
				if d.c.ARI.Answer(op, e.ChannelID) == nil {
					d.play(op, e.ChannelID, st, d.sounds(facts))
				}
				return
			}
		}
	}
	_ = hangupFresh(op, d.c.ARI, e.ChannelID)
}

// limit ends the call after Talk, whatever is pressed. The next call relies on
// it. The end of the call removes its state: a key that was pressed before the
// hang-up may still wait in the lane, ahead of that event.
func (d *DeskCalls) limit(ctx context.Context, ch string, st *deskCall) {
	bg := context.WithoutCancel(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	st.timer = time.AfterFunc(d.c.Talk, func() {
		d.mu.Lock()
		live := d.calls[ch] == st
		d.mu.Unlock()
		if live {
			d.c.Log.Warn("a desk call reached its time limit", "incident", st.incident)
			_ = hangupFresh(bg, d.c.ARI, ch)
		}
	})
}

// HangUpAll ends the calls of this process when its term ends: the next leader
// does not know them, and could not hear their keys.
func (d *DeskCalls) HangUpAll(ctx context.Context) {
	d.mu.Lock()
	calls := d.calls
	d.calls = map[string]*deskCall{}
	d.mu.Unlock()
	for ch, st := range calls {
		if st.timer != nil {
			st.timer.Stop()
		}
		_ = hangupFresh(ctx, d.c.ARI, ch)
	}
}

// sounds say what the desk needs to find the place. A landmark that the caller
// typed is never spoken.
func (d *DeskCalls) sounds(f dispatch.MessageFacts) []string {
	b := base(d.c.Language)
	out := append([]string{b + "ems-desk-intro"}, digits(f.Reference)...)
	out = append(out, b+"alert-colour-"+string(f.Severity))
	if f.Category != "" {
		out = append(out, b+"alert-category-"+f.Category)
	}
	if _, ok := d.c.Gazetteer.Ward(f.Ward); ok {
		out = append(out, b+"ward-"+f.Ward)
	}
	if l, ok := d.c.Gazetteer.Landmark(f.Landmark); ok {
		out = append(out, b+"landmark-"+l.ID)
	}
	return append(out, b+"ems-desk-options")
}

func (d *DeskCalls) play(ctx context.Context, ch string, st *deskCall, sounds []string) {
	st.plays++
	pb := fmt.Sprintf("%s-d%d", ch, st.plays)
	if d.c.ARI.Play(ctx, ch, pb, sounds) == nil {
		st.current = pb
	}
}
