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
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// F-16: a gateway that cannot listen exits, and the sweeper and the watchdog go
// on elsewhere.
func TestIntakeGatewayReleasesItsLockWhenTheListenerFails(t *testing.T) {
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
	for k, v := range map[string]string{
		"SAUTI_ENV": "test", "SAUTI_OP_DSN": c.DSN(pg.StoreOperational, "op_intake"), "SAUTI_DEVKEYS_DIR": keys,
		"SAUTI_CONFIG_DIR": "../../config", "SAUTI_RULES_ROOT": "../..", "SAUTI_HTTP_ADDR": "127.0.0.1:0",
		"SAUTI_AT_PATH_TOKEN": rand.Text(), "SAUTI_USSD_SERVICE_CODES": "*284*28#",
	} {
		t.Setenv(k, v)
	}
	c.ReleasesItsLock(t, sweeperLeaderKey, "intake-gw listening", run)
}
