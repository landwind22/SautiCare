// Package emsfeed fills the feed of the 912 link from the operational store
// (ADR-0063). It only reads. The messages follow from the event log, so after a
// restart the same messages are there again with the same IDs.
package emsfeed

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync/atomic"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// Store is the operational store as the link reads it (op_readonly).
type Store interface {
	EMSChanges(ctx context.Context, severities []incident.Severity, since time.Time) ([]opstore.EMSChange, error)
	Events(ctx context.Context, id uuid.UUID) ([]incident.Event, error)
	Projection(ctx context.Context, id uuid.UUID) (incident.Projection, error)
	GazetteerVersion(ctx context.Context, version string) (location.File, error)
}

// Window is how far back a start looks. An incident that has not changed for so
// long is not shared again.
const Window = 48 * time.Hour

// Publisher keeps a journal in step with the store. It is for one goroutine,
// except ReadAt and Withheld.
type Publisher struct {
	Store   Store
	Journal *emslink.Journal
	Share   []incident.Severity
	Log     *slog.Logger

	seen   map[uuid.UUID]int64
	broken map[uuid.UUID]bool // could not be shared in full
	places map[string]location.File
	readAt atomic.Int64 // Unix nanoseconds
	held   atomic.Int64 // the size of broken
}

// Withheld is how many incidents could not be shared in full. It goes to 912,
// which must then telephone, because the feed alone looks complete.
func (p *Publisher) Withheld() int { return int(p.held.Load()) }

// ReadAt is when the store was last read in full. It goes to partners as as_of,
// so that they can tell a stopped feed from a quiet day.
func (p *Publisher) ReadAt() time.Time { return time.Unix(0, p.readAt.Load()) }

// Sync reads what has changed and publishes it. If the store cannot be read,
// ReadAt stays where it was. An incident that cannot be built in full does not
// stop the others: what can be sent about it is sent, and it counts as withheld
// until it can be, or until it has not changed for Window.
func (p *Publisher) Sync(ctx context.Context) error {
	if p.seen == nil {
		p.seen, p.broken, p.places = map[uuid.UUID]int64{}, map[uuid.UUID]bool{}, map[string]location.File{}
	}
	begin := time.Now()
	changes, err := p.Store.EMSChanges(ctx, p.Share, begin.Add(-Window))
	if err != nil {
		return err
	}
	type item struct {
		incident uuid.UUID
		m        emslink.Message
	}
	var fresh []item
	done, failed := map[uuid.UUID]int64{}, map[uuid.UUID]bool{}
	listed := map[uuid.UUID]bool{}
	for _, c := range changes {
		listed[c.ID] = true
		if p.seen[c.ID] == c.Version {
			continue
		}
		events, err := p.Store.Events(ctx, c.ID)
		if err != nil {
			return fmt.Errorf("emsfeed: events: %w", err)
		}
		msgs, err := p.build(ctx, events)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errStore) {
			return err
		}
		if err != nil {
			failed[c.ID] = true
			p.Log.Error("an incident could not be shared in full", "incident", c.ID, "err", err)
		}
		done[c.ID] = c.Version
		for _, m := range msgs {
			fresh = append(fresh, item{c.ID, m})
		}
	}
	slices.SortStableFunc(fresh, func(a, b item) int { return a.m.OccurredAt.Compare(b.m.OccurredAt) })
	for _, x := range fresh {
		m := x.m
		if m.Withdrawal != nil && p.Journal.Served(m.Withdrawal.RequestID) {
			continue
		}
		if err := p.Journal.Publish(m); err != nil {
			failed[x.incident] = true
			p.Log.Error("a message could not be published", "type", m.Type, "message", m.ID, "err", err)
		}
	}
	for id, v := range done {
		p.seen[id] = v
		if delete(p.broken, id); failed[id] {
			p.broken[id] = true
		}
	}
	maps.DeleteFunc(p.seen, func(id uuid.UUID, _ int64) bool { return !listed[id] })
	maps.DeleteFunc(p.broken, func(id uuid.UUID, _ bool) bool { return !listed[id] })
	p.held.Store(int64(len(p.broken)))
	p.readAt.Store(begin.UnixNano())
	return nil
}

// errStore marks a failure of the store, which the next round may not have.
var errStore = errors.New("emsfeed: the store could not be read")

func (p *Publisher) build(ctx context.Context, events []incident.Event) ([]emslink.Message, error) {
	var failed error
	b := emslink.Builder{Share: p.Share,
		Places: func(version string) (location.File, bool) {
			f, ok := p.places[version]
			if ok {
				return f, true
			}
			f, err := p.Store.GazetteerVersion(ctx, version)
			if errors.Is(err, opstore.ErrNoGazetteer) {
				return location.File{}, false
			}
			if err != nil {
				failed = err
				return location.File{}, false
			}
			p.places[version] = f
			return f, true
		},
		Reference: func(id uuid.UUID) (incident.Reference, bool) {
			into, err := p.Store.Projection(ctx, id)
			if err != nil && !errors.Is(err, incident.ErrNotFound) {
				failed = err
			}
			return into.Reference, err == nil
		}}
	msgs, err := b.Messages(events)
	if failed != nil {
		return nil, fmt.Errorf("%w: %w", errStore, failed)
	}
	return msgs, err
}

// Run syncs at each interval until ctx ends.
func (p *Publisher) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := p.Sync(sctx); err != nil && ctx.Err() == nil {
			p.Log.Error("the 912 feed could not read the store", "err", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
