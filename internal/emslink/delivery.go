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
	order  []incident.Reference // of held, the longest wait first
}

// linkDown is how many incidents in a row must fail, with none getting
// through, before a round gives up and leaves the rest for the next one.
const linkDown = 3

const pageSize = 50

// Round sends what is waiting and then what is new. An error means that
// something is still waiting; call Round again later.
func (d *Delivery) Round(ctx context.Context) error {
	if d.held == nil {
		d.held = map[incident.Reference][]Message{}
	}
	var last error
	failed, sent := 0, 0
	try := func(m Message) bool {
		if ctx.Err() != nil || (failed >= linkDown && sent == 0) {
			return false
		}
		err := d.To.Send(ctx, m)
		if errors.Is(err, ErrRefused) {
			d.Refused(m, err)
			err = nil
		}
		if err != nil {
			last, failed = err, failed+1
			return false
		}
		sent++
		return true
	}
	for _, ref := range slices.Clone(d.order) {
		queue := d.held[ref]
		for len(queue) > 0 && try(queue[0]) {
			queue = queue[1:]
		}
		if d.held[ref] = queue; len(queue) == 0 {
			delete(d.held, ref)
			d.order = slices.DeleteFunc(d.order, func(r incident.Reference) bool { return r == ref })
		}
	}
	for ctx.Err() == nil {
		page, err := d.Feed.After(ctx, d.Scope, d.cursor, pageSize)
		if err != nil {
			return errors.Join(last, err)
		}
		for _, m := range page.Messages {
			queue, waiting := d.held[m.Reference]
			switch {
			case waiting && m.Type == ErasureRequested:
				d.held[m.Reference] = []Message{m} // what waits must not be sent any more
			case waiting:
				d.held[m.Reference] = append(queue, m)
			case !try(m):
				d.held[m.Reference] = []Message{m}
				d.order = append(d.order, m.Reference)
			}
		}
		d.cursor = page.Next
		if len(page.Messages) == 0 {
			break
		}
	}
	return errors.Join(last, ctx.Err())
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
