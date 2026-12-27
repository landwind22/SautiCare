//go:build integration

package opstore_test

import (
	"context"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// A report in which nothing at all happened for most of the window, not even
// something that Sauti recorded, is still resumed. Of two, the caller goes on
// with the one that they touched last, whatever Sauti recorded in the other.
func TestAQuietReportIsResumedForTheWholeWindow(t *testing.T) {
	c := pgtest.Cluster(t)
	s, owner := storeAs(t, c, "op_intake"), c.Owner(t, pg.StoreOperational)
	mac := crypto.MAC{KeyID: "dev:k:2", Sum: []byte("0123456789abcdef0123456789abcdef")}
	open := func() (id [16]byte) {
		op := openParams(t)
		op.PhoneMAC = mac
		o, err := s.OpenIncident(t.Context(), op)
		if err != nil {
			t.Fatal(err)
		}
		return o.IncidentID
	}
	age := func(id [16]byte, heard, updated time.Duration) {
		t.Helper()
		for q, d := range map[string]time.Duration{
			"UPDATE op.incident_events SET recorded_at = clock_timestamp() - $2 * interval '1 second' WHERE incident_id = $1": heard,
			"UPDATE op.incidents SET updated_at = clock_timestamp() - $2 * interval '1 second' WHERE id = $1":                 updated} {
			if _, err := owner.Exec(context.Background(), q, id, d.Seconds()); err != nil {
				t.Fatal(err)
			}
		}
	}
	find := func() (id [16]byte, ok bool) {
		t.Helper()
		got, ok, err := s.FindResumable(t.Context(), []crypto.MAC{mac}, 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return got, ok
	}
	first := open()
	age(first, 9*time.Minute, 9*time.Minute)
	if id, ok := find(); !ok || id != first {
		t.Errorf("quiet for 9 minutes: resumed %v", ok)
	}
	age(first, 11*time.Minute, 11*time.Minute)
	if _, ok := find(); ok {
		t.Error("quiet for 11 minutes: resumed")
	}
	age(first, 9*time.Minute, 0) // Sauti recorded something just now
	second := open()
	age(second, 5*time.Minute, 5*time.Minute)
	if id, ok := find(); !ok || id != second {
		t.Errorf("resumed %v (found %v), want the report that the caller touched last", id, ok)
	}
}
