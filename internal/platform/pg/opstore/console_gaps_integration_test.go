//go:build integration

package opstore_test

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// A caller who gave another number on screen 8 can be called back on it. The
// log says which of the two numbers was shown, and the ledger agrees with it.
func TestTheRevealShowsTheNumberThatWasAskedFor(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	began, staff := time.Now().Add(-time.Minute), uuid.NewV7()
	reveal := func(n opstore.CallerNumber) (string, error) {
		rev, err := r.console.ConsoleRevealCallerPhone(ctx, r.incident, n, "callback", staff)
		if err != nil {
			return "", err
		}
		if rev.Contact.AAD.Table == "sessions" {
			return "the number they rang from", nil // the rig seals no real number there
		}
		plain, err := r.ids.Env.Open(ctx, rev.Contact.Sealed, rev.Contact.AAD)
		return string(plain), err
	}
	given := func() bool {
		t.Helper()
		d, err := r.console.ConsoleIncidentDetail(ctx, r.incident)
		if err != nil {
			t.Fatal(err)
		}
		return d.CallbackGiven
	}
	if _, err := reveal(opstore.NumberCallback); !errors.Is(err, incident.ErrNotFound) || given() {
		t.Fatalf("no number given: %v, shown as given %v", err, given())
	}

	phone, err := pii.ParsePhone("0772555666")
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewV7()
	sealed, err := r.ids.SealPhone(ctx, phone, crypto.AAD{Store: "operational", Table: "incident_identifiers", Column: "ct", RowID: id.String()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.intake.StoreIdentifier(ctx, incident.IdentifierParams{ID: id, IncidentID: r.incident, Kind: incident.IdentifierCallback,
		Sealed: sealed, IdemKey: "s8:callback"}); err != nil {
		t.Fatal(err)
	}
	appendEv(t, r.intake, r.incident, incident.EvScreenAnswered,
		`{"screen":8,"field":"callback","value":"provided","identifier_id":"`+id.String()+`"}`, "")
	if got, err := reveal(opstore.NumberCallback); err != nil || got != phone.E164() || !given() {
		t.Fatalf("the call-back number: %q, %v, shown as given %v", got, err, given())
	}
	if got, err := reveal(opstore.NumberRangFrom); err != nil || got != "the number they rang from" {
		t.Fatalf("the other number: %q, %v", got, err)
	}
	if _, err := reveal("both"); err == nil {
		t.Error("an unknown kind of number was accepted")
	}

	log, err := r.console.ConsoleListRevealLog(ctx, 10)
	if err != nil || len(log) != 2 || log[0].Number != opstore.NumberRangFrom || log[1].Number != opstore.NumberCallback {
		t.Fatalf("the reveal log: %+v, %v", log, err)
	}
	if gaps, err := r.ro.AuditGaps(ctx, began, time.Now().Add(time.Minute)); err != nil || len(gaps) != 0 {
		t.Fatalf("the ledger does not agree with the log: %+v, %v", gaps, err)
	}
}

// A health centre that answers a coordinator's call takes the case. It is
// recorded once, with who heard it, and Sauti stops calling that centre.
func TestAHealthCentreTakesACaseByPhone(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	began, staff := time.Now().Add(-time.Minute), uuid.NewV7()
	if _, err := r.console.ConsoleAcknowledgeForward(ctx, r.incident, "hc_1", staff); !errors.Is(err, incident.ErrNotFound) {
		t.Fatalf("a centre that was never told: %v", err)
	}
	if _, err := r.dispatcher.RecordForward(ctx, r.incident, "hc_1", gazetteerVersion(t, r.c), dispatchLogic); err != nil {
		t.Fatal(err)
	}
	if _, err := r.console.ConsoleAcknowledgeForward(ctx, r.incident, "hc_1", uuid.UUID{}); err == nil {
		t.Error("recorded without a staff ID")
	}
	for i, want := range []bool{true, false} { // a second press changes nothing
		if got, err := r.console.ConsoleAcknowledgeForward(ctx, r.incident, "hc_1", staff); err != nil || got != want {
			t.Fatalf("press %d: %v %v, want %v", i+1, got, err, want)
		}
	}
	if again, err := r.ivr.AcknowledgeForward(ctx, r.incident, "hc_1"); err != nil || again {
		t.Fatalf("the centre presses 1 later: %v %v", again, err)
	}
	d, err := r.console.ConsoleIncidentDetail(ctx, r.incident)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Forwards) != 1 || d.Forwards[0].AcknowledgedAt == nil || d.Forwards[0].Name == "" {
		t.Fatalf("the case shows %+v", d.Forwards)
	}
	var by []uuid.UUID
	for _, e := range d.Events {
		if e.Type == incident.EvForwardAcknowledged {
			if e.StaffID == nil {
				t.Fatal("the event does not say who heard it")
			}
			by = append(by, *e.StaffID)
		}
	}
	if len(by) != 1 || by[0] != staff {
		t.Fatalf("acknowledged by %v, want %v once", by, staff)
	}
	if gaps, err := r.ro.AuditGaps(ctx, began, time.Now().Add(time.Minute)); err != nil || len(gaps) != 0 {
		t.Fatalf("the ledger does not agree: %+v, %v", gaps, err)
	}
	r.noDrift(t)
}

// Search finds a case by its reference, and a closed one too: the board does
// not show it.
func TestACaseIsFoundByItsReference(t *testing.T) {
	r := newDispatchRig(t)
	ctx := context.Background()
	d, err := r.console.ConsoleIncidentDetail(ctx, r.incident)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.console.ConsoleCloseIncident(ctx, r.incident, "coordinator_closed", uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
	if id, ok, err := r.console.ConsoleFindIncident(ctx, d.Incident.Reference); err != nil || !ok || id != r.incident {
		t.Fatalf("found %v %v %v, want %v", id, ok, err, r.incident)
	}
	if _, ok, err := r.console.ConsoleFindIncident(ctx, "0000000000"); err != nil || ok {
		t.Fatalf("a reference that nobody has: %v %v", ok, err)
	}
}
