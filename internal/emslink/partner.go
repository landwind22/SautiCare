package emslink

import "slices"

// Scope is what one partner may see: some message types and, for handover
// records, only those addressed to the facilities that it serves.
type Scope struct {
	Types      []Type
	Facilities []string
}

// sees reports whether m is for this partner. An erasure is judged by the
// incident that it is about, not here.
func (s Scope) sees(m Message) bool {
	return slices.Contains(s.Types, m.Type) && (m.Handover == nil || slices.Contains(s.Facilities, m.Handover.FacilityID))
}

// Partner is one system on the other side. It reads what is in its scope and
// sends only the listed types. Each system has an ID of its own.
type Partner struct {
	ID    string
	Reads Scope
	Sends []Type
}

// EMS912 is the 912 call and dispatch centre's part of the contract.
func EMS912() Partner {
	return Partner{ID: "ems-912",
		Reads: Scope{Types: []Type{IncidentCreated, IncidentUpdated, AmbulanceRequested, AmbulanceWithdrawn, ErasureRequested}},
		Sends: []Type{IncidentAcknowledged, AmbulanceReported}}
}

// Facility is the contract for a system that serves the listed facilities. It
// sees and confirms only their handovers.
func Facility(id string, facilities ...string) Partner {
	return Partner{ID: id, Reads: Scope{Types: []Type{HandoverRecorded, ErasureRequested}, Facilities: facilities}, Sends: []Type{HandoverConfirmed}}
}
