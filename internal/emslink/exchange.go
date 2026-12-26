package emslink

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"uuid"
)

// Page is one read of the feed. Next is the cursor for the read after it.
type Page struct {
	Messages []Message `json:"messages"`
	Next     string    `json:"next"`
}

// Scope is what one partner may see: some message types and, for handover
// records, only those addressed to the facilities that it serves.
type Scope struct {
	Types      []Type
	Facilities []string
}

// sees reports whether m is for this partner. An erasure is judged by the
// incident that it is about, not here.
func (s Scope) sees(m Message) bool {
	return slices.Contains(s.Types, m.Type) && (m.Handover == nil || slices.Contains(s.Facilities, m.Handover.FacilityID))
}

// Feed gives the messages in a scope, oldest first. An empty cursor starts at
// the beginning, and a cursor may be used again.
type Feed interface {
	After(ctx context.Context, scope Scope, cursor string, limit int) (Page, error)
}

// Inbox records what a partner sends.
type Inbox interface {
	// Record reports false for a message that it already holds. The partner may
	// only write about what it could read in its scope.
	Record(ctx context.Context, partner string, scope Scope, m Message) (recorded bool, err error)
}

// Sender delivers one message to a partner.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

var (
	// ErrCursor reports a cursor that the feed did not give out.
	ErrCursor = errors.New("emslink: unknown cursor")
	// ErrConflict reports a message ID that was used before for other content.
	ErrConflict = errors.New("emslink: message_id was used for a different message")
	// ErrUnknownReference reports an incident, a request or a handover that was
	// not shared with the partner.
	ErrUnknownReference = errors.New("emslink: this was not shared with this partner")
	// ErrRefused reports a message that the partner will not accept if it is sent again.
	ErrRefused = errors.New("emslink: the partner refused the message")
)

// Deliver sends everything after cursor, in order, and returns the cursor of
// the last message that is dealt with. It stops at the first temporary failure,
// so nothing is lost or overtaken. A refused message goes to refused, because a
// person must look at it, and does not hold up the others.
func Deliver(ctx context.Context, feed Feed, scope Scope, to Sender, cursor string, refused func(Message, error)) (string, error) {
	for {
		page, err := feed.After(ctx, scope, cursor, 1)
		if err != nil || len(page.Messages) == 0 {
			return cursor, err
		}
		switch err := to.Send(ctx, page.Messages[0]); {
		case errors.Is(err, ErrRefused):
			refused(page.Messages[0], err)
		case err != nil:
			return cursor, err
		}
		cursor = page.Next
	}
}

// Journal is a Feed and an Inbox in memory, for the sandbox and tests. Keeping
// what 912 sends needs a new kind of record, which the DPO must approve first.
type Journal struct {
	mu       sync.Mutex
	out      []Message
	received map[uuid.UUID]receipt
	order    []uuid.UUID
}

type receipt struct {
	partner string
	encoded string
	m       Message
}

// Publish adds a message to the feed. Publishing it again changes nothing.
func (j *Journal) Publish(ms ...Message) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, m := range ms {
		if err := m.Validate(); err != nil {
			return err
		}
		if !slices.ContainsFunc(j.out, func(o Message) bool { return o.ID == m.ID }) {
			j.out = append(j.out, m)
		}
	}
	return nil
}

// After implements Feed. The cursor is a position in the journal.
func (j *Journal) After(_ context.Context, scope Scope, cursor string, limit int) (Page, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	pos := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 || n > len(j.out) || strconv.Itoa(n) != cursor {
			return Page{}, ErrCursor
		}
		pos = n
	}
	page := Page{Messages: []Message{}}
	for ; pos < len(j.out) && len(page.Messages) < limit; pos++ {
		if j.visible(scope, j.out[pos]) {
			page.Messages = append(page.Messages, j.out[pos])
		}
	}
	page.Next = strconv.Itoa(pos)
	return page, nil
}

// Record implements Inbox.
func (j *Journal) Record(_ context.Context, partner string, scope Scope, m Message) (bool, error) {
	encoded, err := Encode(m)
	if err != nil {
		return false, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.answers(scope, m) {
		return false, ErrUnknownReference
	}
	if prev, dup := j.received[m.ID]; dup {
		if prev.partner != partner || prev.encoded != string(encoded) {
			return false, ErrConflict
		}
		return false, nil
	}
	if j.received == nil {
		j.received = map[uuid.UUID]receipt{}
	}
	j.received[m.ID] = receipt{partner: partner, encoded: string(encoded), m: m}
	j.order = append(j.order, m.ID)
	return true, nil
}

// visible adds to Scope.sees that a partner hears of an erasure only if it was
// sent something about that incident.
func (j *Journal) visible(scope Scope, m Message) bool {
	return scope.sees(m) && (m.Type != ErasureRequested || slices.ContainsFunc(j.out, func(o Message) bool {
		return o.Reference == m.Reference && o.Type != ErasureRequested && scope.sees(o)
	}))
}

// answers reports whether m is about something that was shared in this scope:
// a request for the status that names it, the facility's own handover for a
// confirmation, and otherwise the incident.
func (j *Journal) answers(scope Scope, m Message) bool {
	return slices.ContainsFunc(j.out, func(o Message) bool {
		if o.Reference != m.Reference || !j.visible(scope, o) {
			return false
		}
		switch {
		case m.Confirmation != nil:
			return o.Handover != nil && o.Handover.FacilityID == m.Confirmation.FacilityID
		case m.Ambulance != nil && m.Ambulance.RequestID != nil:
			return o.AmbulanceRequest != nil && o.AmbulanceRequest.RequestID == *m.Ambulance.RequestID
		}
		return true
	})
}

// Received lists what partners sent, in the order of arrival.
func (j *Journal) Received() []Message {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]Message, 0, len(j.order))
	for _, id := range j.order {
		out = append(out, j.received[id].m)
	}
	return out
}
