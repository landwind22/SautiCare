package emslink

import (
	"crypto/rand"
	"encoding/json/v2"
	"fmt"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
)

// SampleEvents is a synthetic incident for the sandbox and tests: a call from
// the first ward's first landmark that a responder reaches and takes to the
// first facility of places. No person or call is behind it.
func SampleEvents(places location.File, sev incident.Severity, start time.Time) ([]incident.Event, error) {
	if len(places.Wards) == 0 || len(places.Landmarks) == 0 || len(places.Facilities) == 0 {
		return nil, fmt.Errorf("emslink: a sample needs a ward, a landmark and a facility")
	}
	ref, err := incident.NewReference(rand.Reader)
	if err != nil {
		return nil, err
	}
	mark := places.Landmarks[0]
	type fields = map[string]any
	alert, person := uuid.NewV7().String(), uuid.NewV7().String()
	steps := []struct {
		after time.Duration
		typ   incident.EventType
		body  fields
	}{
		{0, incident.EvSessionStarted, fields{"reference": string(ref), "channel": string(incident.ChannelIVR)}},
		{10 * time.Second, incident.EvScreenAnswered, fields{"screen": 2, "field": incident.FieldDanger, "value": "yes"}},
		{20 * time.Second, incident.EvScreenAnswered, fields{"screen": 3, "field": incident.FieldCategory, "value": "obstetric"}},
		{30 * time.Second, incident.EvScreenAnswered, fields{"screen": 4, "field": incident.FieldAgeBand, "value": "age_18_59"}},
		{40 * time.Second, incident.EvScreenAnswered, fields{"screen": 6, "field": incident.FieldWard, "value": mark.WardID}},
		{50 * time.Second, incident.EvScreenAnswered, fields{"screen": 7, "field": incident.FieldLandmark, "value": mark.ID}},
		{51 * time.Second, incident.EvClassified, fields{"severity": string(sev)}},
		{52 * time.Second, incident.EvDispatchReady, fields{"zone": fields{"col": mark.Cell.Col, "row": mark.Cell.Row}, "location_quality": incident.QualityLandmark}},
		{53 * time.Second, incident.EvAlertIssued, fields{"alert": alert, "responder": person, "role": "transporter", "ring": 1, "wave": 1}},
		{2 * time.Minute, incident.EvAccepted, fields{"alert": alert, "responder": person, "role": "transporter"}},
		{9 * time.Minute, incident.EvArrived, fields{"role": "transporter", "responder": person}},
		{15 * time.Minute, incident.EvDeparted, fields{"role": "transporter", "responder": person}},
		{27 * time.Minute, incident.EvAtFacility, fields{"facility": places.Facilities[0].ID, "role": "transporter", "responder": person}},
		{40 * time.Minute, incident.EvClosed, fields{}},
	}
	id := uuid.NewV7()
	out := make([]incident.Event, 0, len(steps))
	for i, s := range steps {
		payload, err := json.Marshal(s.body)
		if err != nil {
			return nil, err
		}
		e := incident.Event{ID: uuid.NewV7(), IncidentID: id, Seq: int64(i + 1), Type: s.typ, RecordedAt: start.Add(s.after).UTC(),
			ActorKind: incident.ActorSystem, Payload: payload}
		if s.typ == incident.EvClassified {
			e.LogicVersion = "synthetic"
		}
		out = append(out, e)
	}
	return out, nil
}
