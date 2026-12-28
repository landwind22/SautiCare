package audit

import (
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"time"
	"uuid"
)

// Verify shows that the ledger is whole. Coverage shows that it is complete: each
// record of the operational store has its entry, unchanged, and each entry its
// record (ADR-0071, F-47).

// Gap is one place where the stores do not agree. It holds IDs and codes only.
type Gap struct {
	Problem    string
	ID         uuid.UUID // the record, or the entry if no record is known
	EventType  string
	IncidentID *uuid.UUID
}

// The problems of a Gap.
const (
	GapNoEntry   = "a record without its entry"
	GapNoRecord  = "an entry whose record is gone"
	GapChanged   = "a record that is not what was entered"
	GapMisdated  = "a record of a time that cannot be"
	GapTimes     = "an entry whose ID was not made when the record was"
	GapUnread    = "an entry that cannot be read"
	GapNotInLog  = "an entry that is not in the ledger"
	GapLedger    = "an entry that is not what the ledger holds"
	GapNotQueued = "a ledger entry that the operational store does not know"
)

// Records is the operational store as the check reads it.
type Records interface {
	// AuditSpan is when the first record was made, and the store's clock.
	AuditSpan(ctx context.Context) (began, now time.Time, err error)
	// AuditGaps compares the records of a span of time with their entries.
	AuditGaps(ctx context.Context, from, to time.Time) ([]Gap, error)
	// AuditMisdated returns the records of a time more than aheadMax from now, or
	// from before Sauti existed.
	AuditMisdated(ctx context.Context) ([]Gap, error)
	// AuditEntriesAfter returns a page of the queued entries, by ID. nil: the first.
	AuditEntriesAfter(ctx context.Context, after *uuid.UUID) ([]OutboxRow, error)
	// AuditEntriesKnown returns those of ids that were queued.
	AuditEntriesKnown(ctx context.Context, ids []uuid.UUID) ([]OutboxRow, error)
}

// Entries is the ledger as the check reads it.
type Entries interface {
	Range(ctx context.Context, fromSeq int64, fn func(Entry) error) error
	EntriesByID(ctx context.Context, ids []uuid.UUID) ([]Entry, error)
}

// Coverage is what a check found.
type Coverage struct {
	Queued, Entries int64 // what was compared
	Gaps            int64 // how many were found
	found           func(Gap)
}

func (c *Coverage) add(gaps ...Gap) {
	c.Gaps += int64(len(gaps))
	for _, g := range gaps {
		c.found(g)
	}
}

const (
	// coverageSpan is how much time one question about the records covers.
	coverageSpan = 24 * time.Hour
	// entryDelay is the longest that an entry's ID may be made after or before its record.
	entryDelay = time.Hour
	// aheadMax is how far ahead of the clock a time may be: its turn comes with the
	// next checks. A later one would never be looked at.
	aheadMax = 24 * time.Hour
	// coveragePage is how many ledger entries are looked up at once.
	coveragePage = 1000
)

// VerifyCoverage compares the records from before a time of the store's clock
// (AuditSpan) with the outbox, and the outbox with the ledger, and calls found for
// each gap. A younger record may still be on its way. It relies on
// no time that is not in the ledger as well: somebody who can change a record can
// change those too. It reads page by page, so a store of any size takes the same
// memory. Only I/O failures return an error.
func VerifyCoverage(ctx context.Context, r Records, l Entries, before time.Time, found func(Gap)) (Coverage, error) {
	began, now, err := r.AuditSpan(ctx)
	if err != nil {
		return Coverage{}, err
	}
	c := Coverage{found: found}
	for from := began; from.Before(before); from = from.Add(coverageSpan) {
		to := from.Add(coverageSpan)
		if to.After(before) {
			to = before
		}
		gaps, err := r.AuditGaps(ctx, from, to)
		if err != nil {
			return c, err
		}
		c.add(gaps...)
	}
	misdated, err := r.AuditMisdated(ctx)
	if err != nil {
		return c, err
	}
	c.add(misdated...)
	if err := c.queued(ctx, r, l, began, before, now.Add(aheadMax)); err != nil {
		return c, err
	}
	return c, c.known(ctx, r, l)
}

