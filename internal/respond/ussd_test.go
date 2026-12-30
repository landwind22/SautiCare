package respond

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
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

type fakeStore struct {
	id        uuid.UUID
	known     bool
	alert     dispatch.ResponderAlert
	hasAlert  bool
	alertErr  error
	duty      responder.Duty
	dutyErr   error
	accept    dispatch.AcceptResult
	accepted  []uuid.UUID
	declined  map[uuid.UUID]string
	available []bool
	sessions  [][]byte
	// declineCalls counts DeclineAlert calls, written or not.
	declineCalls int
	recorded     []field.Status
	recordedAt   []int64 // version, of recorded; none for one that the test set
	version      int64
	seen         map[string]int64  // the version at the first screen of each session
	exceptions   map[string]string // kind by idempotency key
	tool2        []string
	needed, over bool
	ambulance    map[string]bool // by idempotency key
}

func (f *fakeStore) AmbulanceNeeded(context.Context, uuid.UUID) (bool, error) { return f.needed, nil }
func (f *fakeStore) SetAmbulanceNeeded(_ context.Context, _ uuid.UUID, needed bool, idem string) (bool, error) {
	if f.over {
		return false, nil
	}
	if _, dup := f.ambulance[idem]; !dup {
		if f.ambulance == nil {
			f.ambulance = map[string]bool{}
		}
		f.ambulance[idem], f.needed = needed, needed
	}
	return true, nil
}

func (f *fakeStore) FieldStatuses(_ context.Context, _, _ uuid.UUID, upTo int64) ([]field.Status, error) {
	var out []field.Status
	for i, st := range f.recorded {
		if i >= len(f.recordedAt) || f.recordedAt[i] <= upTo {
			out = append(out, st)
		}
	}
	return out, nil
}

// RecordFieldStatus is op.record_field_status: a status that is stored writes
// nothing.
func (f *fakeStore) RecordFieldStatus(_ context.Context, _, _ uuid.UUID, status field.Status, _, _ string) (string, error) {
	if !slices.Contains(f.recorded, status) {
		f.version++
		f.recordedAt = append(slices.Grow(f.recordedAt, len(f.recorded)+1)[:len(f.recorded)], f.version)
		f.recorded = append(f.recorded, status)
	}
	return "on_scene", nil
}
func (f *fakeStore) RecordFieldException(_ context.Context, _, _ uuid.UUID, kind, idem string) (string, error) {
	if f.exceptions == nil {
		f.exceptions = map[string]string{}
	}
	f.exceptions[idem] = kind
	return "assigned", nil
}
func (f *fakeStore) RecordPendingTool2(_ context.Context, _, _ uuid.UUID, code, _ string) (string, error) {
	f.tool2 = append(f.tool2, code)
	return "on_scene", nil
}
func (f *fakeStore) FlagImplausibleArrival(context.Context, uuid.UUID, uuid.UUID, int) (bool, error) {
	return false, nil
}

func (f *fakeStore) ResponderByPhone(context.Context, []crypto.MAC) (uuid.UUID, bool, error) {
	return f.id, f.known, nil
}
func (f *fakeStore) MenuAlert(_ context.Context, session []byte, _ uuid.UUID) (dispatch.ResponderAlert, bool, error) {
	f.sessions = append(f.sessions, session)
	if f.seen == nil {
		f.seen = map[string]int64{}
	}
	if _, ok := f.seen[string(session)]; !ok {
		f.seen[string(session)] = f.version
	}
	alert := f.alert
	alert.SeenVersion = f.seen[string(session)]
	return alert, f.hasAlert, f.alertErr
}
func (f *fakeStore) Duty(context.Context, uuid.UUID) (responder.Duty, error) {
	return f.duty, f.dutyErr
}
func (f *fakeStore) SetAvailability(_ context.Context, _ uuid.UUID, on bool, _ string) (responder.Period, error) {
	f.available = append(f.available, on)
	f.duty.On = on
	return responder.Period{From: time.Now(), Until: time.Date(2026, 11, 13, 18, 30, 0, 0, time.UTC)}, nil
}
func (f *fakeStore) AcceptAlert(_ context.Context, a, _ uuid.UUID) (dispatch.AcceptOutcome, error) {
	f.accepted = append(f.accepted, a)
	return dispatch.AcceptOutcome{Result: f.accept}, nil
}

