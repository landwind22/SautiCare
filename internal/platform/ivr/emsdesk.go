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
	FlagIncident(ctx context.Context, id uuid.UUID, flag, idem string) (bool, error)
	MessageFacts(ctx context.Context, incidentID uuid.UUID) (dispatch.MessageFacts, error)
}

// DeskCallsConfig wires desk calls.
type DeskCallsConfig struct {
	ARI       AlertARI
	Store     DeskStore
	Dial      string // endpoint template with {number}
	CallerID  string
	Gazetteer location.File // the wards' dispatch centres and their numbers
	Ring      time.Duration
	Language  string
	Log       *slog.Logger
	OpTimeout time.Duration
	NoInput   time.Duration
	Retry     time.Duration // between two calls about one incident (default DefaultDeskRetry)
	MaxCalls  int           // then the desk counts as unanswered (default DefaultDeskCalls)
}

// The defaults are PENDING agreement with 912.
const (
	DefaultDeskRetry = 2 * time.Minute
	DefaultDeskCalls = 3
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
	if c.NoInput <= 0 {
		c.NoInput = DefaultNoInput
	}
	if c.Retry <= 0 {
		c.Retry = DefaultDeskRetry
	}
	if c.MaxCalls <= 0 {
		c.MaxCalls = DefaultDeskCalls
	}
	return &DeskCalls{c: c, calls: map[string]*deskCall{}}, nil
}

// RunOnce rings about every incident that is due. The flag is recorded before
// the call, so two instances never ring twice.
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
		number, ok := d.number(facts.Ward)
		if !ok || x.Calls >= d.c.MaxCalls {
			if _, err := d.flag(ctx, x.IncidentID, incident.FlagDeskUnanswered, "ems-desk:unanswered"); err != nil {
				return n, err
			}
			d.c.Log.Error("the 912 desk did not confirm an incident", "incident", x.IncidentID, "calls", x.Calls, "has_number", ok)
			continue
		}
		fresh, err := d.flag(ctx, x.IncidentID, incident.FlagDeskCalled, fmt.Sprintf("ems-desk:call:%d", x.Calls+1))
		if err != nil {
			return n, err
		}
		if !fresh {
			continue
		}
		n++
		if _, err := bounded(ctx, originateTimeout, func(c context.Context) (string, error) {
			return d.c.ARI.Originate(c, strings.ReplaceAll(d.c.Dial, "{number}", number), d.c.CallerID, []string{"ems-desk", x.IncidentID.String()}, d.c.Ring)
		}); err != nil {
			d.c.Log.Error("desk call not placed", "incident", x.IncidentID, "err", err) // the next one is due after Retry
		}
	}
	return n, nil
}

// flag records a flag. An incident that has ended meanwhile needs none.
func (d *DeskCalls) flag(ctx context.Context, id uuid.UUID, flag, idem string) (bool, error) {
	fresh, err := bounded(context.WithoutCancel(ctx), d.c.OpTimeout, func(c context.Context) (bool, error) {
		return d.c.Store.FlagIncident(c, id, flag, idem)
	})
	if errors.Is(err, incident.ErrIllegalTransition) {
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
		d.arm(ctx, e.ChannelID, st)
		cut(op, d.c.ARI, &st.current)
		if e.Digit == "3" {
			d.play(op, e.ChannelID, st, d.sounds(st.facts))
			return
		}
		if _, err := d.flag(op, st.incident, incident.FlagDeskSeen, "ems-desk:seen"); err != nil {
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
				d.arm(ctx, e.ChannelID, st)
				if d.c.ARI.Answer(op, e.ChannelID) == nil {
					d.play(op, e.ChannelID, st, d.sounds(facts))
				}
				return
			}
		}
	}
	_ = hangupFresh(op, d.c.ARI, e.ChannelID)
}

// arm starts the no-input time, or starts it again.
func (d *DeskCalls) arm(ctx context.Context, ch string, st *deskCall) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if st.timer != nil {
		st.timer.Reset(d.c.NoInput)
		return
	}
	bg := context.WithoutCancel(ctx)
	st.timer = time.AfterFunc(d.c.NoInput, func() {
		d.mu.Lock()
		live := d.calls[ch] == st
		delete(d.calls, ch)
		d.mu.Unlock()
		if live {
			d.c.Log.Warn("desk call hung up after no input", "incident", st.incident)
			_ = hangupFresh(bg, d.c.ARI, ch)
		}
	})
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
