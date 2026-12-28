package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/pii"
)

type voiceCall struct {
	t    *testing.T
	r    *rig
	call IVRCall
	last Prompt
}

func (r *rig) callIVR(t *testing.T, callID, number string) *voiceCall {
	t.Helper()
	var p pii.Phone
	if number != "" {
		var err error
		if p, err = pii.ParsePhone(number); err != nil {
			t.Fatal(err)
		}
	}
	turn, err := r.svc.StartIVR(context.Background(), callID, p)
	if err != nil {
		t.Fatal(err)
	}
	return &voiceCall{t: t, r: r, call: turn.Call, last: turn.Prompt}
}

func (v *voiceCall) press(input string) Prompt {
	v.t.Helper()
	turn, err := v.r.svc.AnswerIVR(context.Background(), v.call, input)
	if err != nil {
		v.t.Fatalf("AnswerIVR(%s, %q): %v", v.call.Shown, input, err)
	}
	v.call, v.last = turn.Call, turn.Prompt
	return turn.Prompt
}

func (v *voiceCall) projection() incident.Projection {
	v.t.Helper()
	p, err := v.r.inc.Projection(context.Background(), v.call.IncidentID)
	if err != nil {
		v.t.Fatal(err)
	}
	return p
}

// The voice channel is functionally identical (Guide §4): the same eight
// screens, answered on the keypad, the same events and T2.
func TestIVRWalksEightScreens(t *testing.T) {
	r := newRig(t, nil, nil)
	v := r.callIVR(t, "call-1", "+256772123456")
	if v.last.Kind != KindLanguage {
		t.Fatalf("first prompt %s", v.last.Kind)
	}
	for _, d := range []string{"1", "2", "4", "3", "2", "1", "2"} {
		if pr := v.press(d); pr.End {
			t.Fatalf("ended at %q", d)
		}
	}
	done := v.press("1")
	p := v.projection()
	if !done.End || done.Kind != KindComplete || p.Channel != string(incident.ChannelIVR) || p.Severity != incident.SevYellow ||
		p.LastScreen != 8 || p.T[2] == nil || p.LocationQuality != incident.QualityLandmark {
		t.Fatalf("closing %+v, projection %+v", done, p)
	}
}

// "Another landmark" on the keypad has no free text: the incident is located
// at ward level and flagged for a location call-back (Build Prompt §10.2).
func TestIVRAnotherLandmarkNeedsCallback(t *testing.T) {
	r := newRig(t, nil, nil)
	v := r.callIVR(t, "call-1", "+256772123456")
	for _, d := range []string{"1", "2", "1", "3", "2", "1"} {
		v.press(d)
	}
	if pr := v.press("6"); pr.Kind != KindCallback {
		t.Fatalf("after another landmark: %s (no free text on voice)", pr.Kind)
	}
	p := v.projection()
	if p.Landmark != incident.LandmarkOther || p.LocationQuality != incident.QualityWard ||
		!slices.Contains(p.Flags, FlagNeedsLocationCallback) || p.T[2] == nil {
		t.Fatalf("projection = %+v", p)
	}
}

// reasons are the escalations of an incident, in order.
func (r *rig) reasons(t *testing.T, id uuid.UUID) (out []string) {
	t.Helper()
	r.inc.mu.Lock()
	defer r.inc.mu.Unlock()
	for _, e := range r.inc.events[id] {
		if e.Type == incident.EvEscalated {
			reason, _, err := incident.ParseEscalated(e.Payload)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, reason)
		}
	}
	return out
}

// The answers of a red report up to its landmark: English, danger, trauma, an
// adult, a danger sign, the first ward, its first landmark.
var redAnswers = []string{"1", "1", "1", "3", "1", "1", "1"}

// ADR-0073: with red_to_coordinator on, a red caller goes to a coordinator once
// the place is known. The report is then complete: the number that the call
// shows is kept without a question, T2 is recorded, and the coordinator line
// has been told. Off, nothing changes.
func TestARedCallerIsPutThroughOnceThePlaceIsKnown(t *testing.T) {
	for _, trigger := range []int{7, 8} {
		for _, on := range []bool{true, false} {
			r := redRig(t, trigger, on)
			v := r.callIVR(t, "call-1", "+256772123456")
			var turn IVRTurn
			for i, d := range redAnswers {
				var err error
				if turn, err = r.svc.AnswerIVR(t.Context(), v.call, d); err != nil {
					t.Fatal(err)
				}
				if v.call = turn.Call; turn.PutThrough && i < len(redAnswers)-1 {
					t.Fatalf("put through after answer %d, before the place is known", i+1)
				}
			}
			p := v.projection()
			if p.Severity != incident.SevRed {
				t.Fatalf("the answers are not red: %+v", p)
			}
			if !on {
				if turn.PutThrough || turn.Prompt.Kind != KindCallback || len(r.reasons(t, p.ID)) != 0 {
					t.Errorf("trigger %d, off: %+v, escalations %v", trigger, turn, r.reasons(t, p.ID))
				}
				continue
			}
			if !turn.PutThrough || turn.Prompt.Kind != KindComplete || p.LastScreen != 8 || p.T[2] == nil ||
				!slices.Equal(r.reasons(t, p.ID), []string{incident.ReasonRedReport}) {
				t.Errorf("trigger %d, on: %+v, projection %+v, escalations %v", trigger, turn, p, r.reasons(t, p.ID))
			}
			// Nobody answered: the caller hears what every other caller hears.
			if pr, err := r.svc.Unanswered(t.Context(), "call-1"); err != nil || pr.Kind != KindComplete || pr.Reference != p.Reference.Spoken() {
				t.Errorf("trigger %d: closing %+v, %v", trigger, pr, err)
			}
		}
	}
}

