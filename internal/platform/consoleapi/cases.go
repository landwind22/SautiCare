package consoleapi

import (
	"context"
	"errors"
	"time"
	"uuid"

	"connectrpc.com/connect/v2"

	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/pii"
	v1 "sautihealth.com/sauti/internal/platform/consoleapi/gen/sauti/v1"
)

// enterTimeout bounds the entry of one case. Its answers are recorded one after
// the other, as a caller's are.
const enterTimeout = 15 * time.Second

// CaseDesk enters a case that 912 phones in (intake.Service, with the gated flag
// ems_phoned_cases on; ADR-0073).
type CaseDesk interface {
	EntryForm() intake.EntryForm
	Enter(ctx context.Context, e intake.Entry, record func(context.Context, uuid.UUID) error) (intake.Entered, error)
}

func caseOptionsPB(opts []intake.MenuOption) []*v1.CaseOption {
	out := make([]*v1.CaseOption, len(opts))
	for i, o := range opts {
		out[i] = &v1.CaseOption{Value: o.Value, Label: o.Label}
	}
	return out
}

func caseQuestionPB(p intake.Prompt) *v1.CaseQuestion {
	return &v1.CaseQuestion{Text: p.Text, Options: caseOptionsPB(p.Options)}
}

// GetCaseForm returns the questions to ask when 912 phones a case in.
func (s *Service) GetCaseForm(_ context.Context, _ *v1.GetCaseFormRequest) (*v1.GetCaseFormResponse, error) {
	if s.cfg.Cases == nil {
		return &v1.GetCaseFormResponse{}, nil
	}
	f := s.cfg.Cases.EntryForm()
	out := &v1.GetCaseFormResponse{Enabled: true, Languages: caseOptionsPB(f.Language.Options), Danger: caseQuestionPB(f.Danger),
		Category: caseQuestionPB(f.Category), AgeBand: caseQuestionPB(f.AgeBand), Ward: caseQuestionPB(f.Ward)}
	for _, q := range f.SpecificDanger {
		out.SpecificDangers = append(out.SpecificDangers, &v1.CaseDangerQuestion{Category: q.Category, AgeBand: q.AgeBand, Question: caseQuestionPB(q.Prompt)})
	}
	for _, p := range f.Landmark {
		out.Places = append(out.Places, &v1.CasePlaces{Ward: p.Key, Question: caseQuestionPB(p)})
	}
	return out, nil
}

// EnterCase opens a case from the answers that a coordinator took down, and
// records who did. Once begun it does not stop when the browser goes away: half a
// case would wait for the abandonment sweeper.
func (s *Service) EnterCase(ctx context.Context, req *v1.EnterCaseRequest) (*v1.EnterCaseResponse, error) {
	p, err := requirePrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if s.cfg.Cases == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "entering cases is switched off")
	}
	id, err := parseUUID(req.GetRequestId(), "request_id")
	if err != nil {
		return nil, err
	}
	phone, err := pii.ParsePhone(req.GetPhone())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "the number to call back is not a telephone number")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), enterTimeout)
	defer cancel()
	e, err := s.cfg.Cases.Enter(ctx, intake.Entry{RequestID: id, Language: req.GetLanguage(), Danger: req.GetDanger(), Category: req.GetCategory(),
		AgeBand: req.GetAgeBand(), SpecificDanger: req.GetSpecificDanger(), Ward: req.GetWard(), Landmark: req.GetLandmark(),
		LandmarkText: req.GetLandmarkText(), Phone: phone},
		func(ctx context.Context, incidentID uuid.UUID) error {
			return s.cfg.Store.ConsoleRecordPhonedIn(ctx, incidentID, p.StaffID)
		})
	s.hub.notifyChanged() // also after a failure: part of the case may be there
	if lacks := (*intake.EntryError)(nil); errors.As(err, &lacks) {
		return nil, connect.NewError(connect.CodeInvalidArgument, lacks.Error())
	}
	if errors.Is(err, intake.ErrEnteredDifferently) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err.Error())
	}
	if err != nil {
		if s.cfg.Logger != nil {
			s.cfg.Logger.ErrorContext(ctx, "a case that 912 phoned in is not complete", "request_id", id.String(), "staff_id", p.StaffID.String(), "err", err)
		}
		return nil, mapConnectErr(err)
	}
	return &v1.EnterCaseResponse{IncidentId: e.IncidentID.String(), Reference: string(e.Reference), Joined: e.Joined,
		Severity: string(e.Severity), DispatchSuspended: e.Suspended}, nil
}
