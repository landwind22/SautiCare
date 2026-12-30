//go:build integration

package opstore_test

import (
	"context"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/field"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/responder"
)

// Two sessions of one responder send the same status at the same moment. It is
// stored once, and both get the same answer.
func TestTwoSessionsRecordOneStatus(t *testing.T) {
	r := newDispatchRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	tr := r.responder(t, responder.RoleTransporter)
	a := r.issue(t, r.incident, tr, responder.RoleTransporter)
	if res, err := r.intake.AcceptAlert(ctx, a.AlertID, tr); err != nil || res.Result != dispatch.Accepted {
		t.Fatalf("accept: %+v %v", res, err)
	}
	owner := r.c.Owner(t, pg.StoreOperational)
	for _, st := range []struct {
		status field.Status
		event  string
	}{{field.Arrived, "responder.arrived"}, {field.Departed, "responder.departed"}} {
		tx, err := owner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "SELECT FROM op.incidents WHERE id = $1 FOR UPDATE", r.incident); err != nil {
			t.Fatal(err)
		}
		type answer struct {
			state string
			err   error
		}
		answers := make(chan answer, 2)
		for _, session := range []string{"one", "two"} {
			go func() {
				state, err := r.intake.RecordFieldStatus(ctx, r.incident, tr, st.status, "", "ussd:"+session+":"+string(st.status))
				answers <- answer{state, err}
			}()
		}
		waitForLockWaits(ctx, t, r.c, "op_intake", 2)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if one, two := <-answers, <-answers; one != two || one.err != nil {
			t.Errorf("%s: the sessions got %+v and %+v", st.status, one, two)
		}
		var n int
		if err := owner.QueryRow(ctx, "SELECT count(*) FROM op.incident_events WHERE incident_id = $1 AND type = $2", r.incident, st.event).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s is stored %d times, %v", st.event, n, err)
		}
	}
	r.noDrift(t)
}

func TestUSSDFieldStatusOrderAndCannotFind(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	vht := r.responder(t, responder.RoleVHT)
	tr := r.responder(t, responder.RoleTransporter)
	av := r.issue(t, r.incident, vht, responder.RoleVHT)
	at := r.issue(t, r.incident, tr, responder.RoleTransporter)
	if res, err := r.intake.AcceptAlert(ctx, av.AlertID, vht); err != nil || res.Result != dispatch.Accepted {
		t.Fatalf("vht accept: %+v %v", res, err)
	}
	if res, err := r.intake.AcceptAlert(ctx, at.AlertID, tr); err != nil || res.Result != dispatch.Accepted {
		t.Fatalf("transporter accept: %+v %v", res, err)
	}

	if _, err := r.intake.RecordFieldStatus(ctx, r.incident, tr, field.Departed, "", "early-dep"); err == nil {
		t.Fatal("departed before arrived accepted")
	}
	if _, err := r.intake.RecordFieldStatus(ctx, r.incident, vht, field.Arrived, "", "vht-arr"); err != nil {
		t.Fatalf("vht arrived: %v", err)
	}
	if _, err := r.intake.RecordFieldStatus(ctx, r.incident, vht, field.Departed, "", "vht-dep"); err == nil {
		t.Fatal("VHT departed accepted")
	}
	if _, err := r.intake.RecordPendingTool2(ctx, r.incident, vht, "tourniquet", "bad-tool2"); err == nil {
		t.Fatal("invented Tool 2 code accepted")
	}
	if _, err := r.intake.RecordPendingTool2(ctx, r.incident, vht, "pending_tool2_outcome_1", "ok-tool2"); err != nil {
		t.Fatalf("pending tool2: %v", err)
	}
	if _, err := r.intake.RecordFieldException(ctx, r.incident, tr, "cannot_find", "cf-1"); err != nil {
		t.Fatalf("cannot_find: %v", err)
	}

	var flags []string
	if err := r.c.Owner(t, pg.StoreOperational).QueryRow(ctx, `SELECT flags FROM op.incidents WHERE id = $1`, r.incident).Scan(&flags); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"pending_tool2_outcome_1": false, "cannot_find": false}
	for _, f := range flags {
		if _, ok := want[f]; ok {
			want[f] = true
		}
	}
	for f, ok := range want {
		if !ok {
			t.Fatalf("missing flag %s in %v", f, flags)
		}
	}
	r.noDrift(t)
}
