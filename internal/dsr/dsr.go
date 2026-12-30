// Package dsr models Data-Subject Request (R13: 14-day clock) and personal-data
// breach register (R12: 24h / 48h / 72h / 7d timers) lifecycles with zero
// personal data stored in domain structs (Hard Constraints 8 and 12).
package dsr

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

// StatutoryDeadline is the 14-day answer window for data-subject requests (R13).
const StatutoryDeadline = 14 * 24 * time.Hour

// RequestType classifies a data-subject request.
type RequestType string

const (
	TypeAccess          RequestType = "access"
	TypeRectification   RequestType = "rectification"
	TypeErasure         RequestType = "erasure"
	TypeWithdrawal      RequestType = "withdrawal"
	TypeObjection       RequestType = "objection"
	TypeReconsideration RequestType = "reconsideration"
)

// Status tracks a DSR through its lifecycle.
type Status string

const (
	StatusReceived   Status = "received"
	StatusVerifying  Status = "verifying"
	StatusInProgress Status = "in_progress"
	StatusCompleted  Status = "completed"
	StatusRejected   Status = "rejected"
)

var validTypes = []RequestType{TypeAccess, TypeRectification, TypeErasure, TypeWithdrawal, TypeObjection, TypeReconsideration}
var validStatuses = []Status{StatusReceived, StatusVerifying, StatusInProgress, StatusCompleted, StatusRejected}
var codePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$`)

// phoneDigits matches 9 digits in a row, whatever stands between them that is
// no letter. A Ugandan number has 9 after its 0 or 256.
var phoneDigits = regexp.MustCompile(`[0-9]([^0-9a-zA-Z]*[0-9]){8}`)

// idOrHash matches a UUID and a hash of 128 to 256 bits. Many of them have 9
// decimal digits in a row by chance, and no telephone number has either shape.
var idOrHash = regexp.MustCompile(`^([0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|[0-9a-fA-F]{32,64})$`)

// Valid reports whether t is a known DSR type.
func (t RequestType) Valid() bool { return slices.Contains(validTypes, t) }

// Valid reports whether s is a known DSR status.
func (s Status) Valid() bool { return slices.Contains(validStatuses, s) }

// Terminal reports whether no further transitions are allowed from s.
func (s Status) Terminal() bool { return s == StatusCompleted || s == StatusRejected }

// DueAt returns the statutory 14-day deadline for a request received at t.
func DueAt(receivedAt time.Time) time.Time { return receivedAt.UTC().Add(StatutoryDeadline) }

// IsOverdue reports whether an open request has passed its statutory deadline.
func IsOverdue(s Status, dueAt, now time.Time) bool {
	return !s.Terminal() && now.UTC().After(dueAt.UTC())
}

// ValidateCreate checks DSR creation inputs. subjectRef must be an opaque code
// or hash (never a phone number or name). op.create_dsr_request has the same
// rules. A name is not recognised: what a reference looks like is open (D-8).
func ValidateCreate(reqType RequestType, subjectRef string) error {
	if !reqType.Valid() {
		return fmt.Errorf("dsr: unknown request type %q", reqType)
	}
	if phoneDigits.MatchString(subjectRef) && !idOrHash.MatchString(subjectRef) {
		// Not the value: this text is logged and shown.
		return errors.New("dsr: subject_ref holds 9 or more digits in a row, like a telephone number")
	}
	if !codePattern.MatchString(subjectRef) {
		return errors.New("dsr: subject_ref is not an opaque code: letters, digits and . _ : - only, up to 64 characters")
	}
	return nil
}

// CanAdvance enforces forward progress through the DSR workflow.
func CanAdvance(from, to Status) bool {
	if !from.Valid() || !to.Valid() || from.Terminal() {
		return false
	}
	switch from {
	case StatusReceived:
		return to == StatusVerifying || to == StatusInProgress || to == StatusRejected
	case StatusVerifying:
		return to == StatusInProgress || to == StatusRejected
	case StatusInProgress:
		return to == StatusCompleted || to == StatusRejected
	default:
		return false
	}
}
