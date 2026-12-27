// Package emslink holds the messages that Sauti proposes to exchange with the
// 912 call and dispatch centre and with a health facility's module, and the
// rules they obey (ADR-0062). Sauti requests an ambulance; 912 decides.
//
// The contract is api/ems/v1/openapi.yaml. It is a draft: neither the Ministry
// of Health nor 912 has agreed to it, and cmd/ems-link refuses production.
package emslink

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/pii"
)

// SchemaVersion is the contract version that every message names.
const SchemaVersion = "1.0-draft.3"

// Type names a message. The direction of each is fixed by the contract.
type Type string

// Sauti sends the first group. 912 or a facility sends the second.
const (
	IncidentCreated    Type = "incident.created"
	IncidentUpdated    Type = "incident.updated"
	AmbulanceRequested Type = "ambulance.requested"
	AmbulanceWithdrawn Type = "ambulance.request_withdrawn"
	ErasureRequested   Type = "incident.erasure_requested"
	HandoverRecorded   Type = "handover.record"
	HandoverWithdrawn  Type = "handover.withdrawn"

	IncidentAcknowledged Type = "incident.acknowledged"
	AmbulanceReported    Type = "ambulance.status"
	HandoverConfirmed    Type = "handover.confirmed"
)

// ErrInvalid reports a message that breaks the contract. Its text names the
// field and never repeats the value, which could be personal data.
var ErrInvalid = errors.New("emslink: invalid message")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

// Message is the envelope. Exactly one body is present, the one its type names.
// The bodies use omitzero: omitempty would also drop a body that is present and empty.
type Message struct {
	// ID stays the same when a message is sent again.
	ID            uuid.UUID          `json:"message_id"`
	SchemaVersion string             `json:"schema_version"`
	Type          Type               `json:"type"`
	Reference     incident.Reference `json:"reference"`
	// OccurredAt is set by the sender's server, never typed in.
	OccurredAt time.Time `json:"occurred_at"`

	Incident         *Incident         `json:"incident,omitzero"`
	AmbulanceRequest *AmbulanceRequest `json:"ambulance_request,omitzero"`
	Withdrawal       *Withdrawal       `json:"withdrawal,omitzero"`
	Erasure          *Erasure          `json:"erasure,omitzero"`
	Handover         *Handover         `json:"handover,omitzero"`
	NoHandover       *NoHandover       `json:"handover_withdrawal,omitzero"`
	Acknowledgement  *Acknowledgement  `json:"acknowledgement,omitzero"`
	Ambulance        *Ambulance        `json:"ambulance,omitzero"`
	Confirmation     *Confirmation     `json:"confirmation,omitzero"`
}

// Incident is the whole shared record each time, so a later message repairs a lost one.
type Incident struct {
	// Revision rises with every change. A receiver ignores a lower one.
	Revision          int64               `json:"revision"`
	Status            incident.State      `json:"status"`
	Severity          incident.Severity   `json:"severity"`
	Category          string              `json:"category"`
	AgeBand           string              `json:"age_band"`
	Location          Location            `json:"location"`
	Times             Times               `json:"times"`
	RespondersArrived []string            `json:"responders_arrived"`
	MergedInto        *incident.Reference `json:"merged_into,omitzero"`
}

// Location names public places only. It never holds the words a caller typed.
type Location struct {
	Quality  string    `json:"quality"`
	Ward     Place     `json:"ward"`
	Landmark *Landmark `json:"landmark,omitzero"`
	Zone     *Zone     `json:"zone,omitzero"`
}

// Place is a gazetteer entry.
type Place struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Landmark is a public place with its own position, not the patient's.
type Landmark struct {
	ID   string  `json:"id"`
	Name string  `json:"name"`
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}

// Zone is a cell of the 500 m grid.
type Zone struct {
	Grid string `json:"grid"`
	Col  int    `json:"col"`
	Row  int    `json:"row"`
}

// GridName identifies the grid that Zone counts in (ADR-0020).
const GridName = "utm36n-500m"

