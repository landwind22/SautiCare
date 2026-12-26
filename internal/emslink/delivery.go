package emslink

import (
	"context"
	"errors"
	"slices"
	"time"

	"sautihealth.com/sauti/internal/incident"
)

// Delivery sends a feed to a partner that has an interface of its own. Order
// matters within an incident and not between two, so an incident whose message
// fails is held back alone and the others go on. Nothing is dropped: what fails
// for now is tried again in each round, and what the partner refuses goes to a
// person. A Delivery is for one goroutine.
type Delivery struct {
	Feed    Feed
	Scope   Scope
	To      Sender
	Refused func(Message, error)

	cursor string
	held   map[incident.Reference][]Message
	order  []incident.Reference // of held, the next to try first
}

// linkDown is how many incidents must fail, with none getting through, before
// a round gives up and leaves the rest for the next one.
const linkDown = 3

const pageSize = 50

// Round reads what is new and then sends all that waits. An error means that
// something still waits; call Round again later. The feed comes first, because
// an erasure in it takes back what waits about that incident.
func (d *Delivery) Round(ctx context.Context) error {
	if err := d.read(ctx); err != nil {
		return err
	}
	var last error
	failed, sent := 0, 0
	for _, ref := range slices.Clone(d.order) {
		if ctx.Err() != nil || (failed >= linkDown && sent == 0) {
			break
		}
		queue := d.held[ref]
		for len(queue) > 0 {
			err := d.To.Send(ctx, queue[0])
			if errors.Is(err, ErrRefused) {
				d.Refused(queue[0], err)
			} else if err != nil {
				last, failed = err, failed+1
				break
			}
			sent++
			queue = queue[1:]
		}
		// An incident that fails goes to the end, so that the next round begins
		// with others. One that is done leaves.
		d.order = slices.DeleteFunc(d.order, func(r incident.Reference) bool { return r == ref })
		if delete(d.held, ref); len(queue) > 0 {
			d.held[ref], d.order = queue, append(d.order, ref)
		}
	}
	return errors.Join(last, ctx.Err())
}

// read puts what is new in the feed behind what waits.
func (d *Delivery) read(ctx context.Context) error {
	if d.held == nil {
		d.held = map[incident.Reference][]Message{}
	}
	for {
		page, err := d.Feed.After(ctx, d.Scope, d.cursor, pageSize)
		if err != nil {
			return err
		}
		for _, m := range page.Messages {
			queue, waits := d.held[m.Reference]
			if !waits {
				d.order = append(d.order, m.Reference)
			}
			if m.Type == ErasureRequested {
				queue = nil // what waits must not be sent any more
			}
			d.held[m.Reference] = append(queue, m)
		}
		if d.cursor = page.Next; len(page.Messages) == 0 {
			return ctx.Err()
		}
	}
}

// Waiting is how many messages are held back, and since when the oldest one is
// due. Somebody must be told when that is long ago.
func (d *Delivery) Waiting() (n int, since time.Time) {
	for _, queue := range d.held {
		n += len(queue)
		if at := queue[0].OccurredAt; since.IsZero() || at.Before(since) {
			since = at
		}
	}
	return n, since
}