// A red caller whose number is withheld says a number first: nobody could call
// them back.
func TestARedCallerWithAWithheldNumberSaysOneFirst(t *testing.T) {
	r := redRig(t, 7, true)
	v := r.callIVR(t, "call-1", "")
	for _, d := range redAnswers {
		v.press(d)
	}
	if v.last.Kind != KindCallback {
		t.Fatalf("after the place: %s", v.last.Kind)
	}
	turn, err := r.svc.AnswerIVR(t.Context(), v.call, "0772999888")
	if err != nil || !turn.PutThrough {
		t.Errorf("after the number: %+v, %v", turn, err)
	}
}

func TestACallerWhoIsNotRedIsNotPutThrough(t *testing.T) {
	r := redRig(t, 7, true)
	v := r.callIVR(t, "call-1", "+256772123456")
	var turn IVRTurn
	for _, d := range []string{"1", "2", "4", "3", "2", "1", "2", "1"} {
		var err error
		if turn, err = r.svc.AnswerIVR(t.Context(), v.call, d); err != nil {
			t.Fatal(err)
		}
		v.call = turn.Call
	}
	if p := v.projection(); turn.PutThrough || !turn.Prompt.End || len(r.reasons(t, p.ID)) != 0 {
		t.Errorf("%s: %+v, escalations %v", p.Severity, turn, r.reasons(t, p.ID))
	}
}

// A red USSD report rings the coordinator line when its place is known. A second
// red report of the same case joins it and rings nobody again, and a red report
// that joins a case of a lower severity takes its ring with it.
func TestARedReportRingsTheCoordinatorOnce(t *testing.T) {
	r := redRig(t, 7, true)
	first := r.callIVR(t, "call-1", "+256772123456")
	for _, d := range redAnswers {
		first.press(d)
	}
	second := r.callIVR(t, "call-2", "+256772123457")
	for _, d := range redAnswers {
		second.press(d)
	}
	if p := second.projection(); p.MergedInto == nil || *p.MergedInto != first.call.IncidentID {
		t.Fatalf("the second report did not join the first: %+v", p)
	}
	if got := r.reasons(t, first.call.IncidentID); !slices.Equal(got, []string{incident.ReasonRedReport}) {
		t.Errorf("escalations of the case: %v", got)
	}

	yellow := cand("trauma", here, base, base.Add(time.Minute))
	yellow.Severity = incident.SevYellow
	pair := []EscalationPair{{Reason: incident.ReasonRedReport}}
	c := call("trauma", here, base.Add(2*time.Minute))
	c.Severity = incident.SevRed
	if got, err := Consequences(c, yellow, pair); err != nil || !slices.Equal(got.Escalate, pair) || got.Raise == nil {
		t.Errorf("a red report that joins a yellow case: %+v, %v", got, err)
	}
}

// The ring and dispatch do not wait for each other. If the store refuses one of
// them, the other is recorded all the same, and the next step makes it good. A
// caller goes on without the ring, but not without dispatch.
func TestTheRingAndDispatchDoNotWaitForEachOther(t *testing.T) {
	for name, tc := range map[string]struct {
		ring bool // refused: the ring, or else T2
		t2   bool // after the failure
		told []string
	}{
		"the ring is refused": {ring: true, t2: true},
		"T2 is refused":       {told: []string{incident.ReasonRedReport}},
	} {
		mem := newMemIncidents()
		f := &refuseEscalation{memIncidents: mem, refuse: tc.ring}
		faulty := &faultyIncidents{memIncidents: mem}
		var inc Incidents = f
		if !tc.ring {
			faulty.failType, inc = incident.EvDispatchReady, faulty
		}
		r := redRigWith(t, inc, mem, 7, true)
		v := r.callIVR(t, "call-1", "+256772123456")
		for _, d := range redAnswers[:6] {
			v.press(d)
		}
		if turn, err := r.svc.AnswerIVR(t.Context(), v.call, redAnswers[6]); (err == nil) != tc.ring || turn.PutThrough != tc.ring {
			t.Fatalf("%s: %+v, %v", name, turn, err)
		}
		if p := v.projection(); (p.T[2] != nil) != tc.t2 || !slices.Equal(r.reasons(t, p.ID), tc.told) {
			t.Errorf("%s: T2 %v, escalations %v", name, p.T[2], r.reasons(t, p.ID))
		}
		f.refuse = false
		for range 2 {
			if ok, err := r.svc.CatchUp(t.Context(), v.call.IncidentID); err != nil || !ok ||
				!slices.Equal(r.reasons(t, v.call.IncidentID), []string{incident.ReasonRedReport}) {
				t.Errorf("%s, after the repair: %v %v, escalations %v", name, ok, err, r.reasons(t, v.call.IncidentID))
			}
		}
	}
}