// DeclineAlert is op.decline_alert: an alert no longer pending answers its
// stored outcome and nothing is written.
func (f *fakeStore) DeclineAlert(_ context.Context, a, _ uuid.UUID, reason string) (string, error) {
	f.declineCalls++
	if f.alert.AlertID == a && f.alert.Outcome != dispatch.OutcomePending {
		return f.alert.Outcome, nil
	}
	if f.declined == nil {
		f.declined = map[uuid.UUID]string{}
	}
	f.declined[a] = reason
	return dispatch.OutcomeDeclined, nil
}

type fakeKeys struct{}

func (fakeKeys) PhoneLookupMACs(context.Context, pii.Phone) ([]crypto.MAC, error) {
	return []crypto.MAC{{KeyID: "k", Sum: make([]byte, 32)}}, nil
}

func repoConfig(t testing.TB) (config.Bundle, location.File) {
	t.Helper()
	b, err := config.Load(os.DirFS("../../config"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile("../../config/gated/gazetteer.yaml")
	g, err := location.ParseFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	return b, g
}

func service(t testing.TB, f *fakeStore, askReasons bool) *Service {
	t.Helper()
	b, g := repoConfig(t)
	s, err := New(Config{Store: f, Keys: fakeKeys{}, Copy: b.Responder, Tool1: b.Tool1, Gazetteer: g, AskReasons: askReasons, ScreenLimit: 160,
		MinPerZone: b.Field.MinPerZone(), Tool2: b.Tool2})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func dial(t *testing.T, s *Service, text string) intake.Screen {
	t.Helper()
	return dialIn(t, s, "S", text)
}

func dialIn(t *testing.T, s *Service, session, text string) intake.Screen {
	t.Helper()
	p, _ := pii.ParsePhone("0772000301")
	id, ok, err := s.Recognise(context.Background(), p)
	if err != nil || !ok {
		t.Fatalf("%q: responder not recognised: %v %v", text, ok, err)
	}
	sc, err := s.Menu(context.Background(), id, intake.USSDRequest{Provider: "at", SessionID: session, ServiceCode: "*384*1#", Phone: p, Text: text})
	if err != nil {
		t.Fatalf("%q: %v", text, err)
	}
	if len(sc.Text) > 160 || !config.IsGSM7(sc.Text) {
		t.Fatalf("%q: screen %q exceeds one GSM-7 USSD screen", text, sc.Text)
	}
	return sc
}

func pending(role responder.Role) dispatch.ResponderAlert {
	return dispatch.ResponderAlert{AlertID: uuid.NewV7(), IncidentID: uuid.NewV7(), Role: role, Outcome: dispatch.OutcomePending,
		Facts: dispatch.MessageFacts{Reference: "1234567894", Severity: incident.SevRed, Category: "trauma", Ward: "w01", Landmark: "w01_market"}}
}

// Only a registered number is a responder's; a withheld one is nobody's.
func TestRecogniseOnlyRegisteredNumbers(t *testing.T) {
	p, _ := pii.ParsePhone("0772000301")
	for name, tc := range map[string]struct {
		known bool
		phone pii.Phone
		want  bool
	}{"registered": {true, p, true}, "not registered": {false, p, false}, "withheld": {true, pii.Phone{}, false}} {
		_, ok, err := service(t, &fakeStore{id: uuid.NewV7(), known: tc.known}, false).Recognise(context.Background(), tc.phone)
		if err != nil || ok != tc.want {
			t.Errorf("%s: %v %v, want %v", name, ok, err, tc.want)
		}
	}
}

// A responder can report an emergency from their own menu, whatever it shows
// and after stepping through it; no key below the top does.
func TestResponderCanReportFromTheMenu(t *testing.T) {
	p, _ := pii.ParsePhone("0772000301")
	assigned := pending(responder.RoleVHT)
	assigned.Outcome, assigned.Assigned = dispatch.OutcomeAccepted, true
	for name, f := range map[string]*fakeStore{
		"no alert": {id: uuid.NewV7(), known: true},
		"alert":    {id: uuid.NewV7(), known: true, alert: pending(responder.RoleVHT), hasAlert: true},
		"assigned": {id: uuid.NewV7(), known: true, alert: assigned, hasAlert: true},
	} {
		s := service(t, f, false)
		if sc := dial(t, s, ""); !strings.HasSuffix(sc.Text, "\n4 New emergency") {
			t.Errorf("%s: the menu does not offer a report: %q", name, sc.Text)
		}
		for text, want := range map[string]bool{"4": true, "8*4": true, "3*4": false} {
			_, err := s.Menu(context.Background(), f.id, intake.USSDRequest{Provider: "at", SessionID: "S", Phone: p, Text: text})
			if errors.Is(err, ErrReport) != want {
				t.Errorf("%s, %q: %v, want a report: %v", name, text, err, want)
			}
		}
		if len(f.accepted) != 0 || len(f.declined) != 0 {
			t.Errorf("%s: a report answered the alert", name)
		}
		f.alertErr = errors.New("alerts not read")
		if _, err := s.Menu(context.Background(), f.id, intake.USSDRequest{Provider: "at", SessionID: "S", Phone: p, Text: "4"}); !errors.Is(err, ErrReport) {
			t.Errorf("%s: with the alerts unreadable, a report ends in %v", name, err)
		}
	}
}

// sendsToTheLine reports whether an "accepted" text gives the number to ring
// for the caller, and names no key. The line may have no connection to offer,
// and then 1 would answer the first emergency question.
func sendsToTheLine(text string) bool {
	return strings.Contains(text, "ring 0800-XXX-XXX and listen") && !strings.Contains(text, "press")
}

// The menu shows the pending alert (incident number, colour, category) and
// the choices; "1" accepts and gives where to go; a late accept hears
// "already taken".
func TestAcceptFromTheMenu(t *testing.T) {
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleVHT), hasAlert: true, accept: dispatch.Accepted}
	s := service(t, f, false)
	menu := dial(t, s, "")
	if menu.End || !strings.Contains(menu.Text, "123 456 7894") || !strings.Contains(menu.Text, "RED") ||
		!strings.Contains(menu.Text, "1 Accept") || !strings.Contains(menu.Text, "2 Decline") || !strings.Contains(menu.Text, "3 Availability") {
		t.Fatalf("menu %q", menu.Text)
	}
	_, g := repoConfig(t)
	w, _ := g.Ward("w01")
	done := dial(t, s, "1")
	if !done.End || !strings.Contains(done.Text, "123 456 7894") || !strings.Contains(done.Text, w.Name.EN) || len(f.accepted) != 1 ||
		!sendsToTheLine(done.Text) {
		t.Fatalf("accepted %q %v", done.Text, f.accepted)
	}
	f.accept = dispatch.AlreadyTaken
	if sc := dial(t, s, "1"); !sc.End || !strings.Contains(sc.Text, "Already taken") {
		t.Fatalf("late accept %q", sc.Text)
	}
	f.accept = dispatch.AlreadyDeclined // declined on a voice call while this menu was open (F-24)
	if sc := dial(t, s, "1"); !sc.End || !strings.Contains(sc.Text, "Declined") {
		t.Fatalf("accept after a decline %q", sc.Text)
	}
}

// Decision 6: before the amendment a decline asks no reason; after it, the
// closed list of the alert's role (last option Other) — scenario 10: reason
// 3 for a transporter is "Bike or fuel problem". An invalid choice
// re-prompts; the accumulated USSD text still resolves.
func TestDeclineWithAndWithoutReasons(t *testing.T) {
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleTransporter), hasAlert: true}
	if sc := dial(t, service(t, f, false), "2"); !sc.End || f.declined[f.alert.AlertID] != "" {
		t.Fatalf("protocol mode decline %q %v", sc.Text, f.declined)
	}
	f = &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleTransporter), hasAlert: true}
	s := service(t, f, true)
	why := dial(t, s, "2")
	if why.End || !strings.Contains(why.Text, "3 Bike or fuel problem") || !strings.Contains(why.Text, "6 Other") {
		t.Fatalf("reasons %q", why.Text)
	}
	if sc := dial(t, s, "2*9"); sc.End || !strings.Contains(sc.Text, "Choose a number") {
		t.Fatalf("invalid reason %q", sc.Text)
	}
	if sc := dial(t, s, "2*9*3"); !sc.End || f.declined[f.alert.AlertID] != "bike_or_fuel" {
		t.Fatalf("declined %q %v", sc.Text, f.declined)
	}
}

