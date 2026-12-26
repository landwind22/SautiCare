package emslink

import (
	"regexp"
	"slices"
)

// Scope is what one partner may see: some message types and, for handover
// records, only those addressed to the facilities that it serves.
type Scope struct {
	Types      []Type
	Facilities []string
}

// sees reports whether m is for this partner. An erasure is judged by the
// incident that it is about, not here.
func (s Scope) sees(m Message) bool {
	facility := ""
	switch {
	case m.Handover != nil:
		facility = m.Handover.FacilityID
	case m.NoHandover != nil:
		facility = m.NoHandover.FacilityID
	default:
		return slices.Contains(s.Types, m.Type)
	}
	return slices.Contains(s.Types, m.Type) && slices.Contains(s.Facilities, facility)
}

// Partner is one system on the other side. It reads what is in its scope and
// sends only the listed types. Each system has an ID of its own.
type Partner struct {
	ID    string
	Reads Scope
	Sends []Type
	// Identifier is the agreed form of its incident numbers and call signs. No
	// check can tell a person's name from a code; the agreed form keeps it out.
	Identifier *regexp.Regexp
}

// Check applies what was agreed with this partner alone.
func (p Partner) Check(m Message) error {
	var number, unit string
	if m.Acknowledgement != nil {
		number = m.Acknowledgement.PartnerIncidentID
	}
	if m.Ambulance != nil {
		unit = m.Ambulance.Unit
	}
	for _, f := range [][2]string{{"acknowledgement.partner_incident_id", number}, {"ambulance.unit", unit}} {
		if f[1] != "" && (p.Identifier == nil || !p.Identifier.MatchString(f[1])) {
			return invalid("%s does not have the agreed form", f[0])
		}
	}
	return nil
}

// draftIdentifier stands in until 912 gives the form of its own numbers: up to
// two groups of capitals and then a digit, as in KLA-2027-0101-000123.
var draftIdentifier = regexp.MustCompile(`^([A-Z]{1,10}[-./]?){0,2}[0-9][0-9A-Z./-]*$`)

// EMS912 is the 912 call and dispatch centre's part of the contract.
func EMS912() Partner {
	return Partner{ID: "ems-912",
		Reads: Scope{Types: []Type{IncidentCreated, IncidentUpdated, AmbulanceRequested, AmbulanceWithdrawn, ErasureRequested}},
		Sends: []Type{IncidentAcknowledged, AmbulanceReported}, Identifier: draftIdentifier}
}

// Facility is the contract for a system that serves the listed facilities. It
// sees and confirms only their handovers.
func Facility(id string, facilities ...string) Partner {
	return Partner{ID: id, Reads: Scope{Types: []Type{HandoverRecorded, HandoverWithdrawn, ErasureRequested}, Facilities: facilities}, Sends: []Type{HandoverConfirmed}}
}
