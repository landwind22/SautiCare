// Package respond is the responder's own menu (Build Prompt §10.4, §10.5):
// on Sauti's one USSD code (pull; USSD push is disabled, O2) and, from Task
// 10, by voice. A registered responder, recognised by the keyed hash of their
// number, answers their most recent alert (1 Accept, 2 Decline — with
// decision 6's closed list of reasons once the amendment allows it), switches
// availability on for 8 hours or off, or reports an emergency like anyone
// else (4, ErrReport). Every answer goes through the dispatch functions of
// the operational store, so a USSD accept races a voice accept safely: the
// first acceptance per role wins.
package respond

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/config"
	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/field"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/responder"
)

// Store is the operational store as the responder menu sees it (op_intake,
// op_ivr): only the caller's own responder record, alert and availability.
type Store interface {
	ResponderByPhone(ctx context.Context, macs []crypto.MAC) (uuid.UUID, bool, error)
	MenuAlert(ctx context.Context, sessionKey []byte, responderID uuid.UUID) (dispatch.ResponderAlert, bool, error)
	Duty(ctx context.Context, responderID uuid.UUID) (responder.Duty, error)
	SetAvailability(ctx context.Context, responderID uuid.UUID, on bool, source string) (responder.Period, error)
	AcceptAlert(ctx context.Context, alert, responderID uuid.UUID) (dispatch.AcceptOutcome, error)
	DeclineAlert(ctx context.Context, alert, responderID uuid.UUID, reason string) (string, error)
	// FieldStatuses returns what was recorded by the incident's version upTo.
	FieldStatuses(ctx context.Context, incidentID, responderID uuid.UUID, upTo int64) ([]field.Status, error)
	RecordFieldStatus(ctx context.Context, incidentID, responderID uuid.UUID, status field.Status, facility, idem string) (string, error)
	RecordFieldException(ctx context.Context, incidentID, responderID uuid.UUID, kind, idem string) (string, error)
	RecordPendingTool2(ctx context.Context, incidentID, responderID uuid.UUID, code, idem string) (string, error)
	FlagImplausibleArrival(ctx context.Context, incidentID, responderID uuid.UUID, minSeconds int) (bool, error)
	// AmbulanceNeeded is the last word of the responders. SetAmbulanceNeeded
	// reports false for an incident that is over.
	AmbulanceNeeded(ctx context.Context, incidentID uuid.UUID) (bool, error)
	SetAmbulanceNeeded(ctx context.Context, incidentID uuid.UUID, needed bool, idem string) (bool, error)
}

// Keys computes the lookup hashes of a number (crypto.Identifiers).
type Keys interface {
	PhoneLookupMACs(ctx context.Context, p pii.Phone) ([]crypto.MAC, error)
}

// Config wires the service.
type Config struct {
	Store       Store
	Keys        Keys
	Copy        config.Responder
	Tool1       config.Tool1 // category labels
	Gazetteer   location.File
	AskReasons  bool // decision 6 approved (dispatch.mode amended)
	ScreenLimit int  // characters per USSD screen
	// Language of the menu until the registry records each responder's (M5).
	Language string
	// MinPerZone is the inclusive arrival-plausibility bound. Zero skips the
	// SQL flag (never a false flag).
	MinPerZone time.Duration
	// Tool2 is pending codes only. Labels stay PENDING-TOOL2.
	Tool2 config.Tool2
	// AskAmbulance lets a responder who has arrived ask for an ambulance
	// (ems_ambulance_request; ADR-0063).
	AskAmbulance bool
}

// Service runs the responder menu.
type Service struct{ c Config }

// New validates the wiring and that every screen fits the limit in GSM-7.
func New(c Config) (*Service, error) {
	if c.Store == nil || c.Keys == nil || c.ScreenLimit <= 0 {
		return nil, errors.New("respond: a store, keys and a screen limit are required")
	}
	if c.Language == "" {
		c.Language = "en"
	}
	if c.AskAmbulance {
		for _, name := range []string{"ambulance_ask", "ambulance_cancel", "ambulance_asked", "ambulance_cancelled"} {
			if strings.TrimSpace(c.Copy.Text(name, c.Language)) == "" {
				return nil, fmt.Errorf("respond: ems_ambulance_request needs the menu text %s", name)
			}
		}
	}
	s := &Service{c: c}
	return s, s.checkScreens()
}

// eat is Uganda's time (UTC+3): times on screens are local.
var eat = time.FixedZone("EAT", 3*60*60)

