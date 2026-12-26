package emslink

import (
	"crypto/sha256"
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
// A state that cannot be sent does not end it: the next one that can is sent.
// With an error come the messages that there are. Send them: 912 must hear of
// an emergency even if one event of it is of no use.
func (b Builder) Messages(events []incident.Event) ([]Message, error) {
	var (
		out     []Message
		last    *Incident
		p       incident.Projection
		arrived = []string{}
		places  location.File
		needed  bool       // the last word of the responders about an ambulance
		request *uuid.UUID // the request that stands
		unsent  error      // why the latest state could not be sent
	)
	add := func(m Message) error {
		if err := m.Validate(); err != nil {
			return err
		}
		out = append(out, m)
		return nil
	}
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
		if e.Type == incident.EvFlagged {
			switch flagOf(e) {
			case incident.FlagAmbulanceNeeded:
				needed = true
			case incident.FlagAmbulanceNotNeeded:
				needed = false
			}
		}
		if p.State == incident.StateAtFacility || p.State.Terminal() {
			needed = false // the patient has arrived, or Sauti has ended the incident
		}
		if p.T[2] == nil || (last == nil && !slices.Contains(b.Share, p.Severity)) {
			continue
		}
		next, err := b.record(p, places, arrived)
		if err == nil {
			err = next.validate(IncidentUpdated)
		}
		if err != nil {
			unsent = err // wait for a state that can be sent
			continue
		}
		message := func(id uuid.UUID, typ Type) Message {
			return Message{ID: id, SchemaVersion: SchemaVersion, Type: typ, Reference: p.Reference, OccurredAt: e.RecordedAt.UTC()}
		}
		if last == nil || !same(*last, *next) {
			m := message(e.ID, IncidentUpdated)
			if last == nil {
				m.Type = IncidentCreated
			}
			last, m.Incident = next, next
			if err := add(m); err != nil {
				return out, err
			}
		}
		unsent = nil
		switch {
		case needed && request == nil:
			m := message(derived(e.ID, AmbulanceRequested), AmbulanceRequested)
			// No list of reasons is agreed. The contract has placeholders.
			m.AmbulanceRequest = &AmbulanceRequest{RequestID: e.ID, ReasonCode: PendingReasons[0], Location: next.Location}
			if err := add(m); err != nil {
				return out, err
			}
			request = &e.ID
		case !needed && request != nil:
			m := message(derived(e.ID, AmbulanceWithdrawn), AmbulanceWithdrawn)
			m.Withdrawal = &Withdrawal{RequestID: *request}
			if err := add(m); err != nil {
				return out, err
			}
			request = nil
		}
		// Sauti learns the destination only when the patient arrives there. The
		// record lets the facility say when it took over.
		if f, ok := arrivedAt(e, places); ok {
			m := message(derived(e.ID, HandoverRecorded), HandoverRecorded)
			m.Handover = &Handover{FacilityID: f, Severity: next.Severity, Category: next.Category, AgeBand: next.AgeBand}
			if err := add(m); err != nil {
				return out, err
			}
		}
	}
	return out, unsent
}

func flagOf(e incident.Event) string {
	var fact struct {
		Flag string `json:"flag"`
	}
	_ = json.Unmarshal(e.Payload, &fact) // Apply has checked it
	return fact.Flag
}

// arrivedAt is the facility of an arrival, if the gazetteer has it.
func arrivedAt(e incident.Event, places location.File) (string, bool) {
	if e.Type != incident.EvAtFacility {
		return "", false
	}
	var fact struct {
		Facility string `json:"facility"`
	}
	_ = json.Unmarshal(e.Payload, &fact)
	return fact.Facility, slices.ContainsFunc(places.Facilities, func(f location.Facility) bool { return f.ID == fact.Facility })
}

// derived makes a second message ID from an event, always the same one.
func derived(event uuid.UUID, typ Type) uuid.UUID {
	sum := sha256.Sum256(append(event[:], typ...))
	id := uuid.UUID(sum[:16])
	id[6], id[8] = id[6]&0x0f|0x80, id[8]&0x3f|0x80 // version 8 of RFC 9562
	return id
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
