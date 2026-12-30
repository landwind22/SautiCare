package consoleapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"uuid"

	"connectrpc.com/connect/v2"

	"sautihealth.com/sauti/internal/intake"
	v1 "sautihealth.com/sauti/internal/platform/consoleapi/gen/sauti/v1"
	"sautihealth.com/sauti/internal/platform/consoleapi/gen/sauti/v1/sautiv1connect"
	"sautihealth.com/sauti/internal/platform/oidc"
)

type fakeCases struct {
	got  intake.Entry
	id   uuid.UUID
	err  error
	done bool // whether the caller's context had ended
}

func (f *fakeCases) EntryForm() intake.EntryForm {
	ask := func(key, text string, values ...string) intake.Prompt {
		p := intake.Prompt{Key: key, Text: text}
		for _, v := range values {
			p.Options = append(p.Options, intake.MenuOption{Value: v, Label: "the " + v})
		}
		return p
	}
	return intake.EntryForm{Language: ask("", "", "en", "lg"), Danger: ask("", "danger?", "yes"), Category: ask("", "category?", "trauma"),
		AgeBand: ask("", "age?", "newborn"), Ward: ask("", "ward?", "w01"), Landmark: []intake.Prompt{ask("w01", "place?", "w01_market", "other")},
		SpecificDanger: []intake.SpecificDangerQuestion{{Category: "trauma", AgeBand: "newborn", Prompt: ask("trauma", "bleeding?", "yes", "no")}}}
}

func (f *fakeCases) Enter(ctx context.Context, e intake.Entry, record func(context.Context, uuid.UUID) error) (intake.Entered, error) {
	f.got, f.done = e, ctx.Err() != nil
	if err := record(ctx, f.id); err != nil {
		return intake.Entered{}, err
	}
	return intake.Entered{IncidentID: f.id, Reference: "4839201756", Severity: "red", Joined: true, Suspended: true}, f.err
}

func caseRequest() *v1.EnterCaseRequest {
	return &v1.EnterCaseRequest{RequestId: "01930000-0000-7000-8000-000000000001", Language: "en", Danger: "yes", Category: "trauma", AgeBand: "newborn",
		SpecificDanger: "no", Ward: "w01", Landmark: "other", LandmarkText: "the well", Phone: "0772 123 456"}
}

// ADR-0073: while ems_phoned_cases is off there is no form, and no case is taken.
func TestCasesAreNotTakenWhileSwitchedOff(t *testing.T) {
	st := newFakeStore()
	s := NewService(ServerConfig{Store: st})
	defer s.Close()
	form, err := s.GetCaseForm(context.Background(), &v1.GetCaseFormRequest{})
	if err != nil || form.GetEnabled() || form.GetDanger() != nil {
		t.Errorf("form = %+v, %v", form, err)
	}
	ctx := oidc.WithPrincipal(context.Background(), oidc.Principal{StaffID: uuid.NewV7(), Role: oidc.RoleCoordinator})
	if _, err := s.EnterCase(ctx, caseRequest()); code(err) != connect.CodeFailedPrecondition || st.phonedIn != nil {
		t.Errorf("entered: %v", err)
	}
}

func TestTheConsoleEntersACaseThat912PhonesIn(t *testing.T) {
	st, cases, staff := newFakeStore(), &fakeCases{id: uuid.NewV7()}, uuid.NewV7()
	s := NewService(ServerConfig{Store: st, Cases: cases})
	defer s.Close()
	form, err := s.GetCaseForm(context.Background(), &v1.GetCaseFormRequest{})
	if err != nil || !form.GetEnabled() || len(form.GetLanguages()) != 2 || form.GetDanger().GetText() != "danger?" || form.GetWard().GetOptions()[0].GetLabel() != "the w01" {
		t.Fatalf("form = %+v, %v", form, err)
	}
	if q := form.GetSpecificDangers()[0]; q.GetCategory() != "trauma" || q.GetAgeBand() != "newborn" || q.GetQuestion().GetText() != "bleeding?" || len(q.GetQuestion().GetOptions()) != 2 {
		t.Errorf("the danger question: %+v", q)
	}
	if p := form.GetPlaces()[0]; p.GetWard() != "w01" || p.GetQuestion().GetOptions()[1].GetValue() != "other" {
		t.Errorf("the places: %+v", p)
	}
	// A browser that goes away does not leave half a case behind.
	ctx, cancel := context.WithCancel(oidc.WithPrincipal(context.Background(), oidc.Principal{StaffID: staff, Role: oidc.RoleCoordinator}))
	cancel()
	out, err := s.EnterCase(ctx, caseRequest())
	if err != nil {
		t.Fatal(err)
	}
	if out.GetIncidentId() != cases.id.String() || out.GetReference() != "4839201756" || out.GetSeverity() != "red" || !out.GetJoined() || !out.GetDispatchSuspended() {
		t.Errorf("answer = %+v", out)
	}
	if e := cases.got; cases.done || e.Phone.E164() != "+256772123456" || e.LandmarkText != "the well" || e.Landmark != "other" || e.Ward != "w01" ||
		e.RequestID.String() != caseRequest().GetRequestId() || e.Language != "en" || e.Danger != "yes" || e.Category != "trauma" || e.AgeBand != "newborn" || e.SpecificDanger != "no" {
		t.Errorf("entry = %+v (ended: %v)", e, cases.done)
	}
	// Every board shows it at once, and not with the next poll.
	for all, b := range s.hub.buckets {
		select {
		case <-b.wake:
		default:
			t.Errorf("the board (closed cases: %v) is not told", all)
		}
	}
	if st.phonedIn[cases.id] != staff {
		t.Errorf("entered by %v, want %v", st.phonedIn, staff)
	}
}