type state int

const (
	atTop state = iota
	atReasons
	atAvailability
	atField
	atTool2
)

// ErrReport is Menu's answer when the responder chose to report an
// emergency: the session goes to Tool 1 from here on.
var ErrReport = errors.New("respond: the responder is reporting an emergency")

// Recognise finds the registered responder calling from phone. A withheld
// number is nobody's.
func (s *Service) Recognise(ctx context.Context, phone pii.Phone) (uuid.UUID, bool, error) {
	if phone.IsZero() {
		return uuid.UUID{}, false, nil
	}
	macs, err := s.c.Keys.PhoneLookupMACs(ctx, phone)
	if err != nil {
		return uuid.UUID{}, false, err
	}
	return s.c.Store.ResponderByPhone(ctx, macs)
}

// Menu answers one callback of the responder id. USSD is stateless: the
// screen is recomputed from the accumulated text, an invalid choice
// re-prompting in place. A network may send a callback again, and another
// session may answer meanwhile, so the menu goes by what the responder had
// recorded at this session's first screen: a key press means what the screen
// said, is written once, and gets the same answer each time. What others do is
// live: once a coordinator closes the incident, the key writes nothing.
func (s *Service) Menu(ctx context.Context, id uuid.UUID, r intake.USSDRequest) (intake.Screen, error) {
	keys := tokens(r.Text)
	if len(keys) > 0 && keys[0] == "4" { // needs no alert: a report does not wait for that read
		return intake.Screen{}, ErrReport
	}
	lang := s.c.Language
	end := func(name string, v map[string]string) (intake.Screen, error) {
		return intake.Screen{Text: s.fill(s.c.Copy.Text(name, lang), v), End: true}, nil
	}
	// The session's alert, pinned at its first screen: a newer alert cannot
	// redirect an answer already under way.
	alert, hasAlert, err := s.c.Store.MenuAlert(ctx, sessionKey(r), id)
	if err != nil {
		return intake.Screen{}, err
	}
	// A lapsed alert whose role is still open is offered as pending: the store
	// counts a late acceptance (F-26; audit R-6 leaves the policy to the PI).
	pending := hasAlert && (alert.Outcome == dispatch.OutcomePending || alert.Actionable)
	assigned := hasAlert && alert.Assigned
	var recorded []field.Status
	if assigned {
		recorded, err = s.c.Store.FieldStatuses(ctx, alert.IncidentID, id, alert.SeenVersion)
		if err != nil {
			return intake.Screen{}, err
		}
	}
	at, invalid := atTop, false
	for _, in := range keys {
		invalid = false
		switch at {
		case atTop:
			switch {
			case in == "1" && (pending || alert.AcceptedInSession):
				return s.accept(ctx, id, alert)
			case in == "2" && pending && !s.c.AskReasons:
				return s.decline(ctx, id, alert, "")
			case in == "2" && pending:
				at = atReasons
			case in == "2" && hasAlert && !alert.Assigned && !pending:
				// The pinned alert is no longer pending: a retried decline,
				// or one that reached a closed alert. op.decline_alert
				// answers the stored outcome without writing, so the retry
				// gets the first answer (an open assignment is shown again
				// instead, below).
				return s.decline(ctx, id, alert, "")
			case assigned && in == "1":
				at = atField
			case in == "3":
				at = atAvailability
			case in == "4":
				return intake.Screen{}, ErrReport
			default:
				invalid = true
			}
		case atField:
			switch in {
			case "1":
				return s.recordNext(ctx, id, alert, recorded, idemKey(r, "status"))
			case "2":
				return s.recordException(ctx, id, alert, "cannot_find", idemKey(r, "cannot_find"))
			case "3":
				return s.recordException(ctx, id, alert, "withdrew_unsafe", idemKey(r, "withdrew_unsafe"))
			case "4":
				if !slices.Contains(recorded, field.Arrived) {
					return end("field_order", nil)
				}
				at = atTool2
			case "5", "6":
				// Two keys and no switch: a network that sends the same
				// answer twice must not take back what was just asked for.
				if !s.mayAsk(alert) {
					invalid = true
					break
				}
				if !slices.Contains(recorded, field.Arrived) {
					return end("field_order", nil)
				}
				name := map[bool]string{true: "ambulance_asked", false: "ambulance_cancelled"}[in == "5"]
				ok, err := s.c.Store.SetAmbulanceNeeded(ctx, alert.IncidentID, in == "5", idemKey(r, name))
				if err != nil {
					return intake.Screen{}, err
				}
				if !ok {
					name = "field_closed"
				}
				return end(name, nil)
			default:
				invalid = true
			}
		case atReasons:
			reasons := s.c.Copy.DeclineReasons[string(alert.Role)]
			if k, err := strconv.Atoi(in); err == nil && k >= 1 && k <= len(reasons) {
				return s.decline(ctx, id, alert, reasons[k-1].Code)
			}
			invalid = true
		case atAvailability:
			switch in {
			case "1":
				p, err := s.c.Store.SetAvailability(ctx, id, true, "ussd")
				if err != nil {
					return intake.Screen{}, err
				}
				text := s.dutyLine(responder.Duty{On: true, Until: p.Until}, lang)
				// They are on duty now, whether or not this read succeeds.
				if d, err := s.c.Store.Duty(ctx, id); err == nil && d.Paused {
					text += "\n" + s.dutyLine(d, lang)
				}
				return intake.Screen{Text: text, End: true}, nil
			case "2":
				if _, err := s.c.Store.SetAvailability(ctx, id, false, "ussd"); err != nil {
					return intake.Screen{}, err
				}
				return end("switched_off", nil)
			default:
				invalid = true
			}
		case atTool2:
			codes := s.tool2Codes()
			if k, err := strconv.Atoi(in); err == nil && k >= 1 && k <= len(codes) {
				if _, err := s.c.Store.RecordPendingTool2(ctx, alert.IncidentID, id, codes[k-1], idemKey(r, "tool2:"+codes[k-1])); err != nil {
					return intake.Screen{}, err
				}
				return end("tool2_saved", nil)
			}
			invalid = true
		}
	}
	switch at {
	case atReasons:
		return intake.Screen{Text: s.reasonsScreen(alert.Role, invalid, lang)}, nil
	case atAvailability:
		d, err := s.c.Store.Duty(ctx, id)
		if err != nil {
			return intake.Screen{}, err
		}
		return intake.Screen{Text: s.availabilityScreen(d, invalid, lang)}, nil
	case atField:
		offer := ""
		if s.mayAsk(alert) {
			asked, err := s.c.Store.AmbulanceNeeded(ctx, alert.IncidentID)
			if err != nil {
				return intake.Screen{}, err
			}
			offer = map[bool]string{false: "\n5 " + s.c.Copy.Text("ambulance_ask", lang), true: "\n6 " + s.c.Copy.Text("ambulance_cancel", lang)}[asked]
		}
		return intake.Screen{Text: s.fieldScreen(alert, recorded, offer, invalid, lang)}, nil
	case atTool2:
		return intake.Screen{Text: s.tool2Screen(invalid, lang)}, nil
	}
	duty := ""
	if !pending && !assigned && !invalid {
		// Without the line the menu still works, so a failed read is no error.
		if d, err := s.c.Store.Duty(ctx, id); err == nil {
			duty = s.dutyLine(d, lang)
		}
	}
	return intake.Screen{Text: s.topScreen(alert, pending, assigned, recorded, duty, invalid, lang)}, nil
}

