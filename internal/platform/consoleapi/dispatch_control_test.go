package consoleapi

import (
	"context"
	"strings"
	"testing"
	"time"
	"uuid"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "sautihealth.com/sauti/internal/platform/consoleapi/gen/sauti/v1"
	"sautihealth.com/sauti/internal/platform/oidc"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// ADR-0070: an approval counts for the decision that the person was shown. A
// coordinator with an old board does not clear a suspension that came since, and
// a request that changed nothing does not say that it did.
func TestADecisionCountsForWhatThePersonWasShown(t *testing.T) {
	st := newFakeStore()
	s := NewService(ServerConfig{Store: st})
	defer s.Close()
	me := uuid.NewV7()
	ctx := oidc.WithPrincipal(context.Background(), oidc.Principal{StaffID: me, Role: oidc.RoleCoordinator})
	shown := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
	st.control = opstore.ConsoleDispatchControl{Suspended: true, Reason: "coordinator_decision", StaffID: &me, ChangedAt: shown}

	// Dispatch was resumed, and then the stopping rule fired.
	stopped := opstore.ConsoleDispatchControl{Suspended: true, Reason: "stopping_rule", ChangedAt: shown.Add(time.Hour)}
	st.control = stopped
	_, err := s.ResumeDispatch(ctx, &v1.ResumeDispatchRequest{Reason: "reviewed", SeenChangedAt: timestamppb.New(shown)})
	if connect.CodeOf(err) != connect.CodeAborted {
		t.Fatalf("resumed on an old board: %v", err)
	}
	for _, part := range []string{"dispatch is suspended since 01 Dec 2026, 10:00:00 EAT (stopping_rule, automatic)", "Nothing changed", "decide again"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the refusal does not say %q: %v", part, err)
		}
	}
	if st.control != stopped {
		t.Fatalf("the decision that stands is now %+v", st.control)
	}

	// Suspending what is suspended is refused too: it would be in no register.
	if _, err = s.SuspendDispatch(ctx, &v1.SuspendDispatchRequest{Reason: "drill", SeenChangedAt: timestamppb.New(stopped.ChangedAt)}); connect.CodeOf(err) != connect.CodeAborted ||
		!strings.Contains(err.Error(), "not in the register") || strings.Contains(err.Error(), "decide again") {
		t.Errorf("suspending twice: %v", err)
	}

	// Having seen it, they may.
	res, err := s.ResumeDispatch(ctx, &v1.ResumeDispatchRequest{Reason: " reviewed ", SeenChangedAt: timestamppb.New(stopped.ChangedAt)})
	if err != nil || res.GetControl().GetSuspended() || res.GetControl().GetReason() != "reviewed" || res.GetControl().GetStaffId() != me.String() {
		t.Fatalf("resume: %+v, %v", res, err)
	}
	// The answer to a decision was lost, and the person sends it again.
	if _, err = s.ResumeDispatch(ctx, &v1.ResumeDispatchRequest{Reason: "reviewed", SeenChangedAt: timestamppb.New(stopped.ChangedAt)}); connect.CodeOf(err) != connect.CodeAborted ||
		!strings.Contains(err.Error(), "(reviewed, by you)") {
		t.Errorf("sent again: %v", err)
	}
	sus, err := s.SuspendDispatch(ctx, &v1.SuspendDispatchRequest{Reason: "drill", SeenChangedAt: res.GetControl().GetChangedAt()})
	if err != nil || !sus.GetControl().GetSuspended() {
		t.Fatalf("suspend: %+v, %v", sus, err)
	}
}

func TestADecisionNeedsACodeAndWhatWasShown(t *testing.T) {
	st := newFakeStore()
	st.control.ChangedAt = time.Now().UTC()
	before := st.control
	s := NewService(ServerConfig{Store: st})
	defer s.Close()
	ctx := oidc.WithPrincipal(context.Background(), oidc.Principal{StaffID: uuid.NewV7(), Role: oidc.RoleCoordinator})
	seen := timestamppb.New(before.ChangedAt)
	for name, req := range map[string]*v1.SuspendDispatchRequest{
		"no reason":         {SeenChangedAt: seen},
		"free text":         {Reason: "Mrs N. called", SeenChangedAt: seen},
		"not what was seen": {Reason: "drill"},
	} {
		if _, err := s.SuspendDispatch(ctx, req); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	if st.control != before {
		t.Errorf("dispatch is now %+v", st.control)
	}
}
