package audit

import (
	"context"
	"encoding/binary"
	"fmt"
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
	// AuditMisdated returns the records of a time after this one, or from before
	// Sauti existed.
	AuditMisdated(ctx context.Context, after time.Time) ([]Gap, error)
	// AuditEntriesAfter returns a page of the queued entries, by ID.
	AuditEntriesAfter(ctx context.Context, after uuid.UUID) ([]OutboxRow, error)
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
	Before          time.Time // records from then on were not looked at
	Queued, Entries int64     // what was compared
	Gaps            int64     // how many were found
	First           []Gap     // the first maxGaps of them
}

func (c *Coverage) add(gaps ...Gap) {
	c.Gaps += int64(len(gaps))
	c.First = append(c.First, gaps[:min(len(gaps), maxGaps-len(c.First))]...)
}

const (
	// coverageSpan is how much time one question about the records covers.
	coverageSpan = 24 * time.Hour
	// entryDelay is the longest that an entry's ID may be made after or before its record.
	entryDelay = time.Hour
	// aheadMax is how far ahead of the clock a time may be: its turn comes with the
	// next checks. A later one would never be looked at.
	aheadMax = 24 * time.Hour
	// maxGaps is how many are shown. If a whole day is gone, the first ones tell.
	maxGaps = 100
	// coveragePage is how many ledger entries are looked up at once.
	coveragePage = 1000
)

// VerifyCoverage compares the records older than olderThan with the outbox, and
// the outbox with the ledger. A younger one may still be on its way. It relies on
// no time that is not in the ledger as well: somebody who can change a record can
// change those too. It reads page by page, so a store of any size takes the same
// memory. Only I/O failures return an error.
func VerifyCoverage(ctx context.Context, r Records, l Entries, olderThan time.Duration) (Coverage, error) {
	began, now, err := r.AuditSpan(ctx)
	if err != nil {
		return Coverage{}, err
	}
	c := Coverage{Before: now.Add(-olderThan)}
	for from := began; from.Before(c.Before); from = from.Add(coverageSpan) {
		to := from.Add(coverageSpan)
		if to.After(c.Before) {
			to = c.Before
		}
		gaps, err := r.AuditGaps(ctx, from, to)
		if err != nil {
			return c, err
		}
		c.add(gaps...)
	}
	misdated, err := r.AuditMisdated(ctx, now.Add(aheadMax))
	if err != nil {
		return c, err
	}
	c.add(misdated...)
	if err := c.queued(ctx, r, l, now.Add(aheadMax)); err != nil {
		return c, err
	}
	return c, c.known(ctx, r, l)
}

// queued looks for each queued entry in the ledger. latest is the last time that
// an entry's ID may have.
func (c *Coverage) queued(ctx context.Context, r Records, l Entries, latest time.Time) error {
	var after uuid.UUID
	for {
		page, err := r.AuditEntriesAfter(ctx, after)
		if err != nil || len(page) == 0 {
			return err
		}
		after = page[len(page)-1].ID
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
			if !at.Before(c.Before) && !at.After(latest) {
				continue // perhaps still on its way
			}
			c.Queued++
			req, err := ParseOutboxPayload(row)
			gap := Gap{ID: row.ID, EventType: req.EventType, IncidentID: req.IncidentID}
			switch {
			case err != nil:
				gap = Gap{Problem: GapUnread, ID: row.ID}
			case !held[row.ID]:
				gap.Problem = GapNotInLog
			case at.After(latest) || at.Sub(req.OccurredAt).Abs() > entryDelay:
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
			} else if req, err := ParseOutboxPayload(row); err != nil || sameEntry(req, e) {
				continue // queued names one that cannot be read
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

func (g Gap) String() string {
	s := fmt.Sprintf("%s: %s", g.Problem, g.ID)
	if g.EventType != "" {
		s += " type=" + g.EventType
	}
	if g.IncidentID != nil {
		s += " incident=" + g.IncidentID.String()
	}
	return s
}