// mayAsk reports whether the responder may ask for an ambulance. 912 hears only
// of some severities, and a request about another would go nowhere.
func (s *Service) mayAsk(a dispatch.ResponderAlert) bool {
	return s.c.AskAmbulance && slices.Contains(incident.SharedWith912, a.Facts.Severity)
}

// sessionKey identifies a USSD session (provider and its session ID) without
// storing the provider's identifier.
func sessionKey(r intake.USSDRequest) []byte {
	h := sha256.Sum256([]byte(r.Provider + "\x00" + r.SessionID))
	return h[:]
}

// idemKey is the idempotency key of what this session records: a repeated
// callback has the same key, and the responder's next session another one.
func idemKey(r intake.USSDRequest, what string) string {
	return fmt.Sprintf("ussd:%x:%s", sessionKey(r), what)
}

func tokens(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(text, "*")
}

func (s *Service) accept(ctx context.Context, id uuid.UUID, a dispatch.ResponderAlert) (intake.Screen, error) {
	// The callback that accepted may come again after the responder's own last
	// status has released them. The store would then say that the alert is closed.
	out := dispatch.AcceptOutcome{Result: dispatch.Accepted}
	if !a.AcceptedInSession || !a.Assigned {
		var err error
		if out, err = s.c.Store.AcceptAlert(ctx, a.AlertID, id); err != nil {
			return intake.Screen{}, err
		}
	}
	name := map[dispatch.AcceptResult]string{dispatch.Accepted: "accepted", dispatch.AlreadyTaken: "already_taken",
		dispatch.AlreadyAssigned: "already_assigned", dispatch.AlreadyDeclined: "declined", dispatch.Ineligible: "alerts_paused"}[out.Result]
	if name == "" {
		name = "no_longer_needed"
	}
	v := s.values(a.Facts, s.c.Language)
	return intake.Screen{Text: s.fill(s.c.Copy.Text(name, s.c.Language), v), End: true}, nil
}