// Dispatch may wait for the last screen (dispatch.trigger_screen: 8). The
// coordinator does not: the line rings once the place is known.
func TestTheCoordinatorIsRungBeforeTheLastQuestion(t *testing.T) {
	for _, refused := range []bool{false, true} { // the store does not take the ring at first
		mem := newMemIncidents()
		f := &refuseEscalation{memIncidents: mem, refuse: refused}
		r := redRigWith(t, f, mem, 8, true)
		v := r.callIVR(t, "call-1", "") // withheld, so one question is left
		for i, d := range redAnswers {
			if v.press(d); len(r.reasons(t, v.call.IncidentID)) != 0 && i < len(redAnswers)-1 {
				t.Fatalf("rung after answer %d, before the place is known", i+1)
			}
		}
		if p := v.projection(); p.T[2] != nil || slices.Equal(r.reasons(t, p.ID), []string{incident.ReasonRedReport}) == refused {
			t.Errorf("refused %v: T2 %v, escalations %v", refused, p.T[2], r.reasons(t, p.ID))
		}
		if v.last.Kind != KindCallback {
			t.Fatalf("refused %v: the caller hears %s, and not the last question", refused, v.last.Kind)
		}
		f.refuse = false
		v.press("0772999888")
		if p := v.projection(); p.T[2] == nil || !slices.Equal(r.reasons(t, p.ID), []string{incident.ReasonRedReport}) {
			t.Errorf("refused %v, at the end: T2 %v, escalations %v", refused, p.T[2], r.reasons(t, p.ID))
		}
	}
}

// ADR-0073: a caller whose report has joined another hears the closing message of
// their own, also while the other one still waits for its last answer.
func TestACallerWhoseReportHasJoinedHearsTheirOwnClosingMessage(t *testing.T) {
	r := redRig(t, 7, true)
	first := r.dial(t, "S1", "0772123456") // dispatched, and not asked yet where to call back
	first.send("")
	for _, d := range redAnswers {
		first.send(d)
	}
	r.inc.now = r.inc.now.Add(time.Minute)
	v := r.callIVR(t, "call-1", "+256772999888")
	for _, d := range redAnswers {
		v.press(d)
	}
	p := v.projection()
	if p.MergedInto == nil || *p.MergedInto != first.incidentID() || first.projection().LastScreen == 8 {
		t.Fatalf("the reports are not as meant: %+v and %+v", p, first.projection())
	}
	pr, err := r.svc.Unanswered(t.Context(), "call-1")
	if err != nil || !pr.End || pr.Kind != KindComplete || pr.Reference != p.Reference.Spoken() {
		t.Errorf("the caller hears %+v, %v, want the reference %s", pr, err, p.Reference)
	}
}

// A case that a coordinator entered is red and has rung nobody. The first red
// report that joins it rings, also if the store refuses that at first, and the
// next one does not.
func TestARedReportRingsForTheRedCaseThatItJoins(t *testing.T) {
	for _, trigger := range []int{7, 8} {
		mem := newMemIncidents()
		f := &refuseEscalation{memIncidents: mem}
		r := redRigWith(t, f, mem, trigger, true)
		e, err := r.svc.Enter(t.Context(), entry(t), (&recorder{inc: r.inc}).record)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.reasons(t, e.IncidentID); len(got) != 0 {
			t.Fatalf("the entry rang: %v", got)
		}
		for i, number := range []string{"+256772999888", "+256772999777"} {
			v := r.callIVR(t, "call-"+number, number)
			for _, d := range redAnswers[:len(redAnswers)-1] {
				v.press(d)
			}
			f.refuse = i == 0 && trigger == 7
			if _, err := r.svc.AnswerIVR(t.Context(), v.call, redAnswers[len(redAnswers)-1]); err != nil {
				t.Fatal(err)
			}
			if p := v.projection(); p.MergedInto == nil || *p.MergedInto != e.IncidentID {
				t.Fatalf("report %d did not join the case: %+v", i+1, p)
			}
			f.refuse = false
			if _, err := r.svc.CatchUp(t.Context(), v.call.IncidentID); err != nil {
				t.Fatal(err)
			}
			if got := r.reasons(t, e.IncidentID); !slices.Equal(got, []string{incident.ReasonRedReport}) {
				t.Errorf("trigger %d, after report %d: %v", trigger, i+1, got)
			}
		}
	}
}

