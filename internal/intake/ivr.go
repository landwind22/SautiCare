package intake

import (
	"context"
	"errors"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/pii"
)

// IVRCall is the voice channel's per-call state, held by the IVR adapter
// for the life of the call (a voice call is one connection, unlike USSD).
type IVRCall struct {
	CallID     string
	IncidentID uuid.UUID
	Reference  incident.Reference // shown to the coordinator on a hand-over
	HasPhone   bool
	Shown      Kind // the prompt being played; the next input answers it
}

// IVRTurn is what to play next.
type IVRTurn struct {
	Call   IVRCall
	Prompt Prompt
	// PutThrough: the report is red and complete, and the caller goes to a
	// coordinator at once. Prompt is then what they hear if nobody answers
	// (red_to_coordinator; ADR-0073).
	PutThrough bool
}

func ivrSession(c IVRCall) session { return session{idem: "ivr:" + c.CallID, hasPhone: c.HasPhone} }

// StartIVR opens the incident for a voice call, or resumes the caller's
// unfinished incident from either channel (Guide §4), and returns the first
// prompt. A withheld number is unknown: it never resumes, and the callback
// screen asks for a number (Build Prompt §10.2).
func (s *Service) StartIVR(ctx context.Context, callID string, phone pii.Phone) (IVRTurn, error) {
	call := IVRCall{CallID: callID, HasPhone: !phone.IsZero()}
	opened, err := s.open(ctx, incident.ChannelIVR, callID, "", "", phone, ivrSession(call).idem+":start")
	if err != nil {
		return IVRTurn{}, err
	}
	call.IncidentID = opened.IncidentID
	// A resumed incident may lack what an earlier, failed request on either
	// channel was to record (its classification, T2): record it first.
	p, err := s.catchUp(ctx, call.IncidentID, session{})
	if err != nil {
		return IVRTurn{}, err
	}
	call.Reference = p.Reference
	pr, err := s.next(ctx, p, call.HasPhone)
	if err != nil {
		return IVRTurn{}, err
	}
	return s.play(ctx, call, pr)
}

// play is the turn that shows pr. Two calls are not asked where to call back,
// and the report keeps the number that the call shows: one that shares its
// report, and a red one, which goes to a coordinator instead (PutThrough). A red
// caller whose number is withheld is asked: nobody could call them back.
func (s *Service) play(ctx context.Context, call IVRCall, pr Prompt) (IVRTurn, error) {
	red := s.redWithPlace(ctx, call.IncidentID)
	if pr.Kind == KindCallback {
		skip := red && call.HasPhone
		var err error
		if !skip {
			if skip, err = s.shared(ctx, call.IncidentID); err != nil {
				return IVRTurn{}, err
			}
		}
		if skip {
			sess := ivrSession(call)
			if pr, err = s.answer(ctx, call.IncidentID, &sess, KindCallback, "1", true); err != nil {
				return IVRTurn{}, err
			}
		}
	}
	call.Shown = pr.Kind
	return IVRTurn{Call: call, Prompt: pr, PutThrough: red && pr.End}, nil
}

// redWithPlace reports whether the report was classified red itself and its place
// is known, with red_to_coordinator on. One that somebody else's report made red
// is not (tellOfRed). Off, it asks the store nothing. If the store does not say,
// the call goes on as with the flag off: the caller hears the prompt that is
// ready, and has half of their time left for it. The next step asks again, and the
// ring to the coordinator does not depend on the answer.
func (s *Service) redWithPlace(ctx context.Context, id uuid.UUID) bool {
	if !s.d.RedToCoordinator {
		return false
	}
	half, cancel := halfOf(ctx)
	defer cancel()
	p, err := s.d.Reader.Projection(half, id)
	if err != nil || p.Severity != incident.SevRed || p.Landmark == "" {
		return false
	}
	own, err := s.d.Reader.ClassifiedRed(half, id)
	return err == nil && own
}

// ErrNothingToSay reports a call that has no closing message.
var ErrNothingToSay = errors.New("intake: the call has no finished report")

// Unanswered is the closing message of a call that was put through and that no
// coordinator answered: that help is coming, the reference and the first-aid
// line, as if the call had never been put through. It is that of the caller's own
// report: the case that it has joined may still wait for answers of its own.
func (s *Service) Unanswered(ctx context.Context, callID string) (Prompt, error) {
	id, ok, err := s.d.Reader.IVRCallReport(ctx, callID)
	if err != nil {
		return Prompt{}, err
	}
	if !ok {
		return Prompt{}, ErrNothingToSay
	}
	p, err := s.d.Reader.Projection(ctx, id)
	if err != nil {
		return Prompt{}, err
	}
	pr, err := s.next(ctx, p, true)
	if err == nil && !pr.End {
		err = ErrNothingToSay
	}
	return pr, err
}

// HandOverKey is the idempotency key of a voice call's hand-over
// escalation: once per call, whoever records it (ivr-controller, or the
// operator's recovery of a lost one).
func HandOverKey(reason, callID string) string {
	return incident.EscalationKey(reason, "") + ":handover:" + callID
}

// HandOver records that the voice line is handing the call to a
// coordinator: an incident.escalated event, once per call, so the
// coordinator line rings even if the transfer itself fails (ADR-0029 rule
// 3). A call known only by its ID (adopted after a restart) is found from
// its voice session. A call with no incident, or whose incident is closed or
// merged, has nothing to escalate.
func (s *Service) HandOver(ctx context.Context, call IVRCall, reason string) error {
	if call.IncidentID == (uuid.UUID{}) {
		id, ok, err := s.d.Reader.IVRCallIncident(ctx, call.CallID)
		if err != nil || !ok {
			return err
		}
		call.IncidentID = id
	}
	p, err := s.d.Reader.Projection(ctx, call.IncidentID)
	if err == nil && p.MergedInto != nil {
		// A merged incident takes no escalation: its survivor does.
		p, err = s.d.Reader.Projection(ctx, *p.MergedInto)
	}
	if err != nil || p.State.Terminal() {
		return err
	}
	esc, err := newEvent(p.ID, incident.EvEscalated, incident.ActorSystem, map[string]string{"reason": reason},
		HandOverKey(reason, call.CallID), "")
	if err != nil {
		return err
	}
	_, err = s.d.Incidents.Append(ctx, esc)
	return err
}

// AnswerIVR applies keypad input given to the prompt being played. It is
// the USSD flow with voice semantics: option 6 at screen 7 is "another
// landmark" without free text (located at ward level, call-back flagged).
func (s *Service) AnswerIVR(ctx context.Context, call IVRCall, input string) (IVRTurn, error) {
	sess := ivrSession(call)
	pr, err := s.answer(ctx, call.IncidentID, &sess, call.Shown, input, true)
	if err != nil {
		return IVRTurn{}, err
	}
	return s.play(ctx, call, pr)
}
