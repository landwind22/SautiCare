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

// DeskCall is an incident about which the 912 desk is to be rung, as it was at
// Version. Calls is how often it was rung before.
type DeskCall struct {
	IncidentID uuid.UUID
	Version    int64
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
		out[i] = DeskCall{IncidentID: uuid.UUID(r.ID.Bytes), Version: r.Version, Calls: int(r.Calls)}
	}
	return out, nil
}

// DeskSilence is an incident of which a coordinator is to be told, as it was at
// Version.
type DeskSilence struct {
	IncidentID uuid.UUID
	Version    int64
}

// DeskSilences lists the incidents that nobody at the 912 desk has confirmed in
// time, and of which no coordinator has been told (ivr-controller, op_ivr).
func (s *Store) DeskSilences(ctx context.Context, retry time.Duration, limit int) ([]DeskSilence, error) {
	rows, err := s.q.DeskSilences(ctx, opdb.DeskSilencesParams{Retry: pgtype.Interval{Microseconds: retry.Microseconds(), Valid: true},
		MaxRows: int32(min(limit, 1000))}) //nolint:gosec // bounded above
	if err != nil {
		return nil, fmt.Errorf("opstore: desk silences: %w", err)
	}
	out := make([]DeskSilence, len(rows))
	for i, r := range rows {
		out[i] = DeskSilence{IncidentID: uuid.UUID(r.ID.Bytes), Version: r.Version}
	}
	return out, nil
}

// IncidentFlagged reports whether the incident has the flag.
func (s *Store) IncidentFlagged(ctx context.Context, id uuid.UUID, flag string) (bool, error) {
	f, err := s.q.IncidentFlagged(ctx, opdb.IncidentFlaggedParams{ID: pgID(id), Flag: flag})
	return len(f) == 1 && f[0], mapErr(err)
}

// FlagIncident records a flag once for each key. It reports false when the key
// was used before. With a version it fails with incident.ErrVersionConflict if
// the incident has changed since, so that a decision made on what was read is
// not stored on something else. A closed incident is
// incident.ErrIllegalTransition.
func (s *Store) FlagIncident(ctx context.Context, id uuid.UUID, version int64, flag, idem string) (bool, error) {
	payload, err := json.Marshal(map[string]string{"flag": flag})
	if err != nil {
		return false, err
	}
	a, err := s.Append(ctx, incident.AppendParams{IncidentID: id, ExpectedVersion: version, Type: incident.EvFlagged, Payload: payload,
		ActorKind: incident.ActorSystem, IdemKey: idem})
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
// or no longer does. It reports false once the patient is at a facility or the
// incident is over, also when that happens at the same moment.
func (s *Store) SetAmbulanceNeeded(ctx context.Context, id uuid.UUID, needed bool, idem string) (bool, error) {
	flag := incident.FlagAmbulanceNotNeeded
	if needed {
		flag = incident.FlagAmbulanceNeeded
	}
	for {
		p, err := s.Projection(ctx, id)
		if err != nil {
			return false, err
		}
		if p.State == incident.StateAtFacility || p.State.Terminal() {
			return false, nil
		}
		if _, err := s.FlagIncident(ctx, id, p.Version, flag, idem); err == nil {
			return true, nil
		} else if !errors.Is(err, incident.ErrVersionConflict) || ctx.Err() != nil {
			return false, err
		}
	}
}