// A coordinator enters a red case, and it joins the report that a caller has not
// finished. That makes the report red, but the caller has said nothing red: their
// next answer tells the coordinator nothing that they do not know.
func TestACallersReportThatAnEntryMadeRedRingsNobody(t *testing.T) {
	r := redRig(t, 7, true)
	c := r.dial(t, "S1", "0772999888")
	c.send("")
	for _, in := range []string{"1", "2", "1", "3", "2", "1", "1"} {
		c.send(in)
	}
	r.inc.now = r.inc.now.Add(time.Minute)
	e, err := r.svc.Enter(t.Context(), entry(t), (&recorder{inc: r.inc}).record)
	if err != nil {
		t.Fatal(err)
	}
	if p := c.projection(); e.IncidentID != p.ID || p.Severity != incident.SevRed || p.LastScreen != 7 {
		t.Fatalf("the entry did not make the caller's report red: %+v", p)
	}
	c.send("1")
	if p := c.projection(); p.LastScreen != 8 || len(r.reasons(t, p.ID)) != 0 {
		t.Errorf("after the last answer at screen %d: %v", p.LastScreen, r.reasons(t, p.ID))
	}
}

// On the voice line that caller answers the last question and hears the closing
// message, like everybody whose own report is not red.
func TestACallerWhoseReportAnEntryMadeRedIsNotPutThrough(t *testing.T) {
	r := redRig(t, 7, true)
	v := r.callIVR(t, "call-1", "+256772999888")
	for _, d := range []string{"1", "2", "1", "3", "2", "1", "1"} {
		v.press(d)
	}
	r.inc.now = r.inc.now.Add(time.Minute)
	if _, err := r.svc.Enter(t.Context(), entry(t), (&recorder{inc: r.inc}).record); err != nil {
		t.Fatal(err)
	}
	if p := v.projection(); p.Severity != incident.SevRed || v.last.Kind != KindCallback {
		t.Fatalf("the entry did not make the caller's report red: %+v, last prompt %s", p, v.last.Kind)
	}
	turn, err := r.svc.AnswerIVR(t.Context(), v.call, "1")
	if err != nil || turn.PutThrough || turn.Prompt.Kind != KindComplete || len(r.reasons(t, v.projection().ID)) != 0 {
		t.Errorf("after the last answer: %+v, %v, escalations %v", turn, err, r.reasons(t, v.projection().ID))
	}
}

// A call that was put through comes back to an ivr-controller from before
// ADR-0073, for which it is a call like any other. The report is complete, so the
// caller hears the closing message there too.
func TestAnEarlierVersionSaysTheClosingMessageOfACallThatComesBack(t *testing.T) {
	r := redRig(t, 7, true)
	v := r.callIVR(t, "call-1", "+256772123456")
	for _, d := range redAnswers {
		v.press(d)
	}
	r.svc.d.RedToCoordinator = false
	p := v.projection()
	turn, err := r.svc.StartIVR(t.Context(), "call-1", phone(t, "0772123456"))
	if err != nil || turn.PutThrough || turn.Prompt.Kind != KindComplete || !turn.Prompt.End || turn.Prompt.Reference != p.Reference.Spoken() || turn.Call.IncidentID != p.ID {
		t.Errorf("the caller hears %+v, %v", turn, err)
	}
}

// A store that does not answer about the ring takes no more than half of the time
// that the caller has left, so that they can go on.
func TestARingThatHangsLeavesTheCallerTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mem := newMemIncidents()
		r := redRigWith(t, &refuseEscalation{memIncidents: mem, hang: true}, mem, 7, true)
		v := r.callIVR(t, "call-1", "+256772123456")
		for _, d := range redAnswers[:6] {
			v.press(d)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		turn, err := r.svc.AnswerIVR(ctx, v.call, redAnswers[6])
		if err != nil || !turn.PutThrough || ctx.Err() != nil {
			t.Errorf("%+v, %v, the caller's time: %v", turn, err, ctx.Err())
		}
	})
}

