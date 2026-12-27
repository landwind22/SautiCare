//go:build integration

package pg_test

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// The runbook's statement ends the session of a leader that has been quiet for
// more than 30 seconds. It leaves a live leader alone, whatever the person saw
// before, and a session that holds the same key in another database.
func TestTheRunbookEndsOnlyAQuietLeader(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/runbooks/dispatch-worker-down.md")
	if err != nil {
		t.Fatal(err)
	}
	var end string
	for _, m := range regexp.MustCompile("(?s)```sql\n(.*?)```").FindAllSubmatch(doc, -1) {
		if strings.Contains(string(m[1]), "pg_terminate_backend") {
			end = string(m[1])
		}
	}
	if strings.Count(end, "30 seconds") != 1 {
		t.Fatalf("the runbook's statement: %q", end)
	}
	c, ctx := pgtest.Cluster(t), pgtest.Context(t)
	leader, other, admin := c.Owner(t, pg.StoreOperational), c.Owner(t, pg.StoreAudit), c.Superuser(t, pg.StoreOperational)
	if _, err := leader.Exec(ctx, "SELECT pg_advisory_lock(7347004)"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, "SELECT pg_advisory_lock(7347004)"); err != nil {
		t.Fatal(err)
	}
	if tag, err := admin.Exec(ctx, end); err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("a leader that was active a moment ago: %d ended, %v", tag.RowsAffected(), err)
	}
	if tag, err := admin.Exec(ctx, strings.Replace(end, "30 seconds", "0 seconds", 1)); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("a quiet leader: %d ended, %v, want 1", tag.RowsAffected(), err)
	}
	if err := leader.Ping(ctx); err == nil {
		t.Error("the quiet leader still has its session")
	}
	if err := other.Ping(ctx); err != nil {
		t.Errorf("the session in another database was ended too: %v", err)
	}
}
