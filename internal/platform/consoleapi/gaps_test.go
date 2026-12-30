package consoleapi

import (
	"context"
	"strings"
	"testing"
	"uuid"

	"connectrpc.com/connect/v2"

	"sautihealth.com/sauti/internal/crypto"
	v1 "sautihealth.com/sauti/internal/platform/consoleapi/gen/sauti/v1"
	"sautihealth.com/sauti/internal/platform/oidc"
)

func asStaff(role oidc.Role) (context.Context, uuid.UUID) {
	staff := uuid.NewV7()
	return oidc.WithPrincipal(context.Background(), oidc.Principal{StaffID: staff, Role: role}), staff
}

func TestACaseIsFoundByTheReferenceThatIsReadOut(t *testing.T) {
	st := newFakeStore()
	st.ref = "4839201753"
	s := NewService(ServerConfig{Store: st})
	defer s.Close()
	for asked, want := range map[string]string{
		"4839201753":     st.incID.String(),
		" 483 920 1753 ": st.incID.String(),
		"483-920-1753":   st.incID.String(),
		"0000000000":     "", // well formed, and no case has it
	} {
		if got, err := s.FindIncident(context.Background(), &v1.FindIncidentRequest{Reference: asked}); err != nil || got.GetIncidentId() != want {
			t.Errorf("%q: %q, %v, want %q", asked, got.GetIncidentId(), err, want)
		}
	}
	// One wrong digit is a mistake in reading or typing. It is not "no such case",
	// and the answer does not repeat what was typed.
	for _, asked := range []string{"4839201754", "483920175", "0772123456", "", "Amina"} {
		_, err := s.FindIncident(context.Background(), &v1.FindIncidentRequest{Reference: asked})
		if code(err) != connect.CodeInvalidArgument || (asked != "" && strings.Contains(err.Error(), asked)) {
			t.Errorf("%q: %v", asked, err)
		}
	}
}

func TestACoordinatorRecordsThatAHealthCentreAnswered(t *testing.T) {
	st := newFakeStore()
	s := NewService(ServerConfig{Store: st})
	defer s.Close()
	ctx, staff := asStaff(oidc.RoleCoordinator)
	req := &v1.AcknowledgeForwardRequest{IncidentId: st.incID.String(), FacilityId: "hc-iv-1"}
	if out, err := s.AcknowledgeForward(ctx, req); err != nil || !out.GetRecorded() || st.forwardAcks["hc-iv-1"] != staff {
		t.Errorf("recorded = %v by %v, %v", out.GetRecorded(), st.forwardAcks, err)
	}
	if out, err := s.AcknowledgeForward(ctx, req); err != nil || out.GetRecorded() {
		t.Errorf("a second time: recorded = %v, %v", out.GetRecorded(), err)
	}
	if out, err := s.AcknowledgeForward(ctx, &v1.AcknowledgeForwardRequest{IncidentId: st.incID.String(), FacilityId: "hc-iv-2"}); err != nil || !out.GetRecorded() {
		t.Errorf("another centre: recorded = %v, %v", out.GetRecorded(), err)
	}
	if out, err := s.AcknowledgeForward(ctx, req); err != nil || out.GetRecorded() {
		t.Errorf("the first centre again, after another: recorded = %v, %v", out.GetRecorded(), err)
	}
	for name, c := range map[string]struct {
		ctx  context.Context
		req  *v1.AcknowledgeForwardRequest
		want connect.Code
	}{
		"nobody signed in": {context.Background(), req, connect.CodeUnauthenticated},
		"no health centre": {ctx, &v1.AcknowledgeForwardRequest{IncidentId: st.incID.String()}, connect.CodeInvalidArgument},
		"no such case":     {ctx, &v1.AcknowledgeForwardRequest{IncidentId: uuid.NewV7().String(), FacilityId: "hc-iv-1"}, connect.CodeNotFound},
	} {
		if _, err := s.AcknowledgeForward(c.ctx, c.req); code(err) != c.want {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

// openerOf answers with the table that the number is sealed for, which the fake
// store sets to the number that it was asked for.
type openerOf struct{}

func (openerOf) Open(_ context.Context, _ crypto.Sealed, aad crypto.AAD) ([]byte, error) {
	return []byte(aad.Table), nil
}

func TestARevealShowsTheNumberThatWasAskedFor(t *testing.T) {
	st := newFakeStore()
	s := NewService(ServerConfig{Store: st, PhoneOpener: openerOf{}})
	defer s.Close()
	ctx, _ := asStaff(oidc.RoleCoordinator)
	for asked, want := range map[v1.CallerNumber]string{
		v1.CallerNumber_CALLER_NUMBER_UNSPECIFIED: "rang_from", // a page from before the choice
		v1.CallerNumber_CALLER_NUMBER_RANG_FROM:   "rang_from",
		v1.CallerNumber_CALLER_NUMBER_CALLBACK:    "callback",
	} {
		out, err := s.RevealCallerPhone(ctx, &v1.RevealCallerPhoneRequest{IncidentId: st.incID.String(), Reason: v1.RevealReason_REVEAL_REASON_CALLBACK, Number: asked})
		if err != nil || out.GetPhoneE164() != want {
			t.Errorf("%v: %q, %v, want %q", asked, out.GetPhoneE164(), err, want)
		}
	}
	before := st.reveals
	if _, err := s.RevealCallerPhone(ctx, &v1.RevealCallerPhoneRequest{IncidentId: st.incID.String(), Reason: v1.RevealReason_REVEAL_REASON_CALLBACK, Number: 9}); code(err) != connect.CodeInvalidArgument || st.reveals != before {
		t.Errorf("an unknown number: %v, %d reveals", err, st.reveals-before)
	}
}