// Whether a caller goes to a coordinator is a question beside the report. A store
// that does not answer it costs nobody the next prompt, also if it hangs: the
// call goes on as with the flag off, and the next step asks again. If it is the last
// step that gets no answer, the caller has the reference, and is not put through.
func TestTheCallGoesOnIfTheStoreDoesNotSayWhetherItIsRed(t *testing.T) {
	for _, hang := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r := redRig(t, 7, true)
			f := &silentReader{Reader: r.svc.d.Reader, hang: hang}
			r.svc.d.Reader = f
			v := r.callIVR(t, "call-1", "+256772123456")
			answer := func(d string) IVRTurn {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				turn, err := r.svc.AnswerIVR(ctx, v.call, d)
				if err != nil || ctx.Err() != nil {
					t.Fatalf("hang %v, answer %s: %v, the caller's time: %v", hang, d, err, ctx.Err())
				}
				v.call = turn.Call
				return turn
			}
			// The last look at the report in a step is the one for this question.
			f.reads = 0
			answer(redAnswers[0])
			f.reads, f.failAt = 0, f.reads
			if turn := answer(redAnswers[1]); turn.PutThrough || turn.Prompt.Kind != KindCategory || f.reads < f.failAt {
				t.Errorf("hang %v: %+v after %d reads, want the next question", hang, turn, f.reads)
			}
			f.failAt = 0
			for _, d := range redAnswers[2:6] {
				answer(d)
			}
			f.failRed = true
			if turn := answer(redAnswers[6]); turn.PutThrough || turn.Prompt.Kind != KindCallback {
				t.Errorf("hang %v: %+v, want the last question", hang, turn)
			}
			before := v.call
			f.failRed = false
			if turn := answer("1"); !turn.PutThrough || !slices.Equal(r.reasons(t, v.call.IncidentID), []string{incident.ReasonRedReport}) {
				t.Errorf("hang %v: %+v, escalations %v, want a coordinator", hang, turn, r.reasons(t, v.call.IncidentID))
			}
			// The same step once more, as if its answer were lost.
			v.call, f.failRed = before, true
			if turn := answer("1"); turn.PutThrough || !turn.Prompt.End || turn.Prompt.Kind != KindComplete || turn.Prompt.Reference == "" {
				t.Errorf("hang %v, at the last step: %+v, want the closing message", hang, turn)
			}
		})
	}
}

// The coordinator hears of a red caller whom the last step did not put through.
func TestAFailedLastStepStillRingsTheCoordinator(t *testing.T) {
	r := redRig(t, 7, true)
	f := &silentReader{Reader: r.svc.d.Reader}
	r.svc.d.Reader = f
	v := r.callIVR(t, "call-1", "+256772123456")
	for _, d := range redAnswers {
		f.failRed = d == redAnswers[len(redAnswers)-1] && v.last.Kind == KindLandmark
		v.press(d)
	}
	v.press("1")
	if v.last.Kind != KindComplete || len(r.reasons(t, v.call.IncidentID)) != 0 {
		t.Fatalf("the caller hears %s, escalations %v", v.last.Kind, r.reasons(t, v.call.IncidentID))
	}
	f.failRed = false
	if _, err := r.svc.CatchUp(t.Context(), v.call.IncidentID); err != nil || !slices.Equal(r.reasons(t, v.call.IncidentID), []string{incident.ReasonRedReport}) {
		t.Errorf("escalations %v, %v", r.reasons(t, v.call.IncidentID), err)
	}
}

// silentReader is a store that does not answer the failAt-th look at a report, nor,
// while failRed is set, whether one is red.
type silentReader struct {
	Reader
	reads, failAt int
	failRed, hang bool
}

func (f *silentReader) silent(ctx context.Context) error {
	if f.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return errors.New("store down")
}

func (f *silentReader) Projection(ctx context.Context, id uuid.UUID) (incident.Projection, error) {
	if f.reads++; f.reads == f.failAt {
		return incident.Projection{}, f.silent(ctx)
	}
	return f.Reader.Projection(ctx, id)
}

func (f *silentReader) ClassifiedRed(ctx context.Context, id uuid.UUID) (bool, error) {
	if f.failRed {
		return false, f.silent(ctx)
	}
	return f.Reader.ClassifiedRed(ctx, id)
}

// refuseEscalation is a store that refuses escalations while refuse is set, or
// does not answer while hang is.
type refuseEscalation struct {
	*memIncidents
	refuse, hang bool
}

func (f *refuseEscalation) Append(ctx context.Context, a incident.AppendParams) (incident.Appended, error) {
	if f.hang && a.Type == incident.EvEscalated {
		<-ctx.Done()
		return incident.Appended{}, ctx.Err()
	}
	if f.refuse && a.Type == incident.EvEscalated {
		return incident.Appended{}, errors.New("store down")
	}
	return f.memIncidents.Append(ctx, a)
}

func redRig(t *testing.T, trigger int, on bool) *rig {
	t.Helper()
	mem := newMemIncidents()
	return redRigWith(t, mem, mem, trigger, on)
}

func redRigWith(t *testing.T, inc Incidents, mem *memIncidents, trigger int, on bool) *rig {
	t.Helper()
	r := newRigWith(t, inc, mem, nil, nil, trigger)
	r.svc.d.RedToCoordinator = on
	return r
}