// What the coordinator can put right is said in words. What they cannot is
// logged, without the number and without the place.
func TestACaseThatCannotBeEnteredSaysWhy(t *testing.T) {
	var logged strings.Builder
	cases := &fakeCases{id: uuid.NewV7()}
	s := NewService(ServerConfig{Store: newFakeStore(), Cases: cases, Logger: slog.New(slog.NewTextHandler(&logged, nil))})
	defer s.Close()
	ctx := oidc.WithPrincipal(context.Background(), oidc.Principal{StaffID: uuid.MustParse("01930000-0000-7000-8000-000000000002"), Role: oidc.RoleCoordinator})
	for name, c := range map[string]struct {
		spoil func(*v1.EnterCaseRequest)
		err   error
		want  connect.Code
		say   string
	}{
		"no request id":       {func(r *v1.EnterCaseRequest) { r.RequestId = "" }, nil, connect.CodeInvalidArgument, "request_id"},
		"no number":           {func(r *v1.EnterCaseRequest) { r.Phone = "912" }, nil, connect.CodeInvalidArgument, "telephone number"},
		"an answer is absent": {nil, &intake.EntryError{Field: "ward"}, connect.CodeInvalidArgument, "ward"},
		"entered before":      {nil, intake.ErrEnteredDifferently, connect.CodeFailedPrecondition, "other answers"},
		"the store is away":   {nil, io.ErrUnexpectedEOF, connect.CodeInternal, "internal console error"},
	} {
		req := caseRequest()
		if c.spoil != nil {
			c.spoil(req)
		}
		cases.err = c.err
		if _, err := s.EnterCase(ctx, req); code(err) != c.want || !strings.Contains(err.Error(), c.say) {
			t.Errorf("%s: %v, want %v about %q", name, err, c.want, c.say)
		}
	}
	// The staff ID is a fixed one, because a random one can have the digits of the number.
	l := logged.String()
	digits := strings.Map(func(r rune) rune { // however the number is written
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, l)
	if strings.Count(l, "level=ERROR") != 1 || !strings.Contains(l, "unexpected EOF") || strings.Contains(digits, "772123456") ||
		strings.Contains(l, "123456") || strings.Contains(l, "the well") {
		t.Errorf("log: %s", l)
	}
	if _, err := s.EnterCase(context.Background(), caseRequest()); code(err) != connect.CodeUnauthenticated {
		t.Errorf("without a signed-in member of staff: %v", err)
	}
}

func TestOnlyWhoRunsDispatchEntersACase(t *testing.T) {
	for _, role := range []oidc.Role{oidc.RoleCoordinator, oidc.RoleDPO, oidc.RolePI, oidc.RoleMedicalDirector, oidc.RoleReadonlyObserver, "stranger", ""} {
		want := role == oidc.RoleCoordinator || role == oidc.RoleMedicalDirector
		for _, procedure := range []string{sautiv1connect.ConsoleServiceGetCaseFormProcedure, sautiv1connect.ConsoleServiceEnterCaseProcedure} {
			if got := Authorize(role, procedure); got != want {
				t.Errorf("%q %s: %v", role, procedure, got)
			}
		}
	}
}

func code(err error) connect.Code {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Code()
	}
	return 0
}
