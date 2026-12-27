package emslink

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
)

// Sample describes a synthetic incident for the sandbox and tests: a call that
// a responder reaches and takes to a facility. No person or call is behind it.
type Sample struct {
	Places   location.File
	Severity incident.Severity
	Category string // the default is obstetric
	Landmark int    // which landmark of Places; a high number starts again
	Start    time.Time
	// Pace is how many times faster than in life the sample runs. The default is 1.
	Pace float64
	// MergeInto makes the call end in another incident, and a coordinator split
	// it off again two minutes later.
	MergeInto uuid.UUID
}

// Events are the sample's history. Events after now lie in the future.
func (s Sample) Events() ([]incident.Event, error) {
	if len(s.Places.Wards) == 0 || len(s.Places.Landmarks) == 0 || len(s.Places.Facilities) == 0 {
		return nil, errors.New("emslink: a sample needs a ward, a landmark and a facility")
	}
	ref, err := incident.NewReference(rand.Reader)
	if err != nil {
		return nil, err
	}
	if s.Category == "" {
		s.Category = "obstetric"
	}
	if s.Pace <= 0 {
		s.Pace = 1
	}
	mark := s.Places.Landmarks[s.Landmark%len(s.Places.Landmarks)]
	type fields = map[string]any
	type step struct {
		after time.Duration
		typ   incident.EventType
		actor string
		body  fields
	}
	alert, person := uuid.NewV7().String(), uuid.NewV7().String()
	const system = incident.ActorSystem
	steps := []step{
		{0, incident.EvSessionStarted, system, fields{"reference": string(ref), "channel": string(incident.ChannelIVR)}},
		{10 * time.Second, incident.EvScreenAnswered, system, fields{"screen": 2, "field": incident.FieldDanger, "value": "yes"}},
		{20 * time.Second, incident.EvScreenAnswered, system, fields{"screen": 3, "field": incident.FieldCategory, "value": s.Category}},
		{30 * time.Second, incident.EvScreenAnswered, system, fields{"screen": 4, "field": incident.FieldAgeBand, "value": "age_18_59"}},
		{40 * time.Second, incident.EvScreenAnswered, system, fields{"screen": 6, "field": incident.FieldWard, "value": mark.WardID}},
		{50 * time.Second, incident.EvScreenAnswered, system, fields{"screen": 7, "field": incident.FieldLandmark, "value": mark.ID}},
		{51 * time.Second, incident.EvClassified, system, fields{"severity": string(s.Severity)}},
		{SampleT2, incident.EvDispatchReady, system, fields{"zone": fields{"col": mark.Cell.Col, "row": mark.Cell.Row}, "location_quality": incident.QualityLandmark}},
	}
	rest := []step{
		{53 * time.Second, incident.EvAlertIssued, system, fields{"alert": alert, "responder": person, "role": "transporter", "ring": 1, "wave": 1}},
		{2 * time.Minute, incident.EvAccepted, system, fields{"alert": alert, "responder": person, "role": "transporter"}},
		{9 * time.Minute, incident.EvArrived, system, fields{"role": "transporter", "responder": person}},
		{SampleAsk, incident.EvFlagged, system, fields{"flag": incident.FlagAmbulanceNeeded}},
		{15 * time.Minute, incident.EvDeparted, system, fields{"role": "transporter", "responder": person}},
		{27 * time.Minute, incident.EvAtFacility, system, fields{"facility": s.Places.Facilities[0].ID, "role": "transporter", "responder": person}},
		{SampleEnd, incident.EvClosed, system, fields{}},
	}
	if s.MergeInto != uuid.Nil() {
		steps = append(steps, step{SampleT2 + 10*time.Second, incident.EvMerged, system, fields{"into": s.MergeInto.String()}},
			step{SampleT2 + 130*time.Second, incident.EvUnmerged, incident.ActorStaff, fields{"from": s.MergeInto.String()}})
		rest = slices.Insert(rest, 4, step{SampleAsk + 2*time.Minute, incident.EvFlagged, system, fields{"flag": incident.FlagAmbulanceNotNeeded}})
		for i := range rest {
			rest[i].after += 3 * time.Minute
		}
	}
	id := uuid.NewV7()
	var out []incident.Event
	for i, st := range slices.Concat(steps, rest) {
		payload, err := json.Marshal(st.body)
		if err != nil {
			return nil, err
		}
		e := incident.Event{ID: uuid.NewV7(), IncidentID: id, Seq: int64(i + 1), Type: st.typ, RecordedAt: s.At(st.after), ActorKind: st.actor, Payload: payload}
		if st.typ == incident.EvClassified {
			e.LogicVersion = "synthetic"
		}
		out = append(out, e)
	}
	return out, nil
}

// The moments of a sample at which it is first shared, at which the responder
// asks for an ambulance, and at which it ends.
const (
	SampleT2  = 52 * time.Second
	SampleAsk = 10 * time.Minute
	SampleEnd = 40 * time.Minute
)

// At is the moment that lies the given time into the sample.
func (s Sample) At(after time.Duration) time.Time {
	if s.Pace <= 0 {
		s.Pace = 1
	}
	return s.Start.Add(time.Duration(float64(after) / s.Pace)).UTC()
}