// A withheld number is treated as unknown: the IVR asks for a callback
// number, and dispatch proceeds on location (Build Prompt §10.2).
func TestIVRWithheldAsksCallback(t *testing.T) {
	r := newRig(t, nil, nil)
	v := r.callIVR(t, "call-1", "")
	for _, d := range []string{"1", "2", "1", "3", "2", "1", "1"} {
		v.press(d)
	}
	if v.last.Kind != KindCallback || len(v.last.Options) != 0 {
		t.Fatalf("withheld callback prompt = %+v", v.last)
	}
	if pr := v.press("1"); pr.Kind != KindCallback || pr.Notice == "" {
		t.Fatalf("'this number' without a number: %+v", pr)
	}
	if pr := v.press("0772999888"); !pr.End {
		t.Fatalf("typed number: %+v", pr)
	}
	if p := v.projection(); p.LastScreen != 8 || p.T[2] == nil {
		t.Fatalf("projection = %+v", p)
	}
}

// Scenario 5 (IVR part): a USSD session drops at screen 6; the caller rings
// the voice line within 10 minutes and finishes there: one incident.
func TestIVRResumesUSSDIncident(t *testing.T) {
	r := newRig(t, nil, nil)
	c := r.dial(t, "S1", "0772123456")
	c.send("")
	for _, in := range []string{"1", "2", "1", "3", "2"} {
		c.send(in)
	}
	r.inc.now = r.inc.now.Add(4 * time.Minute)
	v := r.callIVR(t, "call-9", "+256772123456")
	if v.call.IncidentID != c.incidentID() || v.last.Kind != KindWard {
		t.Fatalf("voice call: incident %s (USSD %s), prompt %s", v.call.IncidentID, c.incidentID(), v.last.Kind)
	}
	v.press("1")
	v.press("1")
	if done := v.press("1"); !done.End {
		t.Fatalf("closing = %+v", done)
	}
	if p := v.projection(); p.LastScreen != 8 || p.T[2] == nil {
		t.Fatalf("projection = %+v", p)
	}
}

// A repeated DTMF event (a re-delivered or double-pressed key on the same
// prompt) never records the answer twice.
func TestIVRRepeatedInputIsIdempotent(t *testing.T) {
	r := newRig(t, nil, nil)
	v := r.callIVR(t, "call-1", "+256772123456")
	before := v.call
	v.press("1")
	n := len(r.inc.allEvents())
	if _, err := r.svc.AnswerIVR(context.Background(), before, "1"); err != nil {
		t.Fatal(err)
	}
	if len(r.inc.allEvents()) != n {
		t.Fatalf("events %d → %d on a repeated answer", n, len(r.inc.allEvents()))
	}
}

// A voice hand-over records one escalation for the call, however often the
// controller asks (a retry after a failed Continue), so the coordinator line
// rings even if the dialplan's transfer fails. The call carries the
// reference the coordinator is shown.
func TestHandOverEscalatesOncePerCall(t *testing.T) {
	r := newRig(t, nil, nil)
	v := r.callIVR(t, "call-1", "+256772123456")
	v.press("1")
	if _, err := incident.ParseReference(string(v.call.Reference)); err != nil {
		t.Fatalf("call reference %q: %v", v.call.Reference, err)
	}
	for range 2 {
		if err := r.svc.HandOver(context.Background(), v.call, incident.ReasonVoiceHandedOver); err != nil {
			t.Fatal(err)
		}
	}
	var reasons []string
	for _, e := range r.inc.allEvents() {
		if e.Type == incident.EvEscalated {
			reasons = append(reasons, string(e.Payload))
		}
	}
	if !slices.Equal(reasons, []string{`{"reason":"voice_handed_over"}`}) {
		t.Fatalf("escalations %v", reasons)
	}
	if !v.projection().Escalated {
		t.Fatal("incident not escalated")
	}
	// A call with no incident (intake never opened one) has nothing to escalate.
	if err := r.svc.HandOver(context.Background(), IVRCall{CallID: "call-2"}, incident.ReasonVoiceHandedOver); err != nil {
		t.Fatal(err)
	}
}

// Task 1.2 amendment: a call adopted after a restart carries only its call
// ID (the channel). HandOver finds its incident from the call's voice
// session; a call with no session has nothing to escalate.
func TestHandOverFindsTheIncidentByCallID(t *testing.T) {
	r := newRig(t, nil, nil)
	v := r.callIVR(t, "ch9", "+256772123456")
	if err := r.svc.HandOver(context.Background(), IVRCall{CallID: "ch9"}, incident.ReasonVoiceHandedOver); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.HandOver(context.Background(), IVRCall{CallID: "nobody"}, incident.ReasonVoiceHandedOver); err != nil {
		t.Fatal(err)
	}
	var on []string
	for _, e := range r.inc.allEvents() {
		if e.Type == incident.EvEscalated {
			on = append(on, e.IncidentID.String())
		}
	}
	if !slices.Equal(on, []string{v.call.IncidentID.String()}) {
		t.Fatalf("escalations on %v, want one on %s", on, v.call.IncidentID)
	}
}