// Times are T1 to T7 as the database set them.
type Times struct {
	T1 *time.Time `json:"t1,omitzero"`
	T2 *time.Time `json:"t2,omitzero"`
	T3 *time.Time `json:"t3,omitzero"`
	T4 *time.Time `json:"t4,omitzero"`
	T5 *time.Time `json:"t5,omitzero"`
	T6 *time.Time `json:"t6,omitzero"`
	T7 *time.Time `json:"t7,omitzero"`
}

// AmbulanceRequest asks 912 for an ambulance. 912 decides.
type AmbulanceRequest struct {
	RequestID  uuid.UUID `json:"request_id"`
	ReasonCode string    `json:"reason_code"`
	Location   Location  `json:"location"`
}

// Withdrawal takes back a request that is no longer needed.
type Withdrawal struct {
	RequestID uuid.UUID `json:"request_id"`
}

// Erasure asks the receiver to delete what it holds from Sauti about an incident.
type Erasure struct {
	Reason string `json:"reason"`
}

// Handover is the pre-arrival record for the facility that expects the patient.
type Handover struct {
	FacilityID string            `json:"facility_id"`
	Severity   incident.Severity `json:"severity"`
	Category   string            `json:"category"`
	AgeBand    string            `json:"age_band"`
}

// NoHandover tells a facility that the patient of an earlier record is not
// coming to it.
type NoHandover struct {
	FacilityID string `json:"facility_id"`
}

// Acknowledgement says that a person at the 912 desk has seen the incident.
type Acknowledgement struct {
	PartnerIncidentID string `json:"partner_incident_id,omitempty"`
}

// Ambulance is 912's answer to a request, or one unit's status.
type Ambulance struct {
	Status            string     `json:"status"`
	RequestID         *uuid.UUID `json:"request_id,omitzero"`
	Unit              string     `json:"unit,omitempty"`
	ExpectedArrivalAt *time.Time `json:"expected_arrival_at,omitzero"`
	// FacilityID is where the unit takes the patient, once that is known.
	FacilityID string `json:"facility_id,omitempty"`
}

// Confirmation says that the facility has taken over the patient.
type Confirmation struct {
	// HandoverID is the message ID of the record that is confirmed. A patient
	// can be announced twice at one facility.
	HandoverID    uuid.UUID `json:"handover_id"`
	FacilityID    string    `json:"facility_id"`
	ReceivingUnit string    `json:"receiving_unit,omitempty"`
}

// The closed code lists. The contract repeats them, and a test compares the two.
var (
	Statuses = []incident.State{
		incident.StateDispatching, incident.StateAssigned, incident.StateOnScene, incident.StateTransporting,
		incident.StateAtFacility, incident.StateClosed, incident.StateMerged,
	}
	Severities        = []incident.Severity{incident.SevRed, incident.SevYellow, incident.SevGreen}
	Categories        = []string{"trauma", "obstetric", "acute_medical", "poisoning", "other"}
	AgeBands          = []string{"newborn", "under_5", "age_5_17", "age_18_59", "age_60_plus", "unknown"}
	Qualities         = []string{incident.QualityLandmark, incident.QualityFuzzy, incident.QualityWard}
	Roles             = []string{"vht", "transporter"}
	AmbulanceStatuses = []string{"accepted", "standby", "dispatched", "on_scene", "at_facility", "declined", "cancelled"}
	ErasureReasons    = []string{"consent_withdrawn", "retention_end"}
	ReceivingUnits    = []string{"emergency", "maternity", "newborn", "paediatrics", "theatre", "intensive_care", "ward", "other"}
	// PendingReasons are placeholders. The clinical team and the Ministry set the real codes.
	PendingReasons = []string{"pending_reason_1", "pending_reason_2"}
)

