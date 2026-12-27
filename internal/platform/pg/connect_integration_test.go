//go:build integration

package pg_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// F-15: a host that loses power closes nothing. The server must probe every
// session itself, or it keeps a dead leader's lock for about two hours. The
// roles are the ones the services and the migrator log in as.
func TestTheServerProbesEveryConnection(t *testing.T) {
	c := pgtest.Cluster(t)
	ctx := pgtest.Context(t)
	want := map[string]string{"tcp_keepalives_idle": "5", "tcp_keepalives_interval": "2",
		"tcp_keepalives_count": "3", "tcp_user_timeout": "10000"}
	check := func(who string, row func(sql string) pgx.Row) {
		t.Helper()
		for name, value := range want {
			var got string
			if err := row("SHOW " + name).Scan(&got); err != nil || got != value {
				t.Errorf("%s: %s = %q (%v), want %q", who, name, got, err, value)
			}
		}
	}
	for _, role := range []string{"op_dispatch", "op_relay"} {
		pool, err := pg.Connect(ctx, c.DSN(pg.StoreOperational, role), "test", 1)
		if err != nil {
			t.Fatal(err)
		}
		check(role, func(sql string) pgx.Row { return pool.QueryRow(ctx, sql) })
		pool.Close()
	}
	owner, err := pg.Dial(ctx, c.DSN(pg.StoreOperational, "op_owner"), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	check("op_owner", func(sql string) pgx.Row { return owner.QueryRow(ctx, sql) })
}
