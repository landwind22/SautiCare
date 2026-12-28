package opstore

import (
	"context"
	"fmt"
	"math"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/platform/pg/opstore/opdb"
)

// ResumeSession implements incident.Store.
func (s *Store) ResumeSession(ctx context.Context, p incident.ResumeParams) (incident.Opened, error) {
	params := opdb.ResumeSessionParams{
		IncidentID:        pgID(p.IncidentID),
		Channel:           string(p.Channel),
		SessionID:         pgID(p.SessionID),
		ProviderSessionID: p.ProviderSessionID,
		NetworkCode:       strPtr(p.NetworkCode),
		IdemKey:           p.IdemKey,
	}
	if p.Phone.Ciphertext != nil {
		params.PhoneCt, params.PhoneKeyID = p.Phone.Ciphertext, strPtr(p.Phone.KeyID)
	}
	if p.PhoneMAC.Sum != nil {
		params.PhoneMac, params.PhoneMacKeyID = p.PhoneMAC.Sum, strPtr(p.PhoneMAC.KeyID)
	}
	r, err := s.q.ResumeSession(ctx, params)
	if err != nil {
		return incident.Opened{}, mapErr(err)
	}
	ref, err := incident.ParseReference(r.Reference)
	if err != nil {
		return incident.Opened{}, err
	}
	o := incident.Opened{IncidentID: uuid.UUID(r.IncidentID.Bytes), Reference: ref, T1: r.T1.Time.UTC(), Created: r.Created}
	if r.EventID.Valid {
		o.EventID = uuid.UUID(r.EventID.Bytes)
	}
	return o, nil
}

// FindResumable returns the most recently active unfinished, open incident
// of a caller (any of macs: current and previous key period) whose last
// activity is within window of the database clock. Tool 1 counts as
// unfinished until T2 is recorded too, so a redial after a failed final
// request records it (intake catch-up).
func (s *Store) FindResumable(ctx context.Context, macs []crypto.MAC, window time.Duration) (uuid.UUID, bool, error) {
	if len(macs) == 0 {
		return uuid.UUID{}, false, nil
	}
	secs, err := resumeSeconds(window)
	if err != nil {
		return uuid.UUID{}, false, err
	}
	sums := make([][]byte, len(macs))
	for i, m := range macs {
		sums[i] = m.Sum
	}
	ids, err := s.q.UnfinishedReports(ctx, opdb.UnfinishedReportsParams{Macs: sums, WindowSeconds: secs})
	if err != nil {
		return uuid.UUID{}, false, fmt.Errorf("opstore: unfinished reports: %w", err)
	}
	if len(ids) == 0 {
		return uuid.UUID{}, false, nil
	}
	ids, err = s.q.LastHeard(ctx, opdb.LastHeardParams{Ids: ids, WindowSeconds: secs})
	if err != nil {
		return uuid.UUID{}, false, fmt.Errorf("opstore: find resumable: %w", err)
	}
	if len(ids) == 0 {
		return uuid.UUID{}, false, nil
	}
	return uuid.UUID(ids[0].Bytes), true, nil
}

// ClassifiedRed implements intake.Reader.
func (s *Store) ClassifiedRed(ctx context.Context, id uuid.UUID) (bool, error) {
	red, err := s.q.ClassifiedRed(ctx, pgID(id))
	return red, mapErr(err)
}

// ToldOfRed implements intake.Reader.
func (s *Store) ToldOfRed(ctx context.Context, id uuid.UUID) (bool, error) {
	told, err := s.q.ToldOfRed(ctx, pgID(id))
	return told, mapErr(err)
}

// ReportWaits reports whether a report that OpenReportsForCaller found still
// waits for somebody: nobody has accepted it, and its caller cannot go on with
// it, having done nothing in it within window (FindResumable; op_ivr).
func (s *Store) ReportWaits(ctx context.Context, r dispatch.OpenReport, window time.Duration) (bool, error) {
	secs, err := resumeSeconds(window)
	if err != nil {
		return false, err
	}
	waits, err := s.q.ReportWaits(ctx, opdb.ReportWaitsParams{ID: pgID(r.IncidentID), Finished: r.Finished, WindowSeconds: secs})
	return waits, mapErr(err)
}

func resumeSeconds(window time.Duration) (int32, error) {
	secs := window.Seconds()
	if secs <= 0 || secs > math.MaxInt32 {
		return 0, fmt.Errorf("opstore: resume window %v out of range", window)
	}
	return int32(secs), nil
}