func (s *Service) decline(ctx context.Context, id uuid.UUID, a dispatch.ResponderAlert, reason string) (intake.Screen, error) {
	out, err := s.c.Store.DeclineAlert(ctx, a.AlertID, id, reason)
	if err != nil {
		return intake.Screen{}, err
	}
	name := "declined"
	// A decline of a lapsed alert writes nothing (it already counts as no
	// response). While its role is open the responder still hears their
	// answer, not "no longer needed": someone is still being looked for.
	if out != dispatch.OutcomeDeclined && (!a.Actionable || out != dispatch.OutcomeNoResponse) {
		name = "no_longer_needed"
	}
	return intake.Screen{Text: s.fill(s.c.Copy.Text(name, s.c.Language), s.values(a.Facts, s.c.Language)), End: true}, nil
}

// values are what a screen may show about the alert.
func (s *Service) values(f dispatch.MessageFacts, lang string) map[string]string {
	// Every placeholder is filled: an unknown ward or a free-text landmark
	// (never shown) renders empty.
	v := map[string]string{"ref": f.Reference.Spoken(), "colour": strings.ToUpper(string(f.Severity)), "category": f.Category,
		"ward": "", "landmark": ""}
	for _, o := range s.c.Tool1.Category.Options {
		if o.Value == f.Category {
			v["category"] = text(o.Label, lang)
		}
	}
	if w, ok := s.c.Gazetteer.Ward(f.Ward); ok {
		v["ward"] = names(w.Name, lang)
	}
	for _, l := range s.c.Gazetteer.Landmarks {
		if l.ID == f.Landmark {
			v["landmark"] = names(l.Name, lang)
		}
	}
	return v
}

func text(t config.Text, lang string) string {
	if t[lang] != "" {
		return t[lang]
	}
	return t["en"]
}

func names(n location.Names, lang string) string {
	if lang == "lg" && n.LG != "" {
		return n.LG
	}
	return n.EN
}

func (s *Service) fill(t string, v map[string]string) string {
	t = config.DropEmpty(t, func(key string) string { return v[key] })
	for k, val := range v {
		t = strings.ReplaceAll(t, "{"+k+"}", val)
	}
	return t
}

// dutyLine says whether alerts reach the responder: until when, not at all
// because a check has lapsed, or off duty.
func (s *Service) dutyLine(d responder.Duty, lang string) string {
	switch {
	case !d.On:
		return s.c.Copy.Text("switched_off", lang)
	case d.Paused:
		return s.c.Copy.Text("alerts_paused", lang)
	}
	return s.fill(s.c.Copy.Text("available_until", lang), map[string]string{"until": d.Until.In(eat).Format("15:04")})
}

func (s *Service) topScreen(a dispatch.ResponderAlert, pending, assigned bool, recorded []field.Status, duty string, invalid bool, lang string) string {
	var b strings.Builder
	if invalid {
		b.WriteString(s.c.Copy.Text("invalid", lang) + "\n")
	}
	switch {
	case pending:
		b.WriteString(s.fill(s.c.Copy.Text("alert", lang), s.values(a.Facts, lang)))
		fmt.Fprintf(&b, "\n1 %s\n2 %s", s.c.Copy.Text("accept", lang), s.c.Copy.Text("decline", lang))
	case assigned: // where to go, again (an accept by voice, or an earlier session)
		b.WriteString(s.fill(s.c.Copy.Text("assigned", lang), s.values(a.Facts, lang)))
		if !a.AcceptedInSession { // there "1" is the acceptance, and never the field menu
			fmt.Fprintf(&b, "\n1 %s", s.c.Copy.Text("field", lang))
		}
	default:
		b.WriteString(s.c.Copy.Text("no_alert", lang))
		if duty != "" {
			b.WriteString("\n" + duty)
		}
	}
	fmt.Fprintf(&b, "\n3 %s\n4 %s", s.c.Copy.Text("availability", lang), s.c.Copy.Text("report", lang))
	return b.String()
}

