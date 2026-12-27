//go:build integration

package opstore_test

import (
	"testing"
	"time"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// Of a caller's several open reports, the one that nobody has accepted counts,
// and first the one that they cannot go on with. A call that they gave up during
// the questions is a report too, the latest, and hides nothing.
func TestAReportThatWaitsIsNotHiddenByAnother(t *testing.T) {
	c := pgtest.Cluster(t)
	s, bridge, owner := storeAs(t, c, "op_intake"), storeAs(t, c, "op_ivr"), c.Owner(t, pg.StoreOperational)
	type report struct {
		state  string
		screen int
	}
	for name, tc := range map[string]struct {
		older, newer report
		want         int // 0: the older
	}{
		"the newer was given up at once":            {report{"dispatching", 8}, report{"intake", 1}, 0},
		"the older was cut off, the newer given up": {report{"dispatching", 7}, report{"intake", 1}, 0},
		"the newer can still be gone on with":       {report{"dispatching", 8}, report{"dispatching", 7}, 0},
		"both are finished":                         {report{"dispatching", 8}, report{"dispatching", 8}, 1},
		"only the newer is finished":                {report{"dispatching", 7}, report{"dispatching", 8}, 1},
		"both are unfinished":                       {report{"dispatching", 7}, report{"dispatching", 7}, 1},
		"the older was given up before dispatch":    {report{"intake", 1}, report{"dispatching", 7}, 1},
		"the older one is accepted":                 {report{"assigned", 8}, report{"intake", 1}, 1},
	} {
		mac := crypto.MAC{KeyID: "dev:k:2", Sum: make([]byte, 32)}
		copy(mac.Sum, name)
		var ids [2][16]byte
		for i, r := range []report{tc.older, tc.newer} {
			p := openParams(t)
			p.PhoneMAC = mac
			o, err := s.OpenIncident(pgtest.Context(t), p)
			if err != nil {
				t.Fatal(err)
			}
			ids[i] = o.IncidentID
			if _, err := owner.Exec(pgtest.Context(t), `UPDATE op.incidents SET state = $2, last_screen = $3,
				t2 = CASE WHEN $2 = 'dispatching' THEN clock_timestamp() END WHERE id = $1`, ids[i], r.state, r.screen); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond)
		}
		o, err := bridge.OpenIncidentForCaller(pgtest.Context(t), []crypto.MAC{mac})
		if err != nil || o == (dispatch.OpenReport{}) || o.IncidentID != ids[tc.want] {
			t.Errorf("%s: found the wrong report (%+v, %v), want number %d", name, o, err, tc.want+1)
		}
	}
}
