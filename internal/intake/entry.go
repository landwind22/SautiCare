package intake

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/pii"
)

// Entry is a whole report, as a coordinator takes it down when 912 phones a case
// in (ems_phoned_cases; ADR-0073). Every answer is a code of the EntryForm.
type Entry struct {
	// RequestID names the report: sent again, it gives the same case.
	RequestID                                                 uuid.UUID
	Language, Danger, Category, AgeBand, SpecificDanger, Ward string
	Landmark                                                  string
	LandmarkText                                              string // the place in words, with incident.LandmarkOther only
	Phone                                                     pii.Phone
}

// Entered is the case that an entry has become: another one than it opened, if
// that case was already being dealt with (Joined).
type Entered struct {
	IncidentID uuid.UUID
	Reference  incident.Reference
	Severity   incident.Severity
	Joined     bool
	Suspended  bool // dispatch is suspended, so no responder is alerted
}

// EntryError names the answer that an entry lacks, or that is not on the form.
type EntryError struct{ Field string }

const fieldLandmarkText = "landmark_text"

func (e *EntryError) Error() string {
	if e.Field == fieldLandmarkText {
		return "the place in words is missing, is longer than 20 letters, or has a sign that a text message cannot carry"
	}
	return "the answer to " + e.Field + " is missing or not on the form"
}

// ErrEnteredDifferently reports a request ID whose case has other answers.
var ErrEnteredDifferently = errors.New("this case has already been entered with other answers")

// EntryForm is what a coordinator asks 912, in English and in the words of the
// catalogue. "Somewhere else" is not a ward of it: 912 is told on the telephone
// that Sauti does not cover the place, and no case is opened.
type EntryForm struct {
	Language, Danger, Category, AgeBand, Ward Prompt
	SpecificDanger                            []SpecificDangerQuestion
	Landmark                                  []Prompt // one for each ward, its Key
}

// SpecificDangerQuestion is the danger question for a category and an age band.
type SpecificDangerQuestion struct {
	Category, AgeBand string
	Prompt            Prompt
}

// EntryForm returns the questions of an Entry.
func (s *Service) EntryForm() EntryForm {
	m := s.d.Machine
	ask := func(p incident.Projection, k Kind) Prompt { return m.prompt(p, k, true) }
	none := incident.Projection{}
	f := EntryForm{Language: ask(none, KindLanguage), Danger: ask(none, KindDanger), Category: ask(none, KindCategory),
		AgeBand: ask(none, KindAgeBand), Ward: ask(none, KindWard)}
	f.Ward.Options = slices.DeleteFunc(f.Ward.Options, func(o MenuOption) bool { return o.Value == location.WardElsewhere })
	for _, c := range f.Category.Options {
		for _, a := range f.AgeBand.Options {
			f.SpecificDanger = append(f.SpecificDanger, SpecificDangerQuestion{Category: c.Value, AgeBand: a.Value,
				Prompt: ask(incident.Projection{Category: c.Value, AgeBand: a.Value}, KindSpecificDanger)})
		}
	}
	for _, w := range f.Ward.Options {
		f.Landmark = append(f.Landmark, ask(incident.Projection{Ward: w.Value}, KindLandmark))
	}
	return f
}

// keys are the keys that a caller would press to give the entry's answers. An
// entry that lacks one is refused before a case is opened for it.
func (m *Machine) keys(e Entry) (map[Kind]string, error) {
	p := incident.Projection{Category: e.Category, AgeBand: e.AgeBand, Ward: e.Ward}
	out := map[Kind]string{KindCallback: "1"} // the number is the session's
	for _, a := range []struct {
		kind  Kind
		value string
	}{
		{KindLanguage, e.Language}, {KindDanger, e.Danger}, {KindCategory, e.Category}, {KindAgeBand, e.AgeBand},
		{KindSpecificDanger, e.SpecificDanger}, {KindWard, e.Ward}, {KindLandmark, e.Landmark},
	} {
		opts := m.prompt(p, a.kind, true).Options
		i := slices.IndexFunc(opts, func(o MenuOption) bool { return o.Value == a.value })
		if i < 0 || a.value == location.WardElsewhere {
			return nil, &EntryError{Field: fieldOf(a.kind)}
		}
		out[a.kind] = strconv.Itoa(opts[i].Digit)
	}
	if e.Landmark == incident.LandmarkOther {
		if typed, err := m.Answer(p, KindLandmarkText, e.LandmarkText, true); err != nil || typed.Invalid {
			return nil, &EntryError{Field: fieldLandmarkText}
		}
		out[KindLandmarkText] = e.LandmarkText
	}
	if e.Phone.IsZero() {
		return nil, &EntryError{Field: "phone"}
	}
	return out, nil
}

