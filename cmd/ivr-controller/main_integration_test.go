//go:build integration

package main

import (
	"crypto/rand"
	"os"
	"testing"

	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/devkeys"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
	"sautihealth.com/sauti/internal/platform/sim"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// F-16: a voice line that cannot listen exits, and another instance rings the
// responders and the coordinators.
func TestIVRControllerReleasesItsLockWhenTheListenerFails(t *testing.T) {
	c := pgtest.Cluster(t)
	raw, err := os.ReadFile("../../config/gated/gazetteer.yaml")
	if err != nil {
		t.Fatal(err)
	}
	gaz, err := location.ParseFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opstore.LoadGazetteer(pgtest.Context(t), c.Owner(t, pg.StoreOperational), gaz, raw); err != nil {
		t.Fatal(err)
	}
	keys := t.TempDir()
	if err := devkeys.Generate(keys, rand.Reader); err != nil {
		t.Fatal(err)
	}
	password := rand.Text()
	asterisk := sim.NewFakeARI("sauti", password)
	t.Cleanup(asterisk.Close)
	for k, v := range map[string]string{
		"SAUTI_ENV": "test", "SAUTI_OP_DSN": c.DSN(pg.StoreOperational, "op_ivr"), "SAUTI_DEVKEYS_DIR": keys,
		"SAUTI_CONFIG_DIR": "../../config", "SAUTI_RULES_ROOT": "../..",
		"SAUTI_ARI_URL": asterisk.URL(), "SAUTI_ARI_PASSWORD": password, "SAUTI_COORDINATOR_DIAL": "PJSIP/coordinator",
	} {
		t.Setenv(k, v)
	}
	c.ReleasesItsLock(t, alertCallsLeaderKey, "ivr-controller running", run)
}