// ListIdle implements intake.IdleReader: open incidents with Tool 1
// unfinished (or finished without T2), no event for idleFor and no abandoned
// flag, oldest first (at most 500 a sweep).
func (s *Store) ListIdle(ctx context.Context, idleFor time.Duration) ([]intake.Idle, error) {
	secs := idleFor.Seconds()
	if secs <= 0 || secs > math.MaxInt32 {
		return nil, fmt.Errorf("opstore: idle time %v out of range", idleFor)
	}
	rows, err := s.q.ListIdle(ctx, int32(secs))
	if err != nil {
		return nil, fmt.Errorf("opstore: list idle: %w", err)
	}
	out := make([]intake.Idle, len(rows))
	for i, r := range rows {
		out[i] = intake.Idle{ID: uuid.UUID(r.ID.Bytes), Danger: deref(r.Danger), Category: deref(r.Category),
			Severity: incident.Severity(deref(r.Severity)), Dispatched: r.Dispatched, Ward: deref(r.Ward)}
	}
	return out, nil
}

// IVRCallIncident finds the incident of a voice call from its call ID
// (op_ivr; the IVR session's provider ID).
func (s *Store) IVRCallIncident(ctx context.Context, callID string) (uuid.UUID, bool, error) {
	ids, err := s.q.IVRCallIncident(ctx, callID)
	if err != nil || len(ids) == 0 {
		return uuid.UUID{}, false, mapErr(err)
	}
	return uuid.UUID(ids[0].IncidentID.Bytes), true, nil
}

// IVRCallReport is IVRCallIncident for the caller's own report, also when it has
// joined another.
func (s *Store) IVRCallReport(ctx context.Context, callID string) (uuid.UUID, bool, error) {
	ids, err := s.q.IVRCallIncident(ctx, callID)
	if err != nil || len(ids) == 0 {
		return uuid.UUID{}, false, mapErr(err)
	}
	return uuid.UUID(ids[0].ReportID.Bytes), true, nil
}

// ListUntoldRed implements intake.IdleReader: open cases with a red report about
// which the coordinator line has not been rung (ADR-0073).
func (s *Store) ListUntoldRed(ctx context.Context, idleFor time.Duration) ([]uuid.UUID, error) {
	secs := int64(idleFor.Seconds())
	if secs < 1 || secs > math.MaxInt32 {
		return nil, fmt.Errorf("opstore: idle time %v out of range", idleFor)
	}
	rows, err := s.q.UntoldRed(ctx, int32(secs))
	if err != nil {
		return nil, fmt.Errorf("opstore: list untold red reports: %w", err)
	}
	out := make([]uuid.UUID, len(rows))
	for i, id := range rows {
		out[i] = uuid.UUID(id.Bytes)
	}
	return out, nil
}

// OpenedAs implements intake.Reader.
func (s *Store) OpenedAs(ctx context.Context, id uuid.UUID, idemKeys []string) (bool, error) {
	same, err := s.q.OpenedAs(ctx, opdb.OpenedAsParams{IncidentID: pgID(id), IdemKeys: idemKeys})
	return same, mapErr(err)
}

// SessionCount is how many sessions, on either channel, have worked on the
// incident.
func (s *Store) SessionCount(ctx context.Context, id uuid.UUID) (int, error) {
	n, err := s.q.SessionCount(ctx, pgID(id))
	if err != nil {
		return 0, fmt.Errorf("opstore: sessions of an incident: %w", err)
	}
	return int(n), nil
}

// ListOverdueDispatch lists a page of dispatching incidents whose dispatch
// timer is overdue by after and unleased, in (due, ID) order after from
// (intake-gw's watchdog, F-05).
func (s *Store) ListOverdueDispatch(ctx context.Context, after time.Duration, from intake.Overdue, limit int) ([]intake.Overdue, error) {
	n, err := i32(limit)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListOverdueDispatch(ctx, opdb.ListOverdueDispatchParams{After: pgtype.Interval{Microseconds: after.Microseconds(), Valid: true},
		FromDue: pgtype.Timestamptz{Time: from.DueAt, Valid: true}, FromID: pgID(from.ID), MaxRows: n})
	if err != nil {
		return nil, fmt.Errorf("opstore: overdue dispatch: %w", err)
	}
	out := make([]intake.Overdue, 0, len(rows))
	for _, r := range rows {
		out = append(out, intake.Overdue{ID: uuid.UUID(r.ID.Bytes), DueAt: r.DueAt.Time})
	}
	return out, nil
}

// ListStalledDispatch lists dispatched incidents dispatch has not acted on
// (no alert, no dispatch escalation) for longer than after (intake-gw's
// watchdog, review I8).
func (s *Store) ListStalledDispatch(ctx context.Context, after time.Duration) ([]uuid.UUID, error) {
	rows, err := s.q.ListStalledDispatch(ctx, pgtype.Interval{Microseconds: after.Microseconds(), Valid: true})
	if err != nil {
		return nil, fmt.Errorf("opstore: stalled dispatch: %w", err)
	}
	out := make([]uuid.UUID, 0, len(rows))
	for _, id := range rows {
		out = append(out, uuid.UUID(id.Bytes))
	}
	return out, nil
}
