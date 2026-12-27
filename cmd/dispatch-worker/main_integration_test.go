//go:build integration

package main

import (
	"os"
	"testing"

	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// F-16: a worker that cannot listen exits, and its standby alerts the
// responders.
func TestDispatchWorkerReleasesItsLockWhenTheListenerFails(t *testing.T) {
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
	for k, v := range map[string]string{
		"SAUTI_ENV": "test", "SAUTI_OP_DSN": c.DSN(pg.StoreOperational, "op_dispatch"), "SAUTI_CONFIG_DIR": "../../config", "SAUTI_AT_API_KEY": "",
	} {
		t.Setenv(k, v)
	}
	c.ReleasesItsLock(t, leaderKey, "dispatch-worker starting", run)
}
