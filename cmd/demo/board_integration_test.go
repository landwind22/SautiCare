//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"slices"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"sautihealth.com/sauti/internal/audit"
	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/auditstore"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// An entry that the comparison did not find in the ledger, but that is there by now
// or still queued, has not been compared: the page says that it waits. One that is
// lost is a gap, and so is any other.
func TestThePageAsksAgainAboutALateEntry(t *testing.T) {
	c, ctx := pgtest.Cluster(t), pgtest.Context(t)
	pool := func(s pg.Store, role string) *pgxpool.Pool {
		p, err := pg.Connect(ctx, c.DSN(s, role), "test", 2)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	intake, outbox := opstore.New(pool(pg.StoreOperational, "op_intake")), opstore.New(pool(pg.StoreOperational, "op_relay"))
	ledger := auditstore.New(pool(pg.StoreAudit, "audit_appender"))
	report := func() {
		t.Helper()
		ref, err := incident.NewReference(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := intake.OpenIncident(ctx, incident.OpenParams{Reference: ref, Channel: incident.ChannelUSSDAT, SessionID: uuid.NewV7(),
			ProviderSessionID: "ATUid_" + uuid.NewV4().String(), NetworkCode: "64110", IdemKey: "start",
			Phone: crypto.Sealed{KeyID: "dev:k:2", Ciphertext: []byte{1}}, PhoneMAC: crypto.MAC{KeyID: "dev:k:2", Sum: make([]byte, 32)}}); err != nil {
			t.Fatal(err)
		}
	}
	late := func(entry string) audit.Gap { return audit.Gap{Problem: audit.GapNotInLog, ID: uuid.MustParse(entry)} }
	newest := func() (id string) {
		t.Helper()
		if err := c.Owner(t, pg.StoreOperational).QueryRow(context.WithoutCancel(ctx), "SELECT max(id::text) FROM op.outbox").Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	report()
	came := late(newest())
	if n, err := audit.NewRelay(outbox, ledger, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, 10).RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("delivered %d, %v", n, err)
	}
	report()
	lost := late(newest())
	batch, err := outbox.Claim(ctx, audit.TopicAudit, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Abort(ctx)
	if err := batch.Complete(ctx, []uuid.UUID{lost.ID}); err != nil { // marked, but never written to the ledger
		t.Fatal(err)
	}
	report()
	queued := late(newest())

	st := &stack{ro: pool(pg.StoreOperational, "op_readonly")}
	changed := audit.Gap{Problem: audit.GapLedger, ID: came.ID}
	left, waiting, err := st.lookAgain(ctx, auditstore.New(pool(pg.StoreAudit, "audit_reader")), []audit.Gap{came, lost, queued, changed})
	if err != nil || waiting != 2 || !slices.Equal(left, []audit.Gap{lost, changed}) {
		t.Errorf("%d waiting, left %v, %v; want 2, and the lost and the changed entry", waiting, left, err)
	}
}
