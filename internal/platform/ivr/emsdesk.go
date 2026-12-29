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
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/metrics"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// Calls to the 912 desk (Option A; ADR-0063). For each red incident Sauti rings
// the dispatch centre of the ward and says the number, the severity, the
// category and the place. A person presses 1. It is information for 912 and
// not a request: dispatch goes on by itself and never waits for these calls.

// DeskStore is the store as desk calls see it (op_ivr).
type DeskStore interface {
	DueDeskCalls(ctx context.Context, retry, maxAge time.Duration, limit int) ([]opstore.DeskCall, error)
	// DeskSilences lists the incidents that nobody at the desk has confirmed in
	// time, and of which no coordinator has been told.
	DeskSilences(ctx context.Context, retry time.Duration, limit int) ([]opstore.DeskSilence, error)
	FlagIncident(ctx context.Context, id uuid.UUID, version int64, flag, idem string) (bool, error)
	// EscalateIf rings the coordinator line about the incident, once per scope, if
	// the incident is as it was read (else incident.ErrVersionConflict).
	EscalateIf(ctx context.Context, incidentID uuid.UUID, version int64, reason, scope string) error
	// IncidentFlagged reports whether the incident has the flag.
	IncidentFlagged(ctx context.Context, id uuid.UUID, flag string) (bool, error)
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
	Lines     *OutgoingLines
	NotPlaced *metrics.Counter
}

// The defaults are PENDING agreement with 912.
const (
	DefaultDeskTalk  = 90 * time.Second
	DefaultDeskRetry = 3 * time.Minute
	DefaultDeskCalls = 3
	// deskMargin is for placing a call and hanging it up.
	deskMargin = 30 * time.Second
	// deskMaxAge keeps a start after a long stop from ringing 912 about old
	// incidents. A coordinator still hears of each (Tell).
	deskMaxAge = time.Hour
	// deskBatch is how many incidents one round takes from each list.
	deskBatch = 50
)

// DeskCalls rings the 912 desk: press 1 to confirm, 3 to hear it again.
type DeskCalls struct {
	c DeskCallsConfig
	// live ends each call after Talk, whatever is pressed: the next one relies
	// on it.
	live *menuCalls

	mu sync.Mutex
	// found are the answered calls that Asterisk named last and that wait to be
	// served (Outbound.Adopt).
	found map[string]bool
}

// waitsNoLonger is for a found call that is served now, or that has ended.
func (d *DeskCalls) waitsNoLonger(ch string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.found, ch)
}

// looked keeps RunOnce from ending a found call that is about to be served.
func (d *DeskCalls) looked(found []ari.Channel) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.found = map[string]bool{}
	for _, ch := range found {
		d.found[ch.ID] = true
	}
}

// serves reports whether this process serves the call, or is about to.
func (d *DeskCalls) serves(ch string) bool {
	d.mu.Lock()
	found := d.found[ch]
	d.mu.Unlock()
	return found || d.live.serves(ch)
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
	d := &DeskCalls{c: c}
	d.live = &menuCalls{ari: c.ARI, log: c.Log, kind: "912 desk", tag: "d", opTimeout: c.OpTimeout, limit: c.Talk, fixed: true,
		freed: d.waitsNoLonger, calls: map[string]*menuCall{}}
	return d, nil
}