// codeText is the outer form of every identifier: no spaces, so no sentences.
// It takes every ID that the gazetteer takes.
var codeText = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}$`)

var (
	digits  = regexp.MustCompile(`[0-9]+`)
	numeric = regexp.MustCompile(`[0-9._/-]+`)
	// leadingDate is a year, month and day in front of something else.
	leadingDate = regexp.MustCompile(`^[._/-]*20[0-9]{2}[._/-]?(0[1-9]|1[0-2])[._/-]?(0[1-9]|[12][0-9]|3[01])[._/-]`)
	// national is a Ugandan mobile number without its trunk 0, or a number of a
	// neighbouring country without its plus.
	national = regexp.MustCompile(`^((7[0-9]|3[19])[0-9]{7}|(211|243|250|254|255|257)[0-9]{9})$`)
	// citizenID is the form of a Ugandan national identification number.
	citizenID = regexp.MustCompile(`(?i)C[MF][0-9]{2}[0-9A-Z]{10}`)
)

// phoneLike reports whether s holds a telephone number, also one that is split
// by the separators that a code may have. It tries every row of neighbouring
// digit groups. A leading date is left out first: with it, an ordinary number
// such as 2027-0701-000123 would be refused for most of the year.
func phoneLike(s string) bool {
	for _, part := range numeric.FindAllString(s, -1) {
		part = leadingDate.ReplaceAllString(part, "")
		groups := digits.FindAllString(part, -1)
		for i := range groups {
			row := ""
			for _, g := range groups[i:] {
				row += g
				n := strings.TrimPrefix(row, "00") // the international prefix
				if _, err := pii.ParsePhone(n); err == nil || national.MatchString(n) {
					return true
				}
			}
		}
	}
	return false
}

func checkCode(field, s string) error {
	switch {
	case !codeText.MatchString(s):
		return invalid("%s must be a code of 1 to 64 letters, digits, '.', '_', '/' or '-'", field)
	case phoneLike(s):
		return invalid("%s looks like a phone number; phone numbers are never exchanged", field)
	case citizenID.MatchString(s):
		return invalid("%s looks like a national identification number; those are never exchanged", field)
	}
	return nil
}

// checkName checks a place name from the gazetteer.
func checkName(field, s string) error {
	if s == "" || len(s) > 120 || phoneLike(strings.Join(strings.Fields(s), "-")) {
		return invalid("%s must be a place name of 1 to 120 bytes without a phone number", field)
	}
	return nil
}

func oneOf[T ~string](field string, v T, list []T) error {
	if !slices.Contains(list, v) {
		return invalid("%s is not in the contract's list", field)
	}
	return nil
}

type body interface{ validate(t Type) error }

// bodies pairs each body with its name. A nil pointer stays a nil body.
func (m Message) bodies() map[string]body {
	out := map[string]body{}
	add := func(name string, present bool, b body) {
		if present {
			out[name] = b
		}
	}
	add("incident", m.Incident != nil, m.Incident)
	add("ambulance_request", m.AmbulanceRequest != nil, m.AmbulanceRequest)
	add("withdrawal", m.Withdrawal != nil, m.Withdrawal)
	add("erasure", m.Erasure != nil, m.Erasure)
	add("handover", m.Handover != nil, m.Handover)
	add("handover_withdrawal", m.NoHandover != nil, m.NoHandover)
	add("acknowledgement", m.Acknowledgement != nil, m.Acknowledgement)
	add("ambulance", m.Ambulance != nil, m.Ambulance)
	add("confirmation", m.Confirmation != nil, m.Confirmation)
	return out
}

// BodyOf names the one body that each type carries.
var BodyOf = map[Type]string{
	IncidentCreated: "incident", IncidentUpdated: "incident", AmbulanceRequested: "ambulance_request",
	AmbulanceWithdrawn: "withdrawal", ErasureRequested: "erasure", HandoverRecorded: "handover", HandoverWithdrawn: "handover_withdrawal",
	IncidentAcknowledged: "acknowledgement", AmbulanceReported: "ambulance", HandoverConfirmed: "confirmation",
}

// Validate checks a message against the contract.
func (m Message) Validate() error {
	want, known := BodyOf[m.Type]
	ref, refErr := incident.ParseReference(string(m.Reference))
	switch {
	case !known:
		return invalid("type is not in the contract")
	case m.SchemaVersion != SchemaVersion:
		return invalid("schema_version must be %s", SchemaVersion)
	case m.ID == uuid.Nil():
		return invalid("message_id is required")
	case refErr != nil || ref != m.Reference:
		return invalid("reference must be a Sauti reference: 10 digits with a valid check digit")
	case m.OccurredAt.IsZero():
		return invalid("occurred_at is required")
	}
	found := m.bodies()
	b, ok := found[want]
	if !ok || len(found) != 1 {
		return invalid("%s carries exactly one body, %q", m.Type, want)
	}
	return b.validate(m.Type)
}

func (i *Incident) validate(Type) error {
	errs := []error{
		oneOf("incident.status", i.Status, Statuses), oneOf("incident.severity", i.Severity, Severities),
		oneOf("incident.category", i.Category, Categories), oneOf("incident.age_band", i.AgeBand, AgeBands),
		i.Location.validate("incident.location"),
	}
	for _, r := range i.RespondersArrived {
		errs = append(errs, oneOf("incident.responders_arrived", r, Roles))
	}
	switch {
	case i.Revision < 1:
		errs = append(errs, invalid("incident.revision starts at 1"))
	case i.Times.T1 == nil || i.Times.T2 == nil:
		errs = append(errs, invalid("incident.times needs t1 and t2"))
	case (i.Status == incident.StateMerged) != (i.MergedInto != nil):
		errs = append(errs, invalid("incident.merged_into goes with the status merged, and only with it"))
	}
	if i.MergedInto != nil {
		if ref, err := incident.ParseReference(string(*i.MergedInto)); err != nil || ref != *i.MergedInto {
			errs = append(errs, invalid("incident.merged_into must be a Sauti reference"))
		}
	}
	return errors.Join(errs...)
}

func (l Location) validate(field string) error {
	errs := []error{oneOf(field+".quality", l.Quality, Qualities), checkCode(field+".ward.id", l.Ward.ID), checkName(field+".ward.name", l.Ward.Name)}
	if l.Landmark != nil {
		errs = append(errs, checkCode(field+".landmark.id", l.Landmark.ID), checkName(field+".landmark.name", l.Landmark.Name))
	}
	if l.Zone != nil && l.Zone.Grid != GridName {
		errs = append(errs, invalid("%s.zone.grid must be %s", field, GridName))
	}
	return errors.Join(errs...)
}

func (r *AmbulanceRequest) validate(Type) error {
	if r.RequestID == uuid.Nil() {
		return invalid("ambulance_request.request_id is required")
	}
	return errors.Join(oneOf("ambulance_request.reason_code", r.ReasonCode, PendingReasons),
		r.Location.validate("ambulance_request.location"))
}

func (w *Withdrawal) validate(Type) error {
	if w.RequestID == uuid.Nil() {
		return invalid("withdrawal.request_id is required")
	}
	return nil
}

func (e *Erasure) validate(Type) error { return oneOf("erasure.reason", e.Reason, ErasureReasons) }

func (h *Handover) validate(Type) error {
	return errors.Join(checkCode("handover.facility_id", h.FacilityID), oneOf("handover.severity", h.Severity, Severities),
		oneOf("handover.category", h.Category, Categories), oneOf("handover.age_band", h.AgeBand, AgeBands))
}

func (a *Acknowledgement) validate(Type) error {
	if a.PartnerIncidentID == "" {
		return nil
	}
	return checkCode("acknowledgement.partner_incident_id", a.PartnerIncidentID)
}

func (a *Ambulance) validate(Type) error {
	if err := oneOf("ambulance.status", a.Status, AmbulanceStatuses); err != nil {
		return err
	}
	if a.Status == "accepted" || a.Status == "declined" {
		if a.RequestID == nil || a.Unit != "" || a.FacilityID != "" || a.ExpectedArrivalAt != nil {
			return invalid("ambulance: %s answers a request, so it needs request_id, and it has no unit, facility_id or expected_arrival_at", a.Status)
		}
		return nil
	}
	if err := checkCode("ambulance.unit", a.Unit); err != nil || a.FacilityID == "" {
		return err
	}
	return checkCode("ambulance.facility_id", a.FacilityID)
}

func (n *NoHandover) validate(Type) error {
	return checkCode("handover_withdrawal.facility_id", n.FacilityID)
}

// maxAhead allows for two clocks that differ a little, and maxAge for a link
// that was down for long. An ambulance arrives within maxTravel.
const (
	maxAhead  = 2 * time.Minute
	maxAge    = 30 * 24 * time.Hour
	maxTravel = 24 * time.Hour
)

// CheckClock refuses a time that cannot be right. One status from a wrong clock
// would otherwise count as the newest for ever.
func (m Message) CheckClock(now time.Time) error {
	switch {
	case m.OccurredAt.After(now.Add(maxAhead)):
		return invalid("occurred_at is more than %d minutes ahead of Sauti's clock; check the clock of the sending server", int(maxAhead.Minutes()))
	case m.OccurredAt.Before(now.Add(-maxAge)):
		return invalid("occurred_at is more than %d days ago", int(maxAge.Hours()/24))
	}
	if a := m.Ambulance; a != nil && a.ExpectedArrivalAt != nil &&
		(a.ExpectedArrivalAt.After(now.Add(maxTravel)) || a.ExpectedArrivalAt.Before(now.Add(-maxAge))) {
		return invalid("ambulance.expected_arrival_at is not near the present time")
	}
	return nil
}

// inUTC gives every time in a message the one form that the contract promises.
func (m Message) inUTC() Message {
	m.OccurredAt = m.OccurredAt.UTC()
	if m.Ambulance != nil && m.Ambulance.ExpectedArrivalAt != nil {
		a := *m.Ambulance
		a.ExpectedArrivalAt = utc(a.ExpectedArrivalAt)
		m.Ambulance = &a
	}
	return m
}

func (c *Confirmation) validate(Type) error {
	if c.HandoverID == uuid.Nil() {
		return invalid("confirmation.handover_id is required")
	}
	if err := checkCode("confirmation.facility_id", c.FacilityID); err != nil || c.ReceivingUnit == "" {
		return err
	}
	return oneOf("confirmation.receiving_unit", c.ReceivingUnit, ReceivingUnits)
}

// Encode validates a message and writes it. Nothing leaves Sauti by another way.
func Encode(m Message) ([]byte, error) {
	m = m.inUTC()
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(m)
}

// TypeOf reads only the type of a message, so that permission can be checked
// first. It reports false for a type that the contract does not have.
func TypeOf(data []byte) (Type, bool) {
	var head struct {
		Type Type `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return "", false
	}
	_, known := BodyOf[head.Type]
	return head.Type, known
}

// Decode reads one message. It refuses a field that the contract does not
// name, so a name, a number or a note cannot arrive in one.
func Decode(data []byte) (Message, error) {
	// The decoder would turn a null into an absent field.
	for d := jsontext.NewDecoder(bytes.NewReader(data)); ; {
		tok, err := d.ReadToken()
		if err != nil {
			break // the end, or an error that Unmarshal reports below
		}
		if tok.Kind() == jsontext.KindNull {
			return Message{}, invalid("null is not used; leave the field out")
		}
	}
	var m Message
	if err := json.Unmarshal(data, &m, json.RejectUnknownMembers(true)); err != nil {
		var sem *json.SemanticError
		switch {
		case errors.Is(err, json.ErrUnknownName):
			return Message{}, invalid("it has a field that is not in the contract") // its name could be personal data
		case errors.As(err, &sem) && sem.JSONPointer != "":
			return Message{}, invalid("%s has the wrong type", strings.TrimPrefix(string(sem.JSONPointer), "/"))
		}
		return Message{}, invalid("not one well-formed JSON object")
	}
	m = m.inUTC()
	return m, m.Validate()
}