// Availability on and off (decision 5: 8 hours), with the end time in
// Uganda time; an invalid choice at the top re-prompts.
func TestAvailabilityFromTheMenu(t *testing.T) {
	f := &fakeStore{id: uuid.NewV7(), known: true}
	s := service(t, f, false)
	top := dial(t, s, "")
	if top.End || strings.Contains(top.Text, "1 Accept") || !strings.Contains(top.Text, "3 Availability") {
		t.Fatalf("no-alert menu %q", top.Text)
	}
	if sc := dial(t, s, "3"); sc.End || !strings.Contains(sc.Text, "off duty") {
		t.Fatalf("availability menu %q", sc.Text)
	}
	if sc := dial(t, s, "3*1"); !sc.End || !strings.Contains(sc.Text, "21:30") {
		t.Fatalf("on %q", sc.Text)
	}
	if sc := dial(t, s, "7*3*2"); !sc.End || !strings.Contains(sc.Text, "off duty") || len(f.available) != 2 || f.available[1] {
		t.Fatalf("invalid then off %q %v", sc.Text, f.available)
	}
	f.duty = responder.Duty{}
	// "1" with no alert at all is invalid, not an accept.
	if sc := dial(t, s, "1"); sc.End || len(f.accepted) != 0 {
		t.Fatalf("accept with no alert %q", sc.Text)
	}
}