// PR #14 review: a call merged into another incident has nothing to ring on
// its own (a merged incident takes no escalation); its hand-over escalates
// the survivor, where the emergency is now handled.
func TestHandOverEscalatesTheSurvivorOfAMergedCall(t *testing.T) {
	r := newRig(t, nil, nil)
	a := r.dial(t, "S1", "0772123456")
	a.send("")
	for _, in := range []string{"1", "2", "1", "3", "2", "1", "1"} {
		a.send(in)
	}
	r.inc.now = r.inc.now.Add(time.Minute)
	b := r.dial(t, "S2", "0772000111")
	b.send("")
	for _, in := range []string{"1", "2", "1", "3", "2", "1", "1"} {
		b.send(in)
	}
	if b.projection().State != incident.StateMerged {
		t.Fatalf("not merged: %+v", b.projection())
	}
	if err := r.svc.HandOver(context.Background(), IVRCall{CallID: "x", IncidentID: b.incidentID()}, incident.ReasonVoiceHandedOver); err != nil {
		t.Fatal(err)
	}
	var on []string
	for _, e := range r.inc.allEvents() {
		if e.Type == incident.EvEscalated {
			on = append(on, e.IncidentID.String())
		}
	}
	if !slices.Equal(on, []string{a.incidentID().String()}) {
		t.Fatalf("escalations on %v, want one on the survivor %s", on, a.incidentID())
	}
}

// ADR-0068: the number a voice call shows can be forged. On a report that
// another session also worked on, a voice call can add answers, but "somewhere
// else" does not close the report, and it cannot send the call-back to another
// number.
func TestAVoiceCallCannotTakeASharedReportAway(t *testing.T) {
	r := newRig(t, nil, nil)
	c := r.dial(t, "S1", "0772123456")
	c.send("")
	for _, in := range []string{"1", "1", "1", "3", "1"} { // danger yes
		c.send(in)
	}
	forged := r.callIVR(t, "forged", "+256772123456")
	if forged.last.Kind != KindWard {
		t.Fatalf("the call was asked %s", forged.last.Kind)
	}
	if end := forged.press("5"); !end.End || end.Kind != KindOutOfArea {
		t.Fatalf("somewhere else: %+v", end)
	}
	p := forged.projection()
	if p.ID != c.incidentID() || p.State.Terminal() || p.Ward != "" || !slices.Contains(p.Flags, FlagOutOfArea) {
		t.Fatalf("after the forged call: %+v", p)
	}
	if got := AbandonmentEscalation(Idle{ID: p.ID, Danger: p.Danger, Ward: p.Ward, Severity: p.Severity}); got != incident.ReasonAbandonedDangerYes {
		t.Fatalf("a report left there escalates as %q", got)
	}
	// The caller goes on from their own phone, where they were.
	for _, in := range []string{"1", "1"} {
		c.send(in)
	}
	if p = c.projection(); p.T[2] == nil || p.Ward == "" {
		t.Fatalf("the caller could not go on: %+v", p)
	}
	if again := r.callIVR(t, "forged-2", "+256772123456"); again.last.Kind != KindComplete || again.projection().LastScreen != 8 {
		t.Fatalf("a call on a shared report was asked %s", again.last.Kind)
	}
	if len(r.inc.idents) != 0 {
		t.Fatalf("the number to call back changed: %v", r.inc.idents)
	}
}

// The forged call may also come first, and the caller's own session join the
// report it began. It is the sharing that counts, not who was first.
func TestAForgedCallThatCameFirstCannotTakeTheReportAway(t *testing.T) {
	t.Run("somewhere else", func(t *testing.T) {
		r := newRig(t, nil, nil)
		forged := r.callIVR(t, "forged", "+256772123456")
		for _, in := range []string{"1", "2", "1", "3", "2"} {
			forged.press(in)
		}
		c := r.dial(t, "S1", "0772123456")
		c.send("")
		if end := forged.press("5"); !end.End {
			t.Fatalf("somewhere else: %+v", end)
		}
		if p := c.projection(); p.ID != forged.call.IncidentID || p.State.Terminal() {
			t.Fatalf("the caller's report: %+v", p)
		}
		for _, in := range []string{"1", "1", "1"} {
			c.send(in)
		}
		if p := c.projection(); p.LastScreen != 8 || p.T[2] == nil {
			t.Fatalf("the caller could not finish: %+v", p)
		}
	})
	t.Run("another number", func(t *testing.T) {
		r := newRig(t, nil, nil)
		forged := r.callIVR(t, "forged", "+256772123456")
		for _, in := range []string{"1", "2", "1", "3", "2", "1", "1"} {
			forged.press(in)
		}
		if forged.last.Kind != KindCallback {
			t.Fatalf("asked %s", forged.last.Kind)
		}
		c := r.dial(t, "S1", "0772123456")
		c.send("")
		if done := forged.press("0772999888"); !done.End || len(r.inc.idents) != 0 {
			t.Fatalf("closing %+v, numbers kept %v", done, r.inc.idents)
		}
	})
}