// queued looks for each queued entry in the ledger. The records were compared from
// began on, and latest is the last time that an entry may have.
func (c *Coverage) queued(ctx context.Context, r Records, l Entries, began, before, latest time.Time) error {
	var after *uuid.UUID
	for {
		page, err := r.AuditEntriesAfter(ctx, after)
		if err != nil || len(page) == 0 {
			return err
		}
		after = &page[len(page)-1].ID
		ids := make([]uuid.UUID, len(page))
		for i, row := range page {
			ids[i] = row.ID
		}
		found, err := l.EntriesByID(ctx, ids)
		if err != nil {
			return err
		}
		held := make(map[uuid.UUID]bool, len(found))
		for _, e := range found {
			held[e.EntryID] = true
		}
		for _, row := range page {
			at := made(row.ID)
			req, err := ParseOutboxPayload(row)
			agree := !at.After(latest) && !req.OccurredAt.After(latest) && at.Sub(req.OccurredAt.Truncate(time.Millisecond)).Abs() <= entryDelay // an ID has no microseconds
			young := !at.Before(before) && !at.After(latest) && !req.OccurredAt.Before(before)
			if err == nil && young && agree {
				continue // perhaps still on its way
			}
			c.Queued++
			gap := Gap{ID: row.ID, EventType: req.EventType, IncidentID: req.IncidentID}
			switch {
			case err != nil && held[row.ID]:
				continue // known reads the row again and names it
			case err != nil:
				gap = Gap{Problem: GapUnread, ID: row.ID}
			case !held[row.ID] && !young:
				gap.Problem = GapNotInLog
			case req.OccurredAt.Before(began): // nothing looked for its record
				gap.Problem = GapMisdated
			case !agree:
				gap.Problem = GapTimes
			default:
				continue
			}
			c.add(gap)
		}
	}
}

// known compares each ledger entry with the one that was queued.
func (c *Coverage) known(ctx context.Context, r Records, l Entries) error {
	var page []Entry
	check := func() error {
		ids := make([]uuid.UUID, len(page))
		for i, e := range page {
			ids[i] = e.EntryID
		}
		found, err := r.AuditEntriesKnown(ctx, ids)
		if err != nil {
			return err
		}
		rows := make(map[uuid.UUID]OutboxRow, len(found))
		for _, row := range found {
			rows[row.ID] = row
		}
		for _, e := range page {
			gap := Gap{ID: e.EntryID, EventType: e.EventType, IncidentID: e.IncidentID}
			if row, ok := rows[e.EntryID]; !ok {
				gap.Problem = GapNotQueued
			} else if req, err := ParseOutboxPayload(row); err != nil {
				gap.Problem = GapUnread
			} else if sameEntry(req, e) {
				continue
			} else {
				gap.Problem = GapLedger
			}
			c.add(gap)
		}
		c.Entries += int64(len(page))
		page = page[:0]
		return nil
	}
	err := l.Range(ctx, 1, func(e Entry) error {
		if page = append(page, e); len(page) < coveragePage {
			return nil
		}
		return check()
	})
	if err != nil || len(page) == 0 {
		return err
	}
	return check()
}

func sameEntry(r AppendRequest, e Entry) bool {
	return r.OccurredAt.Equal(e.OccurredAt) && r.EventType == e.EventType && r.LogicVersion == e.LogicVersion &&
		r.PayloadSHA256 == e.PayloadSHA256 && sameID(r.IncidentID, e.IncidentID) && sameID(r.StaffID, e.StaffID)
}

func sameID(a, b *uuid.UUID) bool { return a == b || a != nil && b != nil && *a == *b }

// made is the time in a version 7 UUID.
func made(id uuid.UUID) time.Time {
	return time.UnixMilli(int64(binary.BigEndian.Uint64(id[:8]) >> 16))
}

// eventTypes are the types that Sauti writes. A test looks for each one that the
// database's functions name, and every integration test for those that it wrote.
var eventTypes = []string{
	"alert.declined", "alert.issued", "alert.no_response", "alert.stood_down", "bridge.call_ended", "bridge.call_started",
	"breach.authority_reconciled", "breach.recorded", "breach.updated", "caller.notified", "config.published", "config.withdrawn",
	"consent.updated", "coordinator.acknowledged", "coordinator.call_started", "coordinator.changed",
	"dispatch.resumed", "dispatch.stopping_rule_breached", "dispatch.suspended", "dsr.created", "dsr.updated",
	"escalation.acknowledged", "followup.attempted",
	"incident.classified", "incident.closed", "incident.dispatch_ready", "incident.escalated", "incident.flagged",
	"incident.forward_acknowledged", "incident.forward_timed_out", "incident.forwarded", "incident.merge_absorbed", "incident.merged",
	"incident.severity_raised", "incident.split", "incident.unmerged", "privacy.phone_revealed",
	"responder.accepted", "responder.arrived", "responder.at_facility", "responder.availability_updated", "responder.changed", "responder.departed",
	"responder.duty_set", "responder.gates_updated", "responder.qualifications_updated", "responder.registered", "responder.removed", "screen.answered", "session.resumed", "session.started",
}

// KnownType reports whether Sauti writes events of this type.
func KnownType(t string) bool { return slices.Contains(eventTypes, t) }

// String shows a type only if Sauti writes it: a hand in the store can write
// anything there, also a name.
func (g Gap) String() string {
	s := fmt.Sprintf("%s: %s", g.Problem, g.ID)
	if KnownType(g.EventType) {
		s += " type=" + g.EventType
	} else if g.EventType != "" {
		s += " type=(not one of Sauti's)"
	}
	if g.IncidentID != nil {
		s += " incident=" + g.IncidentID.String()
	}
	return s
}