// F-43, F-31 (ADR-0070): the first screen says whether alerts reach the
// responder, and switching on does not promise alerts that a lapsed check
// keeps from them.
func TestTheMenuSaysWhetherAlertsReachTheResponder(t *testing.T) {
	until := time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC) // 18:00 in Uganda
	for name, c := range map[string]struct {
		duty responder.Duty
		err  error
		want string
	}{
		"on duty":        {responder.Duty{On: true, Until: until}, nil, "available until 18:00"},
		"off duty":       {responder.Duty{}, nil, "You are off duty"},
		"a check lapsed": {responder.Duty{On: true, Until: until, Paused: true}, nil, "No alerts reach you now"},
		"not readable":   {responder.Duty{}, errors.New("db down"), "no active alert"},
	} {
		s := service(t, &fakeStore{id: uuid.NewV7(), known: true, duty: c.duty, dutyErr: c.err}, false)
		if top := dial(t, s, ""); top.End || !strings.Contains(top.Text, c.want) || !strings.Contains(top.Text, "3 Availability") {
			t.Errorf("%s: %q", name, top.Text)
		}
	}
	on := dial(t, service(t, &fakeStore{id: uuid.NewV7(), known: true, duty: responder.Duty{Paused: true}}, false), "3*1")
	if !on.End || !strings.Contains(on.Text, "available until 21:30") || !strings.Contains(on.Text, "No alerts reach you now") {
		t.Errorf("switched on with a lapsed check: %q", on.Text)
	}
	// Refused for a lapsed certificate: the patient still needs someone, so
	// "no longer needed" would be false.
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleVHT), hasAlert: true, accept: dispatch.Ineligible}
	if sc := dial(t, service(t, f, false), "1"); strings.Contains(sc.Text, "No longer needed") || !strings.Contains(sc.Text, "No alerts reach you now") {
		t.Errorf("refused for a lapsed check: %q", sc.Text)
	}
}

// F-42: a place that the caller described in their own words has no name on
// the menu, and leaves no empty place in the sentence.
func TestAnUnnamedPlaceLeavesNoGap(t *testing.T) {
	a := pending(responder.RoleVHT)
	a.Facts.Landmark = "other"
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true, accept: dispatch.Accepted}
	_, g := repoConfig(t)
	w, _ := g.Ward(a.Facts.Ward)
	if sc := dial(t, service(t, f, false), "1"); !strings.Contains(sc.Text, "Go to "+w.Name.EN+".") {
		t.Fatalf("accepted: %q", sc.Text)
	}
}