// RunOnce rings the desk about every incident that is due. The flag is recorded
// before the call, and only if the incident is as it was read. So two instances
// never ring twice, and nobody is rung who has confirmed meanwhile. One incident
// that fails does not hold up the others: it is looked at again in the next round.
func (d *DeskCalls) RunOnce(ctx context.Context) (int, error) {
	due, err := bounded(ctx, d.c.OpTimeout, func(c context.Context) ([]opstore.DeskCall, error) {
		return d.c.Store.DueDeskCalls(c, d.c.Retry, deskMaxAge, deskBatch)
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, x := range due {
		rang, err := d.call(ctx, x)
		if rang {
			n++
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("incident %s: %w", x.IncidentID, err))
		}
	}
	return n, errors.Join(errs...)
}

// call rings the desk about one incident, and reports whether it did.
func (d *DeskCalls) call(ctx context.Context, x opstore.DeskCall) (bool, error) {
	facts, err := bounded(ctx, d.c.OpTimeout, func(c context.Context) (dispatch.MessageFacts, error) {
		return d.c.Store.MessageFacts(c, x.IncidentID)
	})
	if err != nil {
		return false, err
	}
	if x.Calls > 0 && !d.over(ctx, x) {
		return false, nil
	}
	number, ok := d.number(facts.Ward)
	if !ok || x.Calls >= d.c.MaxCalls {
		fresh, err := d.claim(ctx, x, incident.FlagDeskUnanswered, "ems-desk:unanswered")
		if fresh {
			d.c.Log.Error("the 912 desk did not confirm an incident", "incident", x.IncidentID, "calls", x.Calls, "has_number", ok)
		}
		return false, err
	}
	done, free := d.c.Lines.take(ctx)
	if !free {
		return false, nil // not claimed, so it is due again in the next round
	}
	defer done()
	if fresh, err := d.claim(ctx, x, incident.FlagDeskCalled, fmt.Sprintf("ems-desk:call:%d", x.Calls+1)); err != nil || !fresh {
		return false, err
	}
	if _, err := bounded(ctx, originateTimeout, func(c context.Context) (struct{}, error) {
		return struct{}{}, d.c.ARI.OriginateAs(c, deskChannel(x.IncidentID, x.Calls+1), strings.ReplaceAll(d.c.Dial, "{number}", number), d.c.CallerID, []string{"ems-desk", x.IncidentID.String()}, d.c.Ring)
	}); err != nil {
		d.c.Log.Error("desk call not placed", "incident", x.IncidentID, "err", err) // the next one is due after Retry
		countNotPlaced(d.c.NotPlaced, err)
	}
	return true, nil
}

// Tell rings the coordinator line, once for each incident that nobody at 912 has
// confirmed in time, so that a coordinator telephones 912 (ADR-0073). Sauti goes on
// calling the desk, and a call that is under way postpones nothing.
func (d *DeskCalls) Tell(ctx context.Context) error {
	silent, err := bounded(ctx, d.c.OpTimeout, func(c context.Context) ([]opstore.DeskSilence, error) {
		return d.c.Store.DeskSilences(c, d.c.Retry, deskBatch)
	})
	errs := []error{err}
	for _, x := range silent {
		_, err := bounded(context.WithoutCancel(ctx), d.c.OpTimeout, func(c context.Context) (struct{}, error) {
			return struct{}{}, d.c.Store.EscalateIf(c, x.IncidentID, x.Version, incident.ReasonEMSDeskUnconfirmed, "ems-desk")
		})
		// Over, or changed since it was read: somebody may have confirmed it.
		if err != nil && !errors.Is(err, incident.ErrVersionConflict) && !errors.Is(err, incident.ErrIllegalTransition) {
			errs = append(errs, fmt.Errorf("incident %s: telling a coordinator: %w", x.IncidentID, err))
		}
	}
	return errors.Join(errs...)
}

// deskChannel is the ID of the n-th call about an incident. It is the same in
// every process, so a later one can find a call that an earlier one placed.
func deskChannel(id uuid.UUID, n int) string { return fmt.Sprintf(deskPrefix+"%s-%d", id, n) }

const deskPrefix = "ems-desk-"

// over reports whether the call before is gone from the exchange. One that is
// still open and that nobody serves is past its time: a crash lost its timer, or
// a hang-up failed. It is ended here, and the next round looks again. Without an answer from the
// exchange nobody is rung twice, and nobody is called silent.
func (d *DeskCalls) over(ctx context.Context, x opstore.DeskCall) bool {
	ch := deskChannel(x.IncidentID, x.Calls)
	if d.serves(ch) {
		return false // found late, and begun again: it ends within Talk
	}
	live, err := bounded(ctx, d.c.OpTimeout, func(c context.Context) (bool, error) { return d.c.ARI.ChannelExists(c, ch) })
	switch {
	case err != nil:
		d.c.Log.Error("the exchange did not say whether a desk call is over", "incident", x.IncidentID, "err", err)
	case live && d.serves(ch): // found while the exchange answered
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

// Run rings the desk and tells the coordinators, every interval until ctx ends
// (under leadership). Each has a loop of its own: a call that hangs keeps no
// coordinator from hearing of a case.
func (d *DeskCalls) Run(ctx context.Context, every time.Duration, onErr func(error)) error {
	var telling sync.WaitGroup
	defer telling.Wait()
	telling.Go(func() { _ = every_(ctx, every, func() error { return d.Tell(ctx) }, onErr) })
	return every_(ctx, every, func() error { _, err := d.RunOnce(ctx); return err }, onErr)
}

// Handle runs answered desk calls.
func (d *DeskCalls) Handle(ctx context.Context, e Event) {
	if e.Type != EventStasisStart {
		d.live.handle(ctx, e)
		return
	}
	defer d.waitsNoLonger(e.ChannelID) // from here on, live tells whether the call is served
	id, err := uuid.UUID{}, errors.New("no incident")
	if len(e.Args) == 2 {
		id, err = uuid.Parse(e.Args[1])
	}
	if err != nil {
		_ = hangupFresh(ctx, d.c.ARI, e.ChannelID)
		return
	}
	d.live.start(ctx, e, func() *menuCall {
		facts, ok := factsOrEnd(ctx, d.c.ARI, d.c.Store, d.c.Log, d.c.OpTimeout, e.ChannelID, id)
		if !ok {
			return nil
		}
		return &menuCall{incident: id, closing: base(d.c.Language) + "ems-desk-confirmed",
			done: e.Found && alreadyDone(ctx, d.c.Log, "912 desk", id, func(c context.Context) (bool, error) {
				return d.c.Store.IncidentFlagged(c, id, incident.FlagDeskSeen)
			}),
			menu: func(context.Context) []string { return d.sounds(facts) },
			acknowledge: func(c context.Context) error {
				_, err := d.c.Store.FlagIncident(c, id, 0, incident.FlagDeskSeen, "ems-desk:seen")
				return err
			}}
	})
}

// sounds say what the desk needs to find the place. A landmark that the caller
// typed is never spoken.
func (d *DeskCalls) sounds(f dispatch.MessageFacts) []string {
	b := base(d.c.Language)
	out := append([]string{b + "ems-desk-intro"}, spokenNumber(f.Reference.Spoken())...)
	out = append(out, spokenCondition(d.c.Language, f)...)
	out = append(out, spokenPlace(d.c.Language, d.c.Gazetteer, f)...)
	return append(out, b+"ems-desk-options")
}
