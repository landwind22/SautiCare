package intake

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/pii"
)

func phone(t *testing.T, s string) pii.Phone {
	t.Helper()
	p, err := pii.ParsePhone(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func entry(t *testing.T) Entry {
	return Entry{RequestID: uuid.NewV7(), Language: "en", Danger: "yes", Category: "trauma", AgeBand: "age_18_59", SpecificDanger: "yes",
		Ward: "w01", Landmark: "w01_market", Phone: phone(t, "0772123456")}
}

// recorder stands in for the console's record of who entered the case.
type recorder struct {
	inc *memIncidents
	at  []int64 // how far the case was each time
	err error
}

func (r *recorder) record(_ context.Context, id uuid.UUID) error {
	p, _ := r.inc.Projection(context.Background(), id)
	r.at = append(r.at, p.Version)
	return r.err
}

// ADR-0073: a case that 912 phones in goes through Tool 1 like a caller's, is
// dispatched by the same rules, and rings no coordinator: one took it down.
func TestACaseThat912PhonesInIsDispatchedLikeACallers(t *testing.T) {
	for _, trigger := range []int{7, 8} {
		r := redRig(t, trigger, true)
		rec := &recorder{inc: r.inc}
		e := entry(t)
		got, err := r.svc.Enter(context.Background(), e, rec.record)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := r.inc.Projection(context.Background(), got.IncidentID)
		if got.Severity != incident.SevRed || got.Joined || got.Suspended || got.Reference != p.Reference || got.Reference == "" {
			t.Errorf("entered = %+v", got)
		}
		if p.Channel != "console" || p.T[2] == nil || p.LastScreen != 8 || p.Landmark != "w01_market" || p.LocationQuality != incident.QualityLandmark || p.Escalated {
			t.Errorf("trigger %d: the case is %+v", trigger, p)
		}
		if !slices.Equal(rec.at, []int64{1}) {
			t.Errorf("who entered it was recorded at %v, not once and before the first answer", rec.at)
		}
		if r.inc.phones[p.ID] != phoneKey(e.Phone) {
			t.Error("the number to call back is not the session's, so no coordinator can reveal it")
		}
		before := len(r.inc.allEvents())
		again, err := r.svc.Enter(context.Background(), e, rec.record)
		if err != nil || again != got || len(r.inc.allEvents()) != before {
			t.Errorf("sent again: %+v, %v, %d events", again, err, len(r.inc.allEvents())-before)
		}
	}
}

// A place that is not on the list is matched as a caller's typed place is, and
// otherwise the case is sent to the ward and somebody asks for the place.
func TestAPlaceIn912sWordsIsMatched(t *testing.T) {
	r := newRig(t, nil, fakeMatcher{location.Normalise("the well"): {LandmarkID: "w01_well", Similarity: 0.9, Found: true}})
	for text, want := range map[string]string{"the well": incident.QualityFuzzy, "behind the shop": incident.QualityWard} {
		e := entry(t)
		e.Category, e.Landmark, e.LandmarkText = "obstetric", incident.LandmarkOther, text
		got, err := r.svc.Enter(context.Background(), e, (&recorder{inc: r.inc}).record)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := r.inc.Projection(context.Background(), got.IncidentID)
		if p.LocationQuality != want || slices.Contains(p.Flags, FlagNeedsLocationCallback) != (want == incident.QualityWard) {
			t.Errorf("%q: %s, flags %v", text, p.LocationQuality, p.Flags)
		}
	}
	if len(r.inc.idents) != 2 {
		t.Errorf("%d sealed places, want 2", len(r.inc.idents))
	}
}

// 912 may phone in a case that its caller has given Sauti already. The report is
// not taken over by its number, and at dispatch it joins the case that is open,
// whose reference is the one to read out.
func TestACaseAlreadyOpenIsJoinedAndNotTakenOver(t *testing.T) {
	r := redRig(t, 7, false)
	c := r.dial(t, "S1", "0772123456")
	c.send("")
	for _, in := range []string{"1", "1", "1"} {
		c.send(in) // unfinished: the category is given, no more
	}
	first, err := r.svc.Enter(context.Background(), entry(t), (&recorder{inc: r.inc}).record)
	if err != nil {
		t.Fatal(err)
	}
	if first.IncidentID == c.incidentID() || first.Joined {
		t.Fatalf("the caller's unfinished report was taken over: %+v", first)
	}
	second := entry(t)
	second.Phone = phone(t, "0772999888")
	got, err := r.svc.Enter(context.Background(), second, (&recorder{inc: r.inc}).record)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Joined || got.IncidentID != first.IncidentID || got.Reference != first.Reference {
		t.Errorf("entered = %+v, want the case %+v", got, first)
	}
}

func TestAnEntryWhileDispatchIsSuspendedSaysSo(t *testing.T) {
	r := newRig(t, nil, nil)
	r.suspension.on.Store(true)
	got, err := r.svc.Enter(context.Background(), entry(t), (&recorder{inc: r.inc}).record)
	if err != nil || !got.Suspended {
		t.Fatalf("entered = %+v, %v", got, err)
	}
	if p, _ := r.inc.Projection(context.Background(), got.IncidentID); !p.Escalated {
		t.Error("no coordinator is told that nobody was alerted")
	}
}

// Nothing is opened for a form that lacks an answer, and an answer that is not on
// the form is refused. "Somewhere else" is not: Sauti cannot send anybody there.
func TestAnIncompleteEntryOpensNoCase(t *testing.T) {
	for field, spoil := range map[string]func(*Entry){
		"language":        func(e *Entry) { e.Language = "" },
		"danger":          func(e *Entry) { e.Danger = "maybe" },
		"category":        func(e *Entry) { e.Category = "" },
		"age_band":        func(e *Entry) { e.AgeBand = "" },
		"specific_danger": func(e *Entry) { e.SpecificDanger = "unknown" },
		"ward":            func(e *Entry) { e.Ward = location.WardElsewhere },
		"landmark":        func(e *Entry) { e.Landmark = "w02_market" },
		"landmark_text": func(e *Entry) {
			e.Landmark, e.LandmarkText = incident.LandmarkOther, "a place in more than twenty letters"
		},
		"phone": func(e *Entry) { e.Phone = pii.Phone{} },
	} {
		r := newRig(t, nil, nil)
		e := entry(t)
		spoil(&e)
		_, err := r.svc.Enter(context.Background(), e, (&recorder{inc: r.inc}).record)
		var lacks *EntryError
		if !errors.As(err, &lacks) || lacks.Field != field {
			t.Errorf("%s: %v", field, err)
		}
		if n := len(r.inc.allEvents()); n != 0 {
			t.Errorf("%s: %d events for a refused entry", field, n)
		}
	}
}

// The same request with anything else on the form is refused, also with another
// place in words, which nobody can read back: the first one stands.
func TestAnEntryIsNotChangedByItsRepeat(t *testing.T) {
	r := newRig(t, nil, nil)
	e := entry(t)
	e.Landmark, e.LandmarkText = incident.LandmarkOther, "the well"
	got, err := r.svc.Enter(context.Background(), e, (&recorder{inc: r.inc}).record)
	if err != nil {
		t.Fatal(err)
	}
	for what, change := range map[string]func(*Entry){
		"place in words":      func(e *Entry) { e.LandmarkText = "the church" },
		"answers":             func(e *Entry) { e.Danger, e.SpecificDanger = "no", "no" },
		"number to call back": func(e *Entry) { e.Phone = phone(t, "0772999888") },
	} {
		other := e
		change(&other)
		rec := &recorder{inc: r.inc}
		if _, err := r.svc.Enter(context.Background(), other, rec.record); !errors.Is(err, ErrEnteredDifferently) || len(rec.at) != 0 {
			t.Errorf("another %s: %v, recorded %d times", what, err, len(rec.at))
		}
	}
	if p, _ := r.inc.Projection(context.Background(), got.IncidentID); p.Danger != "yes" || p.Severity != incident.SevRed {
		t.Errorf("the case is now %+v", p)
	}
}

// The console may send a case twice at once. record runs after the first look at
// the case, so what it does here is what the other request does meanwhile.
func TestTwoEntriesOfOneRequestAtOnce(t *testing.T) {
	enter := func(mem *memIncidents, r *rig, first, second Entry) (Entered, error, error) {
		var inner error
		got, err := r.svc.Enter(t.Context(), first, func(ctx context.Context, _ uuid.UUID) error {
			_, inner = r.svc.Enter(ctx, second, (&recorder{inc: mem}).record)
			return nil
		})
		return got, err, inner
	}

	// The other one records the place in words, and fails before dispatch.
	mem := newMemIncidents()
	r := newRigWith(t, &faultyIncidents{memIncidents: mem, failType: incident.EvDispatchReady}, mem, nil,
		fakeMatcher{location.Normalise("the well"): {LandmarkID: "w01_well", Similarity: 0.9, Found: true}}, 7)
	e := entry(t)
	e.Landmark, e.LandmarkText = incident.LandmarkOther, "the well"
	got, err, inner := enter(mem, r, e, e)
	if err != nil || inner == nil {
		t.Fatalf("entered: %v, the other one: %v", err, inner)
	}
	if p, _ := mem.Projection(t.Context(), got.IncidentID); p.LocationQuality != incident.QualityFuzzy || slices.Contains(p.Flags, FlagNeedsLocationCallback) {
		t.Errorf("the place that was matched is lost: %s, flags %v", p.LocationQuality, p.Flags)
	}

}

// The key of the hash changes between an entry and its repeat. The repeat still finds
// its case, and another form is still refused.
func TestAnEntryIsRecognisedAfterAKeyRotation(t *testing.T) {
	r := newRig(t, nil, nil)
	e := entry(t)
	got, err := r.svc.Enter(t.Context(), e, (&recorder{inc: r.inc}).record)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.d.Keys = rotatedKeys{}
	if again, err := r.svc.Enter(t.Context(), e, (&recorder{inc: r.inc}).record); err != nil || again.IncidentID != got.IncidentID {
		t.Errorf("the repeat: %+v, %v", again, err)
	}
	e.AgeBand = "age_60_plus"
	if again, err := r.svc.Enter(t.Context(), e, (&recorder{inc: r.inc}).record); !errors.Is(err, ErrEnteredDifferently) {
		t.Errorf("another form: %+v, %v", again, err)
	}
}

// rotatedKeys are fakeKeys one period later: they are the previous ones now.
type rotatedKeys struct{ fakeKeys }

func (rotatedKeys) StepMAC(_ context.Context, msg []byte) (crypto.MAC, error) {
	sum := sha256.Sum256(append([]byte("next-key|"), msg...))
	return crypto.MAC{KeyID: "k2", Sum: sum[:]}, nil
}

func (k rotatedKeys) StepLookupMACs(ctx context.Context, msg []byte) ([]crypto.MAC, error) {
	now, err := k.StepMAC(ctx, msg)
	if err != nil {
		return nil, err
	}
	before, err := k.fakeKeys.StepMAC(ctx, msg)
	return []crypto.MAC{now, before}, err
}

// Two entries with one ID and something else on the form. The other one comes just
// before any answer of the first is stored, or before anybody has said who entered
// it. The case is the first one's in every way: its answers, its place, and who
// entered it.
func TestNoCaseMixesTwoEntries(t *testing.T) {
	first := entry(t)
	first.Landmark, first.LandmarkText = incident.LandmarkOther, "the well"
	places := fakeMatcher{location.Normalise("the well"): {LandmarkID: "w01_well", Similarity: 0.9, Found: true},
		location.Normalise("the church"): {LandmarkID: "w01_clinic", Similarity: 0.9, Found: true}}
	for what, change := range map[string]func(*Entry){
		"answers": func(e *Entry) { e.AgeBand, e.SpecificDanger = "age_60_plus", "no" },
		"place":   func(e *Entry) { e.LandmarkText = "the church" },
		"number":  func(e *Entry) { e.Phone = phone(t, "0772999888") },
	} {
		other := first
		change(&other)
		for at := 0; at <= 8; at++ {
			mem := newMemIncidents()
			b := &betweenAnswers{memIncidents: mem, at: at}
			r := newRigWith(t, b, mem, nil, places, 7)
			var authors []string
			var otherErr error
			b.do = func() {
				_, otherErr = r.svc.Enter(t.Context(), other, func(context.Context, uuid.UUID) error { authors = append(authors, "the other"); return nil })
			}
			got, err := r.svc.Enter(t.Context(), first, func(context.Context, uuid.UUID) error {
				if at == 0 {
					b.do()
				}
				authors = append(authors, "the first")
				return nil
			})
			p, _ := mem.Projection(t.Context(), got.IncidentID)
			well, _ := r.svc.d.Gazetteer.Landmark("w01_well")
			if err != nil || !errors.Is(otherErr, ErrEnteredDifferently) || !slices.Equal(authors, []string{"the first"}) ||
				p.AgeBand != first.AgeBand || p.SpecificDanger != "yes" || p.Zone == nil || *p.Zone != (incident.Zone{Col: well.Cell.Col, Row: well.Cell.Row}) {
				t.Errorf("another %s, before answer %d: %v and %v, entered by %v, the case is %+v", what, at, err, otherErr, authors, p)
			}
		}
	}
}

// betweenAnswers does something once, just before the at-th answer is stored.
type betweenAnswers struct {
	*memIncidents
	at, n int
	do    func()
}

func (b *betweenAnswers) AppendBatch(ctx context.Context, ps []incident.AppendParams) ([]incident.Appended, error) {
	if b.n++; b.n == b.at {
		b.do()
	}
	return b.memIncidents.AppendBatch(ctx, ps)
}

// A case that was entered while dispatch ran is sent again after dispatch was
// suspended. Its responders have been alerted: nobody says otherwise, and nobody
// is rung about it.
func TestARepeatedEntrySaysWhatBecameOfItsOwnCase(t *testing.T) {
	for _, alerted := range []bool{true, false} {
		r := newRig(t, nil, nil)
		e := entry(t)
		got, err := r.svc.Enter(t.Context(), e, (&recorder{inc: r.inc}).record)
		if err != nil || got.Suspended {
			t.Fatalf("entered: %+v, %v", got, err)
		}
		if alerted {
			if _, err := r.inc.Append(t.Context(), incident.AppendParams{IncidentID: got.IncidentID, Type: incident.EvAlertIssued,
				Payload: json.RawMessage(`{"alert":"0195f3a2-7c1e-7d4b-9a10-0000000000a1","responder":"0195f3a2-7c1e-7d4b-9a10-0000000000b1","role":"vht","ring":1,"wave":1}`), ActorKind: incident.ActorSystem, IdemKey: "alert"}); err != nil {
				t.Fatal(err)
			}
		}
		r.suspension.on.Store(true)
		again, err := r.svc.Enter(t.Context(), e, (&recorder{inc: r.inc}).record)
		if err != nil || again.Suspended == alerted || (len(r.reasons(t, got.IncidentID)) == 0) != alerted {
			t.Errorf("alerted %v: %+v, %v, escalations %v", alerted, again, err, r.reasons(t, got.IncidentID))
		}
	}
}

// Whichever write fails, and whether or not it took effect, sending the entry
// again ends in the case that an undisturbed entry gives.
func TestAnEntryThatFailedIsCompletedByItsRepeat(t *testing.T) {
	want := func() []incident.EventType {
		r := newRig(t, nil, nil)
		e := entry(t)
		e.Landmark, e.LandmarkText = incident.LandmarkOther, "the well"
		if _, err := r.svc.Enter(context.Background(), e, (&recorder{inc: r.inc}).record); err != nil {
			t.Fatal(err)
		}
		return kinds(r.inc.allEvents())
	}()
	failed := 0
	for _, after := range []bool{false, true} {
		for at := 1; at <= 20; at++ {
			mem := newMemIncidents()
			f := &faultyIncidents{memIncidents: mem, failAt: at, after: after}
			r := newRigWith(t, f, mem, nil, nil, 7)
			e := entry(t)
			e.Landmark, e.LandmarkText = incident.LandmarkOther, "the well"
			_, err := r.svc.Enter(context.Background(), e, (&recorder{inc: mem}).record)
			if err != nil {
				failed++
				if _, err = r.svc.Enter(context.Background(), e, (&recorder{inc: mem}).record); err != nil {
					t.Fatalf("write %d (after %v): the repeat failed: %v", at, after, err)
				}
			}
			if got := kinds(mem.allEvents()); !slices.Equal(got, want) || len(mem.sessions) != 1 || len(mem.idents) != 1 {
				t.Errorf("write %d (after %v): %v, want %v", at, after, got, want)
			}
		}
	}
	if failed < 20 {
		t.Errorf("only %d writes failed: the sweep does not reach every write", failed)
	}
}

// A coordinator knows of a red case only if they finished its entry. One that the
// sweeper finishes rings the coordinator line, as any other does.
func TestARedCaseThatNobodyFinishedEnteringRingsTheCoordinator(t *testing.T) {
	mem := newMemIncidents()
	r := redRigWith(t, &faultyIncidents{memIncidents: mem, failType: incident.EvDispatchReady}, mem, 7, true)
	if _, err := r.svc.Enter(t.Context(), entry(t), (&recorder{inc: mem}).record); err == nil {
		t.Fatal("the entry did not fail")
	}
	id := r.inc.allEvents()[0].IncidentID
	if p, _ := r.inc.Projection(t.Context(), id); p.T[2] != nil || p.Severity != incident.SevRed || p.Escalated {
		t.Fatalf("after the failure: %+v", p)
	}
	if ok, err := r.svc.CatchUp(t.Context(), id); err != nil || !ok || !slices.Equal(r.reasons(t, id), []string{incident.ReasonRedReport}) {
		t.Errorf("the sweeper: %v, %v, escalations %v", ok, err, r.reasons(t, id))
	}
}

// 912 gives the number of somebody who then calls Sauti, while the case is entered
// or after its entry stopped. They make a report of their own, and answer for
// themselves. The two become one at dispatch.
func TestACallerDoesNotGoOnWithACaseThat912PhonedIn(t *testing.T) {
	mem := newMemIncidents()
	b := &betweenAnswers{memIncidents: mem, at: 4}
	r := newRigWith(t, b, mem, nil, nil, 7)
	var c *caller
	b.do = func() {
		c = r.dial(t, "S1", "0772123456")
		if sc := c.send(""); sc.End {
			t.Errorf("the caller hears %+v", sc)
		}
	}
	got, err := r.svc.Enter(t.Context(), entry(t), (&recorder{inc: mem}).record)
	if err != nil {
		t.Fatal(err)
	}
	if c.incidentID() == got.IncidentID {
		t.Fatal("the caller goes on with the case that 912 phoned in")
	}
	for _, in := range redAnswers {
		c.send(in)
	}
	if p := c.projection(); p.MergedInto == nil || *p.MergedInto != got.IncidentID {
		t.Errorf("the two are not one: %+v", p)
	}
}

// Without a record of who entered it, the case gets no answer.
func TestACaseIsNotAnsweredBeforeItsAuthorIsRecorded(t *testing.T) {
	r := newRig(t, nil, nil)
	rec := &recorder{inc: r.inc, err: errInjected}
	e := entry(t)
	if _, err := r.svc.Enter(context.Background(), e, rec.record); !errors.Is(err, errInjected) {
		t.Fatalf("err = %v", err)
	}
	if n := len(r.inc.allEvents()); n != 1 {
		t.Errorf("%d events, want only the start", n)
	}
	rec.err = nil
	if got, err := r.svc.Enter(context.Background(), e, rec.record); err != nil || got.Severity != incident.SevRed {
		t.Errorf("the repeat: %+v, %v", got, err)
	}
}

// The form offers every answer that Enter takes, and no other.
func TestEveryAnswerOnTheFormIsTaken(t *testing.T) {
	r := newRig(t, nil, nil)
	f := r.svc.EntryForm()
	if len(f.SpecificDanger) != len(f.Category.Options)*len(f.AgeBand.Options) || len(f.Landmark) != len(f.Ward.Options) {
		t.Fatalf("%d danger questions, %d lists of places", len(f.SpecificDanger), len(f.Landmark))
	}
	try := func(e Entry) {
		t.Helper()
		if _, err := r.svc.Enter(context.Background(), e, (&recorder{inc: r.inc}).record); err != nil {
			t.Errorf("%+v: %v", e, err)
		}
	}
	for _, q := range f.SpecificDanger {
		if q.Prompt.Text == "" {
			t.Errorf("%s, %s: no question", q.Category, q.AgeBand)
		}
		for _, o := range q.Prompt.Options {
			e := entry(t)
			e.Category, e.AgeBand, e.SpecificDanger = q.Category, q.AgeBand, o.Value
			try(e)
		}
	}
	for _, places := range f.Landmark {
		for _, o := range places.Options {
			e := entry(t)
			if e.Ward, e.Landmark = places.Key, o.Value; o.Value == incident.LandmarkOther {
				e.LandmarkText = "the well"
			}
			try(e)
		}
	}
	for _, o := range f.Danger.Options {
		for _, l := range f.Language.Options {
			e := entry(t)
			e.Danger, e.Language = o.Value, l.Value
			try(e)
		}
	}
}

func kinds(evs []incident.Event) []incident.EventType {
	out := make([]incident.EventType, len(evs))
	for i, e := range evs {
		out[i] = e.Type
	}
	return out
}