// joinAsWeLook lets the caller's own session join between the look at how many
// sessions there are and the write that would close the report.
type joinAsWeLook struct {
	*memIncidents
	join func()
}

func (j *joinAsWeLook) SessionCount(ctx context.Context, id uuid.UUID) (int, error) {
	n, err := j.memIncidents.SessionCount(ctx, id)
	if j.join != nil {
		join := j.join
		j.join = nil
		join()
	}
	return n, err
}

func TestASessionThatJoinsAtTheLastMomentKeepsItsReport(t *testing.T) {
	r := newRig(t, nil, nil)
	forged := r.callIVR(t, "forged", "+256772123456")
	for _, in := range []string{"1", "2", "1", "3", "2"} {
		forged.press(in)
	}
	c := r.dial(t, "S1", "0772123456")
	r.svc.d.Reader = &joinAsWeLook{memIncidents: r.inc, join: func() { c.send("") }}
	if _, err := r.svc.AnswerIVR(t.Context(), forged.call, "5"); !errors.Is(err, incident.ErrVersionConflict) {
		t.Fatalf("somewhere else, as the caller joins: %v", err)
	}
	if p := c.projection(); p.ID != forged.call.IncidentID || p.State.Terminal() {
		t.Fatalf("the caller's report: %+v", p)
	}
}

// The caller says on USSD where to call them back. A voice call that shows the
// same number, and was already being asked the same, does not undo it: neither
// with a key pressed too late nor with one pressed at the same moment.
func TestAVoiceCallNeverReplacesTheNumberToCallBack(t *testing.T) {
	for name, key := range map[string]string{"this number": "1", "another number": "0772999888"} {
		t.Run(name, func(t *testing.T) {
			for when, atOnce := range map[string]bool{"too late": false, "at the same moment": true} {
				t.Run(when, func(t *testing.T) {
					r := newRig(t, nil, nil)
					forged := r.callIVR(t, "forged", "+256772123456")
					for _, in := range []string{"1", "2", "1", "3", "2", "1", "1"} {
						forged.press(in)
					}
					if forged.last.Kind != KindCallback {
						t.Fatalf("asked %s", forged.last.Kind)
					}
					c := r.dial(t, "S1", "0772123456")
					c.send("")
					ussd := func() {
						for _, in := range []string{"2", "0772555444"} {
							c.send(in)
						}
					}
					if atOnce {
						r.svc.d.Reader = &joinAsWeLook{memIncidents: r.inc, join: ussd}
					} else {
						ussd()
					}
					if end := forged.press(key); end.Kind != KindComplete {
						t.Fatalf("the voice call heard %s", end.Kind)
					}
					// The number to call back is the one that the last answer names.
					var last struct {
						IdentifierID uuid.UUID `json:"identifier_id"`
					}
					for _, e := range r.inc.events[c.incidentID()] {
						if e.Type == incident.EvScreenAnswered && strings.Contains(string(e.Payload), `"callback"`) {
							last.IdentifierID = uuid.UUID{}
							if err := json.Unmarshal(e.Payload, &last); err != nil {
								t.Fatal(err)
							}
						}
					}
					if got := r.inc.idents[last.IdentifierID]; got != "+256772555444" {
						t.Fatalf("the number to call back was replaced by %q", got)
					}
				})
			}
		})
	}
}

// A voice call alone on its report chooses where to be called, and closes a
// report from outside the area, as on USSD.
func TestACallAloneOnItsReportDecidesAsOnUSSD(t *testing.T) {
	r := newRig(t, nil, nil)
	v := r.callIVR(t, "c1", "+256772123456")
	for _, in := range []string{"1", "2", "1", "3", "2", "1", "1"} {
		v.press(in)
	}
	if v.last.Kind != KindCallback {
		t.Fatalf("asked %s", v.last.Kind)
	}
	if done := v.press("0772999888"); !done.End || len(r.inc.idents) != 1 {
		t.Fatalf("closing %+v, identifiers %v", done, r.inc.idents)
	}
	out := r.callIVR(t, "c2", "+256772123457")
	for _, in := range []string{"1", "2", "1", "3", "2", "5"} {
		out.press(in)
	}
	if p := out.projection(); p.State != incident.StateClosed {
		t.Fatalf("an own report from outside the area is %s", p.State)
	}
}

// The network vouches for the number of a USSD session, so a caller who began
// by voice and went on by USSD decides there as ever.
func TestUSSDDecidesOnASharedReport(t *testing.T) {
	r := newRig(t, nil, nil)
	v := r.callIVR(t, "c1", "+256772123456")
	for _, in := range []string{"1", "2", "1", "3", "2"} {
		v.press(in)
	}
	c := r.dial(t, "S1", "0772123456")
	c.send("")
	c.send("5")
	if p := c.projection(); p.ID != v.call.IncidentID || p.State != incident.StateClosed {
		t.Fatalf("somewhere else, by USSD: %+v", p)
	}
}
