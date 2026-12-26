package incident

// Flags about the link with the 912 centre (ADR-0063). Each is the code of an
// incident.flagged event, a kind of record that Sauti already keeps and audits.
const (
	FlagDeskCalled     = "ems_desk_called"     // Sauti rang the 912 desk
	FlagDeskSeen       = "ems_desk_seen"       // a person at the desk confirmed
	FlagDeskUnanswered = "ems_desk_unanswered" // nobody confirmed, or there is no number
	// The responder on scene asks for an ambulance, or takes that back. 912 decides.
	FlagAmbulanceNeeded    = "ems_ambulance_needed"
	FlagAmbulanceNotNeeded = "ems_ambulance_not_needed"
)
