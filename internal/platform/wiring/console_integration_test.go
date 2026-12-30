//go:build integration

package wiring_test

import (
	"strings"
	"testing"
	"uuid"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	"sautihealth.com/sauti/internal/platform/consoleapi"
	v1 "sautihealth.com/sauti/internal/platform/consoleapi/gen/sauti/v1"
	"sautihealth.com/sauti/internal/platform/oidc"
)

// The console's kill switch on a real database, with the console's role: a board
// from before the stopping rule fired does not clear its suspension (ADR-0070).
func TestTheConsoleDecidesOnlyOnWhatWasShown(t *testing.T) {
	r := newEngineRig(t, nil)
	s := consoleapi.NewService(consoleapi.ServerConfig{Store: r.console})
	defer s.Close()
	ctx := oidc.WithPrincipal(r.ctx, oidc.Principal{StaffID: uuid.NewV7(), Role: oidc.RoleCoordinator})
	board := func() *v1.DispatchControlState {
		t.Helper()
		res, err := s.GetBoardSnapshot(ctx, &v1.GetBoardSnapshotRequest{})
		if err != nil {
			t.Fatal(err)
		}
		// As the browser has it: the time went there and comes back.
		b, err := proto.Marshal(res.GetSnapshot().GetControl())
		if err != nil {
			t.Fatal(err)
		}
		c := &v1.DispatchControlState{}
		if err := proto.Unmarshal(b, c); err != nil {
			t.Fatal(err)
		}
		return c
	}

	start := board()
	if _, err := s.SuspendDispatch(ctx, &v1.SuspendDispatchRequest{Reason: "drill", SeenChangedAt: start.GetChangedAt()}); err != nil {
		t.Fatal(err)
	}
	old := board()
	if _, err := s.ResumeDispatch(ctx, &v1.ResumeDispatchRequest{Reason: "drill_over", SeenChangedAt: old.GetChangedAt()}); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.store.AutoSuspendDispatch(r.ctx, 10, 20); err != nil || !ok {
		t.Fatalf("the stopping rule: %v, %v", ok, err)
	}

	_, err := s.ResumeDispatch(ctx, &v1.ResumeDispatchRequest{Reason: "drill_over", SeenChangedAt: old.GetChangedAt()})
	if connect.CodeOf(err) != connect.CodeAborted || !strings.Contains(err.Error(), "automatic") {
		t.Errorf("resumed on an old board: %v", err)
	}
	now := board()
	if !now.GetSuspended() {
		t.Fatal("an old board cleared the suspension of the stopping rule")
	}
	if _, err := s.ResumeDispatch(ctx, &v1.ResumeDispatchRequest{Reason: "stopping_rule_reviewed", SeenChangedAt: now.GetChangedAt()}); err != nil {
		t.Fatalf("a person who has seen it: %v", err)
	}
	if now = board(); now.GetSuspended() || now.GetReason() != "stopping_rule_reviewed" {
		t.Errorf("dispatch is %+v", now)
	}
}
