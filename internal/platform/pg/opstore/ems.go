package opstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/pg/opstore/opdb"
)

// The link with the 912 centre (ADR-0063). It adds no table: what it records
// are incident.flagged events.

// EMSChange is an incident that may be shared, at a version.
type EMSChange struct {
	ID      uuid.UUID
	Version int64
}

// EMSChanges lists the incidents of the given severities that changed since a
// moment, from their T2 on (ems-link, op_readonly).
func (s *Store) EMSChanges(ctx context.Context, severities []incident.Severity, since time.Time) ([]EMSChange, error) {
	names := make([]string, len(severities))
	for i, v := range severities {
		names[i] = string(v)
	}
	rows, err := s.q.EMSChanges(ctx, opdb.EMSChangesParams{Severities: names, Since: pgtype.Timestamptz{Time: since, Valid: true}})
	if err != nil {
		return nil, fmt.Errorf("opstore: ems changes: %w", err)
	}
	out := make([]EMSChange, len(rows))
	for i, r := range rows {
		out[i] = EMSChange{ID: uuid.UUID(r.ID.Bytes), Version: r.Version}
	}
	return out, nil
}

// GazetteerVersion returns one stored version, also an earlier one: an incident
// keeps the names of the version that it was located with.
func (s *Store) GazetteerVersion(ctx context.Context, version string) (location.File, error) {
	rows, err := s.q.GazetteerStatus(ctx, version)
	if err != nil {
		return location.File{}, fmt.Errorf("opstore: gazetteer version: %w", err)
	}
	if len(rows) == 0 {
		return location.File{}, ErrNoGazetteer
	}
	return s.gazetteer(ctx, rows[0].Version, rows[0].Status)
}

// DeskCall is an incident about which the 912 desk is to be rung. Calls is how
// often it was rung before.
type DeskCall struct {
	IncidentID uuid.UUID
	Calls      int
}

// DueDeskCalls lists the desk calls due now (ivr-controller, op_ivr).
func (s *Store) DueDeskCalls(ctx context.Context, retry, maxAge time.Duration, limit int) ([]DeskCall, error) {
	rows, err := s.q.DueDeskCalls(ctx, opdb.DueDeskCallsParams{Retry: pgtype.Interval{Microseconds: retry.Microseconds(), Valid: true},
		MaxAge: pgtype.Interval{Microseconds: maxAge.Microseconds(), Valid: true}, MaxRows: int32(min(limit, 1000))}) //nolint:gosec // bounded above
	if err != nil {
		return nil, fmt.Errorf("opstore: due desk calls: %w", err)
	}
	out := make([]DeskCall, len(rows))
	for i, r := range rows {
		out[i] = DeskCall{IncidentID: uuid.UUID(r.ID.Bytes), Calls: int(r.Calls)}
	}
	return out, nil
}

// FlagIncident records a flag once for each key. It reports false when the key
// was used before, and incident.ErrIllegalTransition for a closed incident.
func (s *Store) FlagIncident(ctx context.Context, id uuid.UUID, flag, idem string) (bool, error) {
	payload, err := json.Marshal(map[string]string{"flag": flag})
	if err != nil {
		return false, err
	}
	a, err := s.Append(ctx, incident.AppendParams{IncidentID: id, Type: incident.EvFlagged, Payload: payload, ActorKind: incident.ActorSystem, IdemKey: idem})
	return err == nil && !a.Duplicate, err
}

// AmbulanceNeeded reports the last word of the responders about an ambulance
// (intake-gw, op_intake).
func (s *Store) AmbulanceNeeded(ctx context.Context, id uuid.UUID) (bool, error) {
	rows, err := s.q.AmbulanceNeeded(ctx, pgID(id))
	if err != nil {
		return false, fmt.Errorf("opstore: ambulance needed: %w", err)
	}
	return len(rows) == 1 && rows[0], nil
}

// SetAmbulanceNeeded records that the responder on scene asks for an ambulance,
// or no longer does. It reports false for an incident that is over.
func (s *Store) SetAmbulanceNeeded(ctx context.Context, id uuid.UUID, needed bool, idem string) (bool, error) {
	flag := incident.FlagAmbulanceNotNeeded
	if needed {
		flag = incident.FlagAmbulanceNeeded
	}
	if _, err := s.FlagIncident(ctx, id, flag, idem); errors.Is(err, incident.ErrIllegalTransition) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}
