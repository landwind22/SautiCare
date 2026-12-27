package opstore

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	"sautihealth.com/sauti/internal/audit"
	"sautihealth.com/sauti/internal/platform/pg/opstore/opdb"
)

// auditPage is how many queued entries are read at once.
const auditPage = 1000

// gapProblems says what op.audit_gaps found.
var gapProblems = map[string]string{"missing": audit.GapNoEntry, "gone": audit.GapNoRecord, "changed": audit.GapChanged}

// AuditSpan implements audit.Records.
func (s *Store) AuditSpan(ctx context.Context) (began, now time.Time, err error) {
	r, err := s.q.AuditSpan(ctx)
	if err != nil {
		return began, now, fmt.Errorf("opstore: audit span: %w", err)
	}
	return r.Began.Time, r.Now.Time, nil
}

// AuditGaps implements audit.Records.
func (s *Store) AuditGaps(ctx context.Context, from, to time.Time) ([]audit.Gap, error) {
	rows, err := s.q.AuditGaps(ctx, opdb.AuditGapsParams{FromAt: pgtype.Timestamptz{Time: from, Valid: true}, ToAt: pgtype.Timestamptz{Time: to, Valid: true}})
	if err != nil {
		return nil, fmt.Errorf("opstore: audit gaps: %w", err)
	}
	out := make([]audit.Gap, len(rows))
	for i, r := range rows {
		out[i] = audit.Gap{Problem: gapProblems[r.Problem], ID: r.EventID.Bytes, EventType: r.EventType, IncidentID: idPtr(r.IncidentID)}
	}
	return out, nil
}

// AuditMisdated implements audit.Records.
func (s *Store) AuditMisdated(ctx context.Context, after time.Time) ([]audit.Gap, error) {
	rows, err := s.q.AuditMisdated(ctx, pgtype.Timestamptz{Time: after, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("opstore: misdated records: %w", err)
	}
	out := make([]audit.Gap, len(rows))
	for i, r := range rows {
		out[i] = audit.Gap{Problem: audit.GapMisdated, ID: r.EventID.Bytes, EventType: r.EventType, IncidentID: idPtr(r.IncidentID)}
	}
	return out, nil
}

// AuditEntriesAfter implements audit.Records.
func (s *Store) AuditEntriesAfter(ctx context.Context, after *uuid.UUID) ([]audit.OutboxRow, error) {
	p := opdb.AuditEntriesAfterParams{PageSize: auditPage}
	if after != nil {
		p.After = pgID(*after)
	}
	rows, err := s.q.AuditEntriesAfter(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("opstore: audit entries: %w", err)
	}
	out := make([]audit.OutboxRow, len(rows))
	for i, r := range rows {
		out[i] = audit.OutboxRow{ID: r.ID.Bytes, Payload: r.Payload}
	}
	return out, nil
}

// AuditEntriesKnown implements audit.Records.
func (s *Store) AuditEntriesKnown(ctx context.Context, ids []uuid.UUID) ([]audit.OutboxRow, error) {
	asked := make([]pgtype.UUID, len(ids))
	for i, id := range ids {
		asked[i] = pgID(id)
	}
	rows, err := s.q.AuditEntriesKnown(ctx, asked)
	if err != nil {
		return nil, fmt.Errorf("opstore: audit entries by ID: %w", err)
	}
	out := make([]audit.OutboxRow, len(rows))
	for i, r := range rows {
		out[i] = audit.OutboxRow{ID: r.ID.Bytes, Payload: r.Payload}
	}
	return out, nil
}