// C1: a responder who accepted (by voice, or on an earlier session) dials
// again and sees where to go — the incident number, ward and landmark — not
// "no active alert".
func TestMenuShowsTheActiveAssignment(t *testing.T) {
	a := pending(responder.RoleVHT)
	a.Outcome, a.Assigned = dispatch.OutcomeAccepted, true
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true}
	s := service(t, f, false)
	_, g := repoConfig(t)
	w, _ := g.Ward("w01")
	top := dial(t, s, "")
	if top.End || !strings.Contains(top.Text, "123 456 7894") || !strings.Contains(top.Text, w.Name.EN) ||
		strings.Contains(top.Text, "1 Accept") || !strings.Contains(top.Text, "3 Availability") {
		t.Fatalf("assigned menu %q", top.Text)
	}
	if strings.Contains(top.Text, "0772") || strings.Contains(top.Text, "+256") {
		t.Fatalf("assigned menu revealed a caller number: %q", top.Text)
	}
	if sc := dial(t, s, "1*1"); !sc.End || len(f.accepted) != 0 || len(f.recorded) != 1 || f.recorded[0] != field.Arrived {
		t.Fatalf("field arrival on an assignment %q recorded %v accepted %v", sc.Text, f.recorded, f.accepted)
	}
	// Accepted but no longer assigned (stood down after the incident closed): nothing to show.
	a.Assigned = false
	f.alert = a
	if top := dial(t, s, ""); strings.Contains(top.Text, w.Name.EN) {
		t.Fatalf("closed assignment shown %q", top.Text)
	}
}

// I3: every callback of one USSD session reads the alert pinned to that
// session (the same key each time); another session or provider has its own.
func TestMenuSessionsAreKeyed(t *testing.T) {
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleVHT), hasAlert: true}
	s := service(t, f, true)
	dialIn(t, s, "S1", "")
	dialIn(t, s, "S1", "2")
	dialIn(t, s, "S2", "")
	if len(f.sessions) != 3 || len(f.sessions[0]) != 32 || string(f.sessions[0]) != string(f.sessions[1]) ||
		string(f.sessions[0]) == string(f.sessions[2]) {
		t.Fatalf("session keys %x", f.sessions)
	}
}

// The decline result names the incident it declined.
func TestDeclinedNamesTheIncident(t *testing.T) {
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleVHT), hasAlert: true}
	if sc := dial(t, service(t, f, false), "2"); !sc.End || !strings.Contains(sc.Text, "123 456 7894") {
		t.Fatalf("declined %q", sc.Text)
	}
}

// CodeRabbit PR #11 (4560453658): a callback retried after its decline was
// committed (or after the alert closed) gets the same answer: "2" on the
// session's pinned alert, no longer pending, asks op.decline_alert, which
// answers the stored outcome without writing — not "2" ignored and the "3"
// of the reason read as Availability. An open assignment is not declined by
// a stray "2": the menu shows it again.
func TestARetriedDeclineGetsTheSameAnswer(t *testing.T) {
	for _, askReasons := range []bool{false, true} {
		f := &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleTransporter), hasAlert: true}
		s := service(t, f, askReasons)
		text := "2"
		if askReasons {
			text = "2*3"
		}
		first := dial(t, s, text)
		f.alert.Outcome = dispatch.OutcomeDeclined // committed by the first callback
		again := dial(t, s, text)
		if !first.End || !again.End || again.Text != first.Text || len(f.declined) != 1 {
			t.Fatalf("reasons=%v: first %q, retried %q, declines written %v", askReasons, first.Text, again.Text, f.declined)
		}
	}
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleVHT), hasAlert: true}
	f.alert.Outcome = dispatch.OutcomeNoResponse // lapsed before the answer reached Sauti
	if sc := dial(t, service(t, f, true), "2*3"); !sc.End || !strings.Contains(sc.Text, "No longer needed") || len(f.declined) != 0 {
		t.Fatalf("decline of a lapsed alert %q %v", sc.Text, f.declined)
	}
	a := pending(responder.RoleVHT)
	a.Outcome, a.Assigned = dispatch.OutcomeAccepted, true
	f = &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true}
	if sc := dial(t, service(t, f, false), "1*2"); !sc.End || f.declineCalls != 0 || len(f.exceptions) != 1 || slices.Collect(maps.Values(f.exceptions))[0] != "cannot_find" {
		t.Fatalf("field cannot-find on the assignment %q (declines asked %d, exceptions %v)", sc.Text, f.declineCalls, f.exceptions)
	}
	f = &fakeStore{id: uuid.NewV7(), known: true}
	if sc := dial(t, service(t, f, false), "2"); sc.End || f.declineCalls != 0 {
		t.Fatalf("2 with no alert %q (declines asked %d)", sc.Text, f.declineCalls)
	}
}

