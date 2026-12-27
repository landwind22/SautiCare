//go:build integration

package main

import (
	"crypto/rand"
	"testing"

	"sautihealth.com/sauti/internal/platform/devkeys"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// F-16: a relay that cannot listen exits with the reason, not as if it had been
// told to stop: a supervisor restarts only a failure.
func TestOutboxRelayReleasesItsLockWhenTheListenerFails(t *testing.T) {
	c := pgtest.Cluster(t)
	keys := t.TempDir()
	if err := devkeys.Generate(keys, rand.Reader); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"SAUTI_ENV": "test", "SAUTI_OP_DSN": c.DSN(pg.StoreOperational, "op_relay"), "SAUTI_AUDIT_DSN": c.DSN(pg.StoreAudit, "audit_appender"),
		"SAUTI_DEVKEYS_DIR": keys, "SAUTI_CONFIG_DIR": "../../config", "SAUTI_WITNESS_DIR": t.TempDir(),
	} {
		t.Setenv(k, v)
	}
	c.ReleasesItsLock(t, leaderKey, "outbox-relay waiting for leadership", run)
}
