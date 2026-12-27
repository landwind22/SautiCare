//go:build integration

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// Option C: the list is checked, then registered once. Nobody on it is ready
// before their training, insurance and kit are checked.
func TestCommunityUsersMoveOnceAndOnlyWithTheirConsent(t *testing.T) {
	keys := devKeys(t)
	t.Setenv("SAUTI_ENV", "dev")
	c := pgtest.Cluster(t)
	console, intake, dispatcher := c.DSN(pg.StoreOperational, "op_console"), c.DSN(pg.StoreOperational, "op_intake"), c.DSN(pg.StoreOperational, "op_dispatch")
	run := func(want int, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := Main(args, &out, &errOut); (code == 0) != (want == 0) {
			t.Fatalf("%v: exit %d: %s%s", args, code, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}
	run(0, "gazetteer", "load", "--file", "../../config/gated/gazetteer.yaml", "--dsn", c.DSN(pg.StoreOperational, pg.StoreOperational.Owner()))
	list := filepath.Join(t.TempDir(), "users.csv")
	write := func(rows string) {
		t.Helper()
		if err := os.WriteFile(list, []byte("role,name,phone,ward,stage,consents_to_transfer,consent_date\n"+rows), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	move := func(want int, more ...string) string {
		t.Helper()
		return run(want, append([]string{"responder", "import", "--file", list, "--dsn", console, "--lookup-dsn", intake, "--devkeys-dir", keys}, more...)...)
	}
	const a, b = "vht,Synthetic One,0772000901,w01,w01_stage_a,yes,2026-12-01\n", "transporter,Synthetic Two,0772000902,w01,w01_stage_b,yes,2026-12-01\n"

	write(a + "vht,Synthetic Three,0772000903,w01,w01_stage_a,no,\n")
	if s := move(1, "--commit"); !strings.Contains(s, "line 3: the person has not agreed") || !strings.Contains(s, "nobody was registered") || strings.Contains(s, "Synthetic") {
		t.Errorf("a list with a refusal: %s", s)
	}
	write(a + b)
	if s := move(0); !strings.Contains(s, "2 are new") || !strings.Contains(s, "checked only") {
		t.Errorf("a check: %s", s)
	}
	if s := move(0, "--commit"); !strings.Contains(s, "registered 2;") {
		t.Errorf("the move (and the check before it wrote something?): %s", s)
	}
	if s := move(0, "--commit"); !strings.Contains(s, "2 are registered already, 0 are new") || !strings.Contains(s, "registered 0;") {
		t.Errorf("a second time: %s", s)
	}
	s := run(1, "responder", "readiness", "--dsn", dispatcher)
	if !strings.Contains(s, "w01      vht            1 registered   0 pass the gates  NOT READY") || !strings.Contains(s, "not ready for the cut-over") {
		t.Errorf("readiness: %s", s)
	}
}