// F-26: an alert that lapsed while its role is still open (Actionable) is
// offered like a pending one, and "1" accepts it: the store counts a late
// acceptance. Its decline writes nothing and is thanked; a lapsed alert whose
// role was taken is not offered at all.
func TestALapsedAlertWithItsRoleOpenCanBeAccepted(t *testing.T) {
	for _, role := range []responder.Role{responder.RoleVHT, responder.RoleTransporter} {
		a := pending(role)
		a.Outcome, a.Actionable = dispatch.OutcomeNoResponse, true
		f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true, accept: dispatch.Accepted}
		s := service(t, f, false)
		if menu := dial(t, s, ""); menu.End || !strings.Contains(menu.Text, "1 Accept") || !strings.Contains(menu.Text, "123 456 7894") {
			t.Fatalf("%s: lapsed, role open: menu %q", role, menu.Text)
		}
		if done := dial(t, s, "1"); !done.End || len(f.accepted) != 1 || f.accepted[0] != a.AlertID || !sendsToTheLine(done.Text) {
			t.Fatalf("%s: late accept %q %v", role, done.Text, f.accepted)
		}
		if sc := dial(t, s, "2"); !sc.End || strings.Contains(sc.Text, "No longer needed") || len(f.declined) != 0 {
			t.Fatalf("%s: decline of a lapsed alert still open %q %v", role, sc.Text, f.declined)
		}
	}
	a := pending(responder.RoleVHT)
	a.Outcome = dispatch.OutcomeNoResponse // lapsed, and the role was taken since
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true, accept: dispatch.Accepted}
	s := service(t, f, false)
	if menu := dial(t, s, ""); strings.Contains(menu.Text, "1 Accept") {
		t.Fatalf("lapsed, role taken: menu %q", menu.Text)
	}
	if sc := dial(t, s, "1"); sc.End || len(f.accepted) != 0 {
		t.Fatalf("lapsed, role taken: 1 %q %v", sc.Text, f.accepted)
	}
}

// CodeRabbit PR #11 (4560453670): every availability screen is checked at
// start, off duty as well as on, with and without the invalid-choice line:
// an off-duty text that fits alone but not with the two options is refused.
func TestAvailabilityScreensAreCheckedInBothStates(t *testing.T) {
	b, g := repoConfig(t)
	cp := b.Responder
	cp.Menu = maps.Clone(cp.Menu)
	options := len("\n1 ") + len(cp.Text("switch_on", "en")) + len("\n2 ") + len(cp.Text("switch_off", "en"))
	cp.Menu["switched_off"] = config.Text{"en": strings.Repeat("o", 160-options+1)} // fits alone, not with the options
	_, err := New(Config{Store: &fakeStore{}, Keys: fakeKeys{}, Copy: cp, Tool1: b.Tool1, Gazetteer: g, ScreenLimit: 160})
	if err == nil || !strings.Contains(err.Error(), "availability/off/false/en") {
		t.Fatalf("an oversized off-duty screen was accepted: %v", err)
	}
	cp.Menu["switched_off"] = b.Responder.Menu["switched_off"]
	cp.Menu["invalid"] = config.Text{"en": strings.Repeat("i", 160-options+1)}
	_, err = New(Config{Store: &fakeStore{}, Keys: fakeKeys{}, Copy: cp, Tool1: b.Tool1, Gazetteer: g, ScreenLimit: 160})
	if err == nil || !strings.Contains(err.Error(), "availability/off/true/en") || !strings.Contains(err.Error(), "availability/on/true/en") {
		t.Fatalf("an oversized invalid-choice screen was accepted: %v", err)
	}
}

func TestAssignedMenuRecordsPendingTool2Only(t *testing.T) {
	a := pending(responder.RoleTransporter)
	a.Outcome, a.Assigned = dispatch.OutcomeAccepted, true
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true}
	s := service(t, f, false)
	if sc := dial(t, s, "1*4"); !sc.End || !strings.Contains(sc.Text, "PENDING-FIELD") {
		t.Fatalf("tool2 before arrival %q", sc.Text)
	}
	f.recorded = []field.Status{field.Arrived}
	menu := dial(t, s, "1*4")
	if menu.End || !strings.Contains(menu.Text, "PENDING-TOOL2") {
		t.Fatalf("tool2 menu %q", menu.Text)
	}
	if sc := dial(t, s, "1*4*1"); !sc.End || len(f.tool2) != 1 || f.tool2[0] != "pending_tool2_outcome_1" {
		t.Fatalf("pending tool2 %q %v", sc.Text, f.tool2)
	}
}

