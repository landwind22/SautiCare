//go:build integration

package opstore_test

import (
	"slices"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

// One phone can have several open reports. All of them are found, the ones that
// nobody has accepted first, so that one never stands for another. Which of them
// waits is seen for each: not one that its caller can go on with.
func TestEveryOpenReportOfACallerIsFound(t *testing.T) {
	c := pgtest.Cluster(t)
	s, bridge, owner := storeAs(t, c, "op_intake"), storeAs(t, c, "op_ivr"), c.Owner(t, pg.StoreOperational)
	type report struct {
		state  string
		screen int
		heard  time.Duration // how long ago its caller did something
	}
	const now, old = time.Minute, 11 * time.Minute
	for name, tc := range map[string]struct {
		older, newer report
		found        []int // 0: the older
		waits        []int
	}{
		"both can be gone on with":                {report{"dispatching", 7, now}, report{"dispatching", 7, now}, []int{1, 0}, nil},
		"the older cannot":                        {report{"dispatching", 7, old}, report{"dispatching", 7, now}, []int{1, 0}, []int{0}},
		"the newer cannot":                        {report{"dispatching", 7, now}, report{"dispatching", 7, old}, []int{1, 0}, []int{1}},
		"neither can":                             {report{"dispatching", 7, old}, report{"dispatching", 7, old}, []int{1, 0}, []int{1, 0}},
		"both are finished":                       {report{"dispatching", 8, now}, report{"dispatching", 8, now}, []int{1, 0}, []int{1, 0}},
		"the newer was given up at once":          {report{"dispatching", 8, now}, report{"intake", 1, now}, []int{0, 1}, []int{0}},
		"the older is accepted":                   {report{"assigned", 8, now}, report{"dispatching", 8, now}, []int{1, 0}, []int{1}},
		"the newer is accepted":                   {report{"dispatching", 8, now}, report{"assigned", 8, now}, []int{0, 1}, []int{0}},
		"both are accepted":                       {report{"assigned", 8, now}, report{"transporting", 8, now}, []int{1, 0}, nil},
		"the older is closed":                     {report{"closed", 8, now}, report{"dispatching", 8, now}, []int{1}, []int{1}},
		"the older was merged into a neighbour's": {report{"merged", 7, now}, report{"dispatching", 7, now}, []int{0, 1}, []int{0}},
	} {
		mac := crypto.MAC{KeyID: "dev:k:2", Sum: make([]byte, 32)}
		copy(mac.Sum, name)
		open := func(mac crypto.MAC, r report) uuid.UUID {
			p := openParams(t)
			p.PhoneMAC = mac
			o, err := s.OpenIncident(pgtest.Context(t), p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(pgtest.Context(t), `UPDATE op.incidents SET state = $2, last_screen = $3,
				t2 = CASE WHEN $2 = 'dispatching' THEN clock_timestamp() END WHERE id = $1`, o.IncidentID, r.state, r.screen); err != nil {
				t.Fatal(err)
			}
			if _, err := pgtest.Rewrite(pgtest.Context(t), owner, `UPDATE op.incident_events SET recorded_at = clock_timestamp() - $2 * interval '1 second'
				WHERE incident_id = $1 AND actor_kind = 'caller'`, o.IncidentID, r.heard.Seconds()); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond)
			return o.IncidentID
		}
		ids := []uuid.UUID{open(mac, tc.older), {}}
		if tc.older.state == "merged" {
			theirs := open(crypto.MAC{KeyID: "dev:k:2", Sum: append(make([]byte, 31), 9)}, report{"dispatching", 7, now})
			if _, err := owner.Exec(pgtest.Context(t), "UPDATE op.incidents SET merged_into = $2 WHERE id = $1", ids[0], theirs); err != nil {
				t.Fatal(err)
			}
			ids[0] = theirs
		}
		ids[1] = open(mac, tc.newer)

		reports, err := bridge.OpenReportsForCaller(pgtest.Context(t), []crypto.MAC{mac})
		if err != nil {
			t.Fatal(err)
		}
		var found, waiting []int
		for _, r := range reports {
			i := slices.Index(ids, r.IncidentID)
			state := []report{tc.older, tc.newer}[max(i, 0)]
			if want := (dispatch.OpenReport{IncidentID: r.IncidentID, Unaccepted: state.state == "dispatching" || state.state == "merged",
				Finished: state.screen == 8 || state.state == "merged"}); r != want {
				t.Errorf("%s: %+v, want %+v", name, r, want)
			}
			found = append(found, i)
			if waits, err := bridge.ReportWaits(pgtest.Context(t), r, 10*time.Minute); err != nil {
				t.Fatal(err)
			} else if waits {
				waiting = append(waiting, i)
			}
		}
		if !slices.Equal(found, tc.found) || !slices.Equal(waiting, tc.waits) {
			t.Errorf("%s: found %v and waiting %v, want %v and %v", name, found, waiting, tc.found, tc.waits)
		}
	}
}

// One look returns 20 reports at most. A finished one always waits, so reports that
// were begun later and can still be gone on with do not push it out.
func TestAFinishedReportIsAmongTheTwenty(t *testing.T) {
	c := pgtest.Cluster(t)
	ctx, s, owner := pgtest.Context(t), storeAs(t, c, "op_intake"), c.Owner(t, pg.StoreOperational)
	mac := crypto.MAC{KeyID: "dev:k:2", Sum: make([]byte, 32)}
	var finished uuid.UUID
	for i := range 22 {
		p := openParams(t)
		p.PhoneMAC = mac
		o, err := s.OpenIncident(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		screen := 7
		if i == 0 {
			finished, screen = o.IncidentID, 8
		}
		if _, err := owner.Exec(ctx, "UPDATE op.incidents SET state = 'dispatching', t2 = clock_timestamp(), last_screen = $2 WHERE id = $1", o.IncidentID, screen); err != nil {
			t.Fatal(err)
		}
	}
	reports, err := storeAs(t, c, "op_ivr").OpenReportsForCaller(ctx, []crypto.MAC{mac})
	if err != nil || len(reports) != 20 || !slices.ContainsFunc(reports, func(r dispatch.OpenReport) bool { return r.IncidentID == finished && r.Finished }) {
		t.Errorf("%d reports, %v; want 20 with the finished one", len(reports), err)
	}
}
