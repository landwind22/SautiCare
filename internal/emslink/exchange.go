package emslink

import (
	"context"
	"errors"
	"time"
)

// Page is one read of the feed. Next is the cursor for the read after it. The
// page holds everything that Sauti knew at AsOf, up to the limit. An old AsOf
// means that the feed has stopped, not that nothing has happened.
type Page struct {
	Messages []Message `json:"messages"`
	Next     string    `json:"next"`
	AsOf     time.Time `json:"as_of"`
	// Withheld counts the incidents whose latest state Sauti could not send.
	// Without it, a partner would take a skipped update for a quiet feed.
	Withheld int `json:"withheld"`
}

// Receipt says what became of a partner's message.
type Receipt struct {
	Duplicate bool
	// Request is the state of the ambulance request that the message names: open
	// or withdrawn. It is empty when the message names none.
	Request string
}

// The states of an ambulance request in a Receipt.
const (
	RequestOpen      = "open"
	RequestWithdrawn = "withdrawn"
)

// Feed gives the messages in a scope, in order of publication. An empty cursor
// starts at the beginning, and a cursor may be used again.
type Feed interface {
	After(ctx context.Context, scope Scope, cursor string, limit int) (Page, error)
}

// Inbox records what a partner sends.
type Inbox interface {
	// Record keeps a message once. The partner may only write about what it
	// could read in its scope.
	Record(ctx context.Context, partner string, scope Scope, m Message) (Receipt, error)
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
	// ErrHandoverWithdrawn reports the confirmation of a handover that Sauti has
	// taken back.
	ErrHandoverWithdrawn = errors.New("emslink: the handover was withdrawn")
	// ErrRefused reports a message that the partner will not accept if it is sent again.
	ErrRefused = errors.New("emslink: the partner refused the message")
	// ErrUncertain reports a message that went out, and that the partner may have
	// or not: no answer came back, or an answer that does not say so.
	ErrUncertain = errors.New("emslink: the partner may have the message or not")
)
