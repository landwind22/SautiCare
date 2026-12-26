package emslink

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
)

// Builder turns an incident's events into the messages that 912 receives.
type Builder struct {
	// Share lists the severities that are shared.
	Share []incident.Severity
	// Places finds the gazetteer version that an incident was located with. With
	// another version, the same event would give other place names.
	Places func(version string) (location.File, bool)
	// Reference finds the public reference of the incident that a call merged into.
	Reference func(uuid.UUID) (incident.Reference, bool)
}

// Messages derives the messages from the incident's whole history. The same
// events, places and severities give the same messages with the same IDs, so an
// outage is repaired by deriving and sending them again; nothing about delivery
// has to be stored first. An incident is shared from T2, once its severity is on
// the list, and stays shared.
//
// With an error come the messages up to the event that caused it. Send them:
// 912 must hear of an emergency even if a later event cannot be read.
func (b Builder) Messages(events []incident.Event) ([]Message, error) {
	var (
		out     []Message
		last    *Incident
		p       incident.Projection
		arrived = []string{}
		places  location.File
	)
	for _, e := range events {
		var err error
		if p, err = incident.Apply(p, e); err != nil {
			return out, fmt.Errorf("emslink: reading the history: %w", err)
		}
		if e.Type == incident.EvDispatchReady {
			var fact struct {
				Version string `json:"gazetteer_version"`
			}
			if err := json.Unmarshal(e.Payload, &fact); err != nil {
				return out, errors.New("emslink: the location has an unreadable payload")
			}
			places, _ = b.Places(fact.Version) // locate says so when it is unknown
		}
		if e.Type == incident.EvArrived {
			var fact struct {
				Role string `json:"role"`
			}
			if err := json.Unmarshal(e.Payload, &fact); err != nil {
				return out, errors.New("emslink: an arrival has an unreadable payload")
			}
			if fact.Role != "" && !slices.Contains(arrived, fact.Role) {
				arrived = append(slices.Clone(arrived), fact.Role)
			}
		}
		if p.T[2] == nil || (last == nil && !slices.Contains(b.Share, p.Severity)) {
			continue
		}
		next, err := b.record(p, places, arrived)
		if err != nil {
			return out, err
		}
		typ := IncidentUpdated
		if last == nil {
			typ = IncidentCreated
		} else if same(*last, *next) {
			continue
		}
		last = next
		m := Message{ID: e.ID, SchemaVersion: SchemaVersion, Type: typ, Reference: p.Reference, OccurredAt: e.RecordedAt.UTC(), Incident: next}
		if err := m.Validate(); err != nil {
			return out, err
		}
		out = append(out, m)
	}
	return out, nil
}

// same compares two records and ignores the revision, which rises with every
// event, also with those that 912 has no use for.
func same(a, b Incident) bool {
	a.Revision, b.Revision = 0, 0
	return reflect.DeepEqual(a, b)
}

func (b Builder) record(p incident.Projection, places location.File, arrived []string) (*Incident, error) {
	i := &Incident{
		Revision: p.Version, Status: p.State, Severity: p.Severity, Category: p.Category, AgeBand: p.AgeBand,
		Location: locate(p, places), RespondersArrived: arrived,
		Times: Times{T1: utc(p.T[1]), T2: utc(p.T[2]), T3: utc(p.T[3]), T4: utc(p.T[4]), T5: utc(p.T[5]), T6: utc(p.T[6]), T7: utc(p.T[7])},
	}
	if p.MergedInto != nil {
		if b.Reference == nil {
			return nil, errors.New("emslink: the builder cannot look up the incident that a call merged into")
		}
		ref, ok := b.Reference(*p.MergedInto)
		if !ok {
			return nil, errors.New("emslink: the incident that a call merged into has no known reference")
		}
		i.MergedInto = &ref
	}
	return i, nil
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// locate names the place from the gazetteer. A landmark that the caller typed
// is sealed, so it is left out, and the zone and quality say what is known. If
// the gazetteer does not have a place, 912 still gets the zone, marked as one
// that somebody must confirm, and never a landmark without a name.
func locate(p incident.Projection, places location.File) Location {
	l := Location{Quality: p.LocationQuality, Ward: Place{ID: p.Ward, Name: p.Ward}}
	if w, ok := places.Ward(p.Ward); ok {
		l.Ward.Name = nameOr(w.Name.EN, p.Ward)
	} else if l.Quality == incident.QualityLandmark {
		l.Quality = incident.QualityFuzzy
	}
	if m, ok := places.Landmark(p.Landmark); ok {
		l.Landmark = &Landmark{ID: m.ID, Name: nameOr(m.Name.EN, m.ID), Lat: m.Point.Lat, Lon: m.Point.Lon}
	} else if l.Quality == incident.QualityLandmark {
		l.Quality = incident.QualityFuzzy
	}
	if p.Zone == nil {
		l.Quality = incident.QualityWard
	}
	// With the ward alone, the zone is only the middle of the ward. A crew must
	// not be sent there.
	if l.Quality != incident.QualityWard {
		l.Zone = &Zone{Grid: GridName, Col: p.Zone.Col, Row: p.Zone.Row}
	}
	return l
}

// nameOr gives the ID of a place whose name may not be sent.
func nameOr(name, id string) string {
	if checkName("name", name) != nil {
		return id
	}
	return name
}