func (s *Service) fieldScreen(a dispatch.ResponderAlert, recorded []field.Status, offer string, invalid bool, lang string) string {
	head := s.c.Copy.Text("field", lang)
	if invalid {
		head = s.c.Copy.Text("invalid", lang)
	}
	var b strings.Builder
	b.WriteString(head)
	if next := field.Next(string(a.Role), recorded); next != "" {
		fmt.Fprintf(&b, "\n1 %s", s.c.Copy.Text(fieldMenuKey(next), lang))
	}
	fmt.Fprintf(&b, "\n2 %s\n3 %s", s.c.Copy.Text("cannot_find", lang), s.c.Copy.Text("withdrew", lang))
	if slices.Contains(recorded, field.Arrived) {
		fmt.Fprintf(&b, "\n4 %s", s.c.Copy.Text("tool2", lang))
		b.WriteString(offer)
	}
	return b.String()
}

func fieldMenuKey(st field.Status) string {
	switch st {
	case field.Departed:
		return "field_departed"
	case field.AtFacility:
		return "field_facility"
	default:
		return "field_arrived"
	}
}

func (s *Service) tool2Codes() []string {
	var codes []string
	for _, o := range s.c.Tool2.Outcomes {
		codes = append(codes, o.Code)
	}
	for _, o := range s.c.Tool2.Actions {
		codes = append(codes, o.Code)
	}
	if len(codes) == 0 {
		for _, c := range field.PendingTool2() {
			codes = append(codes, c.Code)
		}
	}
	return codes
}

func (s *Service) tool2Screen(invalid bool, lang string) string {
	head := s.c.Tool2.Prompt[lang]
	if head == "" {
		head = s.c.Tool2.Prompt["en"]
	}
	if head == "" {
		head = s.c.Copy.Text("tool2", lang)
	}
	if invalid {
		head = s.c.Copy.Text("invalid", lang)
	}
	var b strings.Builder
	b.WriteString(head)
	opts := append(append([]config.Tool2Option{}, s.c.Tool2.Outcomes...), s.c.Tool2.Actions...)
	if len(opts) == 0 {
		for _, c := range field.PendingTool2() {
			opts = append(opts, config.Tool2Option{Code: c.Code, Label: config.Text{"en": c.Label, "lg": "PENDING-TRANSLATION"}})
		}
	}
	for i, o := range opts {
		fmt.Fprintf(&b, "\n%d %s", i+1, text(o.Label, lang))
	}
	return b.String()
}

func (s *Service) recordNext(ctx context.Context, id uuid.UUID, a dispatch.ResponderAlert, recorded []field.Status, idem string) (intake.Screen, error) {
	next := field.Next(string(a.Role), recorded)
	if next == "" {
		return intake.Screen{Text: s.c.Copy.Text("field_closed", s.c.Language), End: true}, nil
	}
	facility := ""
	if next == field.AtFacility {
		facility = "unspecified"
	}
	if _, err := s.c.Store.RecordFieldStatus(ctx, a.IncidentID, id, next, facility, idem); err != nil {
		if strings.Contains(err.Error(), "requires") || strings.Contains(err.Error(), "arrival only") {
			return intake.Screen{Text: s.c.Copy.Text("field_order", s.c.Language), End: true}, nil
		}
		return intake.Screen{}, err
	}
	if next == field.Arrived && s.c.MinPerZone > 0 {
		sec := int(s.c.MinPerZone / time.Second)
		if sec < 1 {
			sec = 1
		}
		if _, err := s.c.Store.FlagImplausibleArrival(ctx, a.IncidentID, id, sec); err != nil {
			return intake.Screen{}, err
		}
	}
	return intake.Screen{Text: s.c.Copy.Text("field_saved", s.c.Language), End: true}, nil
}

func (s *Service) recordException(ctx context.Context, id uuid.UUID, a dispatch.ResponderAlert, kind, idem string) (intake.Screen, error) {
	if _, err := s.c.Store.RecordFieldException(ctx, a.IncidentID, id, kind, idem); err != nil {
		return intake.Screen{}, err
	}
	return intake.Screen{Text: s.c.Copy.Text("field_saved", s.c.Language), End: true}, nil
}