// A network that repeats a callback changes nothing: one key press is one
// status, and each callback gets the same answer. Without this, "Arrived"
// sent three times recorded the departure and the arrival at a facility, and
// released a transporter who was still with the patient.
func TestARepeatedStatusCallbackRecordsOneStatus(t *testing.T) {
	for _, role := range []responder.Role{responder.RoleTransporter, responder.RoleVHT} {
		a := pending(role)
		a.Outcome, a.Assigned = dispatch.OutcomeAccepted, true
		f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true}
		s := service(t, f, false)
		first := dial(t, s, "1*1")
		for range 2 {
			if again := dial(t, s, "1*1"); again != first {
				t.Errorf("%s: the same callback answered %q, then %q", role, first.Text, again.Text)
			}
		}
		if !slices.Equal(f.recorded, []field.Status{field.Arrived}) {
			t.Errorf("%s: one key press recorded %v", role, f.recorded)
		}
		if role == responder.RoleVHT {
			continue
		}
		// The next session records the next status.
		if dialIn(t, s, "later", "1*1"); !slices.Equal(f.recorded, []field.Status{field.Arrived, field.Departed}) {
			t.Errorf("a later session recorded %v", f.recorded)
		}
	}
}

// The telephone lost the first session, and the screen of each says "Arrived". One
// key press in each, repeated by the network, is one arrival and no departure.
func TestAKeyMeansWhatTheScreenOfItsSessionSaid(t *testing.T) {
	a := pending(responder.RoleTransporter)
	a.Outcome, a.Assigned = dispatch.OutcomeAccepted, true
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true}
	s := service(t, f, false)
	if one, two := dialIn(t, s, "one", "1"), dialIn(t, s, "two", "1"); one != two {
		t.Fatalf("the screens are %q and %q", one.Text, two.Text)
	}
	first := dialIn(t, s, "one", "1*1")
	for _, session := range []string{"two", "two", "one"} {
		if again := dialIn(t, s, session, "1*1"); again != first {
			t.Errorf("session %s answered %q, then %q", session, first.Text, again.Text)
		}
	}
	if !slices.Equal(f.recorded, []field.Status{field.Arrived}) {
		t.Errorf("recorded %v", f.recorded)
	}
}

// A scene can be unsafe twice. The second report must reach a coordinator
// too, so it needs a key of its own; a repeated callback does not.
func TestASecondReportOfAnUnsafeSceneIsRecorded(t *testing.T) {
	a := pending(responder.RoleTransporter)
	a.Outcome, a.Assigned = dispatch.OutcomeAccepted, true
	for key, kind := range map[string]string{"2": "cannot_find", "3": "withdrew_unsafe"} {
		f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true}
		s := service(t, f, false)
		for _, session := range []string{"first", "first", "second"} {
			dialIn(t, s, session, "1*"+key)
		}
		if got := slices.Collect(maps.Values(f.exceptions)); !slices.Equal(got, []string{kind, kind}) {
			t.Errorf("two reports, one of them repeated by the network: recorded %v", got)
		}
	}
}

// The answer to an acceptance says where to go. If only the answer to the
// repeated callback reaches the telephone, it must say so too.
func TestARepeatedAcceptSaysAgainWhereToGo(t *testing.T) {
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleTransporter), hasAlert: true, accept: dispatch.Accepted}
	s := service(t, f, false)
	first := dial(t, s, "1")
	f.alert.Outcome, f.alert.Assigned, f.alert.AcceptedInSession = dispatch.OutcomeAccepted, true, true
	if again := dial(t, s, "1"); again != first {
		t.Errorf("the same callback answered %q, then %q", first.Text, again.Text)
	}
	f.alert.AcceptedInSession = false // another session
	if sc := dialIn(t, s, "later", "1"); sc.End {
		t.Errorf("a later session does not reach the field menu: %q", sc.Text)
	}
}