// sameNumber reports whether the case was entered with this number.
func (s *Service) sameNumber(ctx context.Context, id uuid.UUID, phone pii.Phone) (bool, error) {
	macs, err := s.d.Keys.PhoneLookupMACs(ctx, phone)
	if err != nil {
		return false, err
	}
	return s.d.Reader.EnteredWithPhone(ctx, id, macs)
}

// contradicts reports whether the case has an answer that the entry does not
// give. A place in words is not compared: it is sealed, and intake cannot read
// it back. The console does not let a coordinator change an entry that Sauti may
// have.
func (e Entry) contradicts(p incident.Projection) bool {
	for _, a := range [][2]string{{p.Language, e.Language}, {p.Danger, e.Danger}, {p.Category, e.Category}, {p.AgeBand, e.AgeBand},
		{p.SpecificDanger, e.SpecificDanger}, {p.Ward, e.Ward}, {p.Landmark, e.Landmark}} {
		if a[0] != "" && a[0] != a[1] {
			return true
		}
	}
	return false
}

// Enter opens a case and gives it the entry's answers as a caller would, so it
// is classified, located, joined to a case already open and dispatched by the
// same rules. It never resumes another report by its number: 912 may give the
// number of somebody who has already reported to Sauti, and the answers may
// differ. record is called before the first answer, and says who entered it.
//
// Sent again after a failure, the entry goes on where it stopped. If nobody
// sends it again, the abandonment sweeper finds the case as it finds a caller's.
func (s *Service) Enter(ctx context.Context, e Entry, record func(context.Context, uuid.UUID) error) (Entered, error) {
	keys, err := s.d.Machine.keys(e)
	if err != nil {
		return Entered{}, err
	}
	sess := session{idem: "console:" + e.RequestID.String(), hasPhone: true, attended: true, entry: &e}
	opened, err := s.d.Incidents.StartSession(ctx, incident.StartSession{Channel: incident.ChannelConsole,
		ProviderSessionID: e.RequestID.String(), Phone: e.Phone, IdemKey: sess.idem + ":start"})
	if err != nil {
		return Entered{}, err
	}
	p, err := s.d.Reader.Projection(ctx, opened.IncidentID)
	if err != nil {
		return Entered{}, err
	}
	if !opened.Created {
		same, err := s.sameNumber(ctx, p.ID, e.Phone)
		if err != nil {
			return Entered{}, err
		}
		if !same || e.contradicts(p) {
			return Entered{}, ErrEnteredDifferently
		}
	}
	if err := record(ctx, p.ID); err != nil {
		return Entered{}, err
	}
	// Also when the answer is not there yet: the same entry, sent twice at once,
	// may record it before this one gets to it.
	if e.Landmark == incident.LandmarkOther {
		if sess.landmark, err = s.matchTyped(ctx, e.Ward, e.LandmarkText); err != nil {
			return Entered{}, err
		}
	}
	if p, err = s.catchUp(ctx, p.ID, sess); err != nil {
		return Entered{}, err
	}
	pr := s.d.Machine.Next(p, true)
	if pr.Kind != KindComplete || p.T[3] == nil { // else it was entered before, and responders have been alerted
		pr, err = s.next(ctx, p, true)
	}
	for err == nil && !pr.End {
		key, ok := keys[pr.Kind]
		if !ok || pr.Notice != "" {
			return Entered{}, &EntryError{Field: fieldOf(pr.Kind)}
		}
		pr, err = s.answer(ctx, p.ID, &sess, pr.Kind, key, false)
	}
	if err != nil {
		return Entered{}, err
	}
	if p, err = s.d.Reader.Projection(ctx, p.ID); err != nil {
		return Entered{}, err
	}
	// Another entry with this request ID may have given the last answers. Nobody
	// gets the number of a case that says something else than they do.
	if e.contradicts(p) {
		return Entered{}, ErrEnteredDifferently
	}
	joined := p.MergedInto != nil
	if joined {
		if p, err = s.d.Reader.Projection(ctx, *p.MergedInto); err != nil {
			return Entered{}, err
		}
	}
	return Entered{IncidentID: p.ID, Reference: p.Reference, Severity: p.Severity, Joined: joined, Suspended: pr.Kind == KindSuspended && p.T[3] == nil}, nil
}