func (s *Service) reasonsScreen(role responder.Role, invalid bool, lang string) string {
	head := s.c.Copy.Text("decline_why", lang)
	if invalid {
		head = s.c.Copy.Text("invalid", lang)
	}
	var b strings.Builder
	b.WriteString(head)
	for i, r := range s.c.Copy.DeclineReasons[string(role)] {
		fmt.Fprintf(&b, "\n%d %s", i+1, text(r.Label, lang))
	}
	return b.String()
}

func (s *Service) availabilityScreen(d responder.Duty, invalid bool, lang string) string {
	head := s.dutyLine(d, lang)
	if invalid {
		head = s.c.Copy.Text("invalid", lang)
	}
	return fmt.Sprintf("%s\n1 %s\n2 %s", head, s.c.Copy.Text("switch_on", lang), s.c.Copy.Text("switch_off", lang))
}

// checkScreens renders every screen with the longest values in every
// language and refuses one that leaves GSM-7 or exceeds the limit.
func (s *Service) checkScreens() error {
	long := func(xs []string) string {
		out := ""
		for _, x := range xs {
			if len(x) > len(out) {
				out = x
			}
		}
		return out
	}
	late := time.Date(2026, 1, 1, 20, 59, 0, 0, time.UTC)
	duties := map[string]responder.Duty{"off": {}, "on": {On: true, Until: late}, "paused": {On: true, Until: late, Paused: true}}
	var problems []string
	for _, lang := range s.c.Copy.Languages {
		var cats, wards, marks []string
		for _, o := range s.c.Tool1.Category.Options {
			cats = append(cats, text(o.Label, lang))
		}
		for _, w := range s.c.Gazetteer.Wards {
			wards = append(wards, names(w.Name, lang))
		}
		for _, l := range s.c.Gazetteer.Landmarks {
			marks = append(marks, names(l.Name, lang))
		}
		v := map[string]string{"ref": "123 456 7890", "colour": "YELLOW", "category": long(cats), "ward": long(wards),
			"landmark": long(marks), "until": "23:59"}
		screens := map[string]string{}
		for _, invalid := range []bool{false, true} {
			for _, kind := range []string{"none", "alert", "assigned"} {
				rec := []field.Status{}
				if kind == "assigned" {
					rec = []field.Status{field.Arrived}
				}
				alert := dispatch.ResponderAlert{Role: responder.RoleTransporter}
				t := s.topScreen(alert, kind == "alert", kind == "assigned", rec, "", invalid, lang)
				if kind != "none" {
					t = strings.Replace(t, s.fill(s.c.Copy.Text(kind, lang), s.values(dispatch.MessageFacts{}, lang)),
						s.fill(s.c.Copy.Text(kind, lang), v), 1)
				}
				screens[fmt.Sprintf("top/%s/%v", kind, invalid)] = t
			}
			for _, offer := range []string{"", "ambulance_ask", "ambulance_cancel"} {
				t := ""
				if offer != "" && s.c.AskAmbulance {
					t = "\n5 " + s.c.Copy.Text(offer, lang)
				}
				screens[fmt.Sprintf("field/%s/%v", offer, invalid)] = s.fieldScreen(dispatch.ResponderAlert{Role: responder.RoleTransporter}, []field.Status{field.Arrived}, t, invalid, lang)
			}
			screens[fmt.Sprintf("tool2/%v", invalid)] = s.tool2Screen(invalid, lang)
			for _, role := range responder.Roles() {
				screens[fmt.Sprintf("reasons/%s/%v", role, invalid)] = s.reasonsScreen(role, invalid, lang)
			}
			for name, d := range duties {
				screens[fmt.Sprintf("availability/%s/%v", name, invalid)] = s.availabilityScreen(d, invalid, lang)
			}
		}
		for name, d := range duties {
			screens["top/duty "+name] = s.topScreen(dispatch.ResponderAlert{}, false, false, nil, s.dutyLine(d, lang), false, lang)
		}
		screens["end/on, paused"] = s.dutyLine(duties["on"], lang) + "\n" + s.dutyLine(duties["paused"], lang)
		for name := range s.c.Copy.Menu {
			screens["end/"+name] = s.fill(s.c.Copy.Text(name, lang), v)
		}
		for _, name := range slices.Sorted(mapKeys(screens)) {
			t := screens[name]
			if len(t) > s.c.ScreenLimit || !config.IsGSM7(t) {
				problems = append(problems, fmt.Sprintf("%s/%s (%d characters)", name, lang, len(t)))
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("respond: screens over %d characters or outside GSM-7: %s", s.c.ScreenLimit, strings.Join(problems, ", "))
	}
	return nil
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