// The alert was accepted by voice while the menu was open. In this session "1" is
// the acceptance, so the screen must not offer it as the field menu.
func TestTheMenuOffersOnlyWhatTheKeyDoes(t *testing.T) {
	a := pending(responder.RoleTransporter)
	a.Outcome, a.Assigned, a.AcceptedInSession = dispatch.OutcomeAccepted, true, true
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true, accept: dispatch.Accepted}
	s := service(t, f, false)
	if sc := dial(t, s, "9"); sc.End || strings.Contains(sc.Text, "\n1 ") || !strings.Contains(sc.Text, "\n3 ") {
		t.Errorf("accepted during the session, the menu is %q", sc.Text)
	}
	f.alert.AcceptedInSession = false
	if sc := dialIn(t, s, "later", ""); !strings.Contains(sc.Text, "\n1 ") {
		t.Errorf("a later session is not offered the field menu: %q", sc.Text)
	}
	if sc := dialIn(t, s, "later", "1"); sc.End {
		t.Errorf("a later session does not reach the field menu: %q", sc.Text)
	}
}

func TestAssignedMenuNeverShowsACallerNumber(t *testing.T) {
	a := pending(responder.RoleVHT)
	a.Outcome, a.Assigned = dispatch.OutcomeAccepted, true
	f := &fakeStore{id: uuid.NewV7(), known: true, alert: a, hasAlert: true}
	top := dial(t, service(t, f, false), "")
	for _, leak := range []string{"0772", "+256", "caller number"} {
		if strings.Contains(strings.ToLower(top.Text), leak) {
			t.Fatalf("menu leaked %q: %q", leak, top.Text)
		}
	}
}

// A responder on scene asks for an ambulance and may take it back. 912 decides,
// and the screen says so. A network that repeats an answer changes nothing.
func TestAResponderOnSceneAsksForAnAmbulance(t *testing.T) {
	b, g := repoConfig(t)
	f := &fakeStore{id: uuid.NewV7(), known: true, hasAlert: true,
		alert: dispatch.ResponderAlert{AlertID: uuid.NewV7(), IncidentID: uuid.NewV7(), Role: responder.RoleVHT, Assigned: true, Outcome: dispatch.OutcomeAccepted,
			Facts: dispatch.MessageFacts{Reference: "1234567894", Severity: incident.SevRed}}}
	c := Config{Store: f, Keys: fakeKeys{}, Copy: b.Responder, Tool1: b.Tool1, Gazetteer: g, ScreenLimit: 160, Tool2: b.Tool2}
	off, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	c.AskAmbulance = true
	on, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	if sc := dialIn(t, on, "early", "1*5"); f.needed || !sc.End {
		t.Errorf("asked before arriving: %q", sc.Text)
	}
	f.recorded = []field.Status{field.Arrived}
	if sc := dialIn(t, off, "off", "1*5"); f.needed || sc.End || strings.Contains(dialIn(t, off, "off", "1").Text, "Ask ambulance") {
		t.Errorf("the flag is off: %q", sc.Text)
	}
	if sc := dialIn(t, on, "a", "1"); !strings.Contains(sc.Text, "\n5 Ask ambulance") || strings.Contains(sc.Text, "No ambulance") {
		t.Errorf("menu: %q", sc.Text)
	}
	for range 2 { // the network repeats the callback
		if sc := dialIn(t, on, "a", "1*5"); !sc.End || !f.needed || !strings.Contains(sc.Text, "912 decides") {
			t.Errorf("asking: %q, needed %v", sc.Text, f.needed)
		}
	}
	if sc := dialIn(t, on, "b", "1"); !strings.Contains(sc.Text, "\n6 No ambulance") || strings.Contains(sc.Text, "Ask ambulance") {
		t.Errorf("menu after asking: %q", sc.Text)
	}
	if dialIn(t, on, "b", "1*6"); f.needed {
		t.Error("not taken back")
	}
	f.over = true
	if sc := dialIn(t, on, "c", "1*5"); sc.Text != b.Responder.Text("field_closed", "en") {
		t.Errorf("an incident that is over: %q", sc.Text)
	}
	// 912 does not hear of yellow incidents, so nobody may think it was asked.
	f.over, f.needed, f.alert.Facts.Severity = false, false, incident.SevYellow
	if sc := dialIn(t, on, "d", "1*5"); f.needed || sc.End || strings.Contains(sc.Text, "Ask ambulance") {
		t.Errorf("a yellow incident: %q, needed %v", sc.Text, f.needed)
	}
	c.Copy.Menu = map[string]config.Text{"ambulance_ask": {"en": " "}}
	if _, err := New(c); err == nil || !strings.Contains(err.Error(), "ambulance_ask") {
		t.Errorf("without the words: err = %v", err)
	}
}
