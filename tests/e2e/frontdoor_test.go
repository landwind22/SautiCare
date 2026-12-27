//go:build integration

package e2e

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/responder"
)

// register adds a VHT with number to the registry, as the console does.
func (r *intakeRig) register(t *testing.T, number string) {
	t.Helper()
	ctx := context.Background()
	pool, err := pg.Connect(ctx, r.c.DSN(pg.StoreOperational, "op_console"), "e2e-console", 2)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	phone, err := pii.ParsePhone(number)
	if err != nil {
		t.Fatal(err)
	}
	cert := time.Now().Add(-time.Hour)
	keys := crypto.Identifiers{Env: crypto.NewEnvelope(r.keys, rand.Reader)}
	if _, err := responder.NewService(opstore.New(pool), keys).Register(ctx, responder.RegisterCmd{Role: responder.RoleVHT,
		Name: pii.NewPersonName("Synthetic"), Phone: phone, Ward: "w01", Stage: "w01_stage_a", CertifiedAt: &cert, KitOK: true}); err != nil {
		t.Fatal(err)
	}
}

// One code (ADR-0067): a registered responder gets their menu on the number
// everyone dials, and from it reports an emergency that is triaged and
// located like any caller's. No incident exists until they choose to.
func TestAResponderReportsOnTheOneCode(t *testing.T) {
	r := newIntakeRig(t)
	r.register(t, "+256772000301")
	s := r.ussd.Dial("+256772000301")
	if menu := walk(t, s, ""); menu.End || !strings.Contains(menu.Text, "4 New emergency") {
		t.Fatalf("menu %+v", menu)
	}
	if ids, err := r.ro.ListIncidentIDs(context.Background()); err != nil || len(ids) != 0 {
		t.Fatalf("the menu opened %v, %v", ids, err)
	}
	if first := walk(t, s, "4"); first.End || !strings.Contains(first.Text, "1 English") {
		t.Fatalf("after 4: %+v", first)
	}
	done := walk(t, s, "1", "1", "1", "3", "2", "1", "2", "1")
	p := r.only(t)
	if !done.End || !strings.Contains(done.Text, p.Reference.Spoken()) || p.Severity != incident.SevRed || p.T[2] == nil ||
		p.LastScreen != 8 || p.State != incident.StateDispatching {
		t.Fatalf("closing %+v, projection %+v", done, p)
	}
	// A dropped report resumes only through 4: the menu stays first.
	if again := walk(t, r.ussd.Dial("+256772000301"), ""); !strings.Contains(again.Text, "4 New emergency") {
		t.Fatalf("second session %+v", again)
	}
	r.noDrift(t)
}
