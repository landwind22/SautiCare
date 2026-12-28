package opstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/pg/opstore/opdb"
	"sautihealth.com/sauti/internal/responder"
)

// The masked bridge (op_ivr; Build Prompt §10.5, ADR-0028): who a caller of
// the bridge number may be connected to, and the log of bridge calls.

// BridgeTargetsForResponder lists the open assignments a responder holds.
func (s *Store) BridgeTargetsForResponder(ctx context.Context, responderID uuid.UUID) ([]dispatch.BridgeTarget, error) {
	rows, err := s.q.BridgeTargetsForResponder(ctx, pgID(responderID))
	if err != nil {
		return nil, fmt.Errorf("opstore: bridge targets: %w", err)
	}
	out := make([]dispatch.BridgeTarget, 0, len(rows))
	for _, r := range rows {
		out = append(out, bridgeTarget(r.IncidentID, r.Reference, r.Role, r.ResponderID))
	}
	return out, nil
}

// BridgeTargetsForCaller lists the responders assigned to the open incidents
// reported from a number (its lookup MACs).
func (s *Store) BridgeTargetsForCaller(ctx context.Context, macs []crypto.MAC) ([]dispatch.BridgeTarget, error) {
	sums := make([][]byte, len(macs))
	for i, m := range macs {
		sums[i] = m.Sum
	}
	rows, err := s.q.BridgeTargetsForCaller(ctx, sums)
	if err != nil {
		return nil, fmt.Errorf("opstore: caller bridge targets: %w", err)
	}
	out := make([]dispatch.BridgeTarget, 0, len(rows))
	for _, r := range rows {
		t := bridgeTarget(r.IncidentID, r.Reference, r.Role, r.ResponderID)
		t.Language = r.Language
		out = append(out, t)
	}
	return out, nil
}

func bridgeTarget(inc pgtype.UUID, ref, role string, resp pgtype.UUID) dispatch.BridgeTarget {
	return dispatch.BridgeTarget{IncidentID: uuid.UUID(inc.Bytes), Reference: incident.Reference(ref), Role: responder.Role(role),
		ResponderID: uuid.UUID(resp.Bytes)}
}

// OpenReportsForCaller finds the open incidents reported from a number (its
// lookup MACs), assigned or not: first those that nobody has accepted, then by
// the caller's latest session (at most 20).
func (s *Store) OpenReportsForCaller(ctx context.Context, macs []crypto.MAC) ([]dispatch.OpenReport, error) {
	sums := make([][]byte, len(macs))
	for i, m := range macs {
		sums[i] = m.Sum
	}
	rows, err := s.q.OpenReportsForCaller(ctx, sums)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]dispatch.OpenReport, len(rows))
	for i, r := range rows {
		out[i] = dispatch.OpenReport{IncidentID: r.ID.Bytes, Unaccepted: r.Unaccepted, Finished: r.Finished}
	}
	return out, nil
}

// Escalate records an incident.escalated event for reason through the
// single write path, once per scope (a bridge call) and, with every > 0,
// once per window of that length on the database's clock.
func (s *Store) Escalate(ctx context.Context, incidentID uuid.UUID, reason, scope string, every time.Duration) error {
	if every > 0 {
		secs, err := i32(int(every / time.Second))
		if err != nil {
			return err
		}
		if secs < 1 {
			return fmt.Errorf("opstore: escalation window %v is under a second", every)
		}
		n, err := s.q.ClockWindow(ctx, secs)
		if err != nil {
			return mapErr(err)
		}
		scope += ":" + strconv.FormatInt(n, 10)
	}
	return s.EscalateIf(ctx, incidentID, 0, reason, scope)
}

// EscalateIf is Escalate for an incident that has not changed since version was
// read; else it is incident.ErrVersionConflict. One that is recorded already
// stays so, whatever the version. 0 is any version.
func (s *Store) EscalateIf(ctx context.Context, incidentID uuid.UUID, version int64, reason, scope string) error {
	payload, err := json.Marshal(map[string]string{"reason": reason})
	if err != nil {
		return err
	}
	_, err = s.Append(ctx, incident.AppendParams{IncidentID: incidentID, ExpectedVersion: version, Type: incident.EvEscalated, Payload: payload,
		ActorKind: incident.ActorSystem, IdemKey: incident.EscalationKey(reason, "") + ":" + scope})
	return err
}

// BeginBridgeCall logs a bridge call's start (an open assignment is needed).
func (s *Store) BeginBridgeCall(ctx context.Context, incidentID uuid.UUID, initiatedBy string) (uuid.UUID, error) {
	id, err := s.q.BeginBridgeCall(ctx, opdb.BeginBridgeCallParams{IncidentID: pgID(incidentID), InitiatedBy: initiatedBy})
	if err != nil {
		return uuid.UUID{}, mapErr(err)
	}
	return uuid.UUID(id.Bytes), nil
}

// BridgeCallLeft is what a new leader needs to know about a bridge call that an
// earlier one placed; no incident once that has closed.
func (s *Store) BridgeCallLeft(ctx context.Context, id uuid.UUID) (dispatch.BridgeCallLeft, error) {
	rows, err := s.q.BridgeCallLeft(ctx, pgID(id))
	if err != nil || len(rows) == 0 {
		return dispatch.BridgeCallLeft{}, mapErr(err)
	}
	return dispatch.BridgeCallLeft{Incident: uuid.UUID(rows[0].IncidentID.Bytes), Waiting: rows[0].Waiting, Answered: rows[0].Answered}, nil
}

// BridgeCallAnswered logs the answer of the bridge call's other leg.
func (s *Store) BridgeCallAnswered(ctx context.Context, id uuid.UUID) error {
	return mapErr(s.q.BridgeCallAnswered(ctx, pgID(id)))
}

// FinishBridgeCall logs a bridge call's end and result, once.
func (s *Store) FinishBridgeCall(ctx context.Context, id uuid.UUID, result string) error {
	_, err := s.q.FinishBridgeCall(ctx, opdb.FinishBridgeCallParams{ID: pgID(id), Result: result})
	return mapErr(err)
}

// DispatchSurge reports the surge flag (op_readonly, op_console, op_dispatch).
func (s *Store) DispatchSurge(ctx context.Context) (dispatch.Surge, error) {
	r, err := s.q.DispatchSurge(ctx)
	if err != nil {
		return dispatch.Surge{}, fmt.Errorf("opstore: surge: %w", err)
	}
	return dispatch.Surge{Waiting: int(r.Waiting), Available: int(r.Available), Surge: r.Surge}, nil
}
