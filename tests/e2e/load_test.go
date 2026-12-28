//go:build integration && !race

package e2e

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"sautihealth.com/sauti/internal/config"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/tests/load"
)

// ADR-0068: a mass emergency. 200 people dial the shared code at the same
// moment, and each answers all eight screens, much faster than a person would. Every report is kept and dispatched (or joined to the one it
// repeats), every caller hears that help is coming, and the answers stay within
// their budget. The race detector slows everything several times over, so this
// runs without it (tests/load/run.sh).
func TestTwoHundredCallersAtOnce(t *testing.T) {
	// Fifty emergencies and more, of every kind, in every ward. One caller in
	// three types a place that the gazetteer does not know: such reports never
	// join another.
	t.Run("many emergencies", func(t *testing.T) {
		open := inTime(t, 500*time.Millisecond, func(i int) (category, ward int, place []string) {
			if i%3 == 0 {
				return 1 + i%5, 1 + i/5%4, []string{"6", "behind the blue gate"}
			}
			return 1 + i%5, 1 + i/5%4, []string{strconv.Itoa(1 + i/20%5)}
		})
		if open < load.Incidents {
			t.Errorf("%d emergencies open at once, want at least %d: the callers are no longer spread out", open, load.Incidents)
		}
	})
	// A bus crash at one market: every call may join every other, so all of
	// them wait for each other's decision, and one case is left. They type at 1.5
	// seconds for each key, still faster than people. At half a second this one
	// queue is close to its limit (ADR-0068), and a slow disk decides the result.
	t.Run("one accident", func(t *testing.T) {
		if open := inTime(t, 1500*time.Millisecond, func(int) (category, ward int, place []string) { return 1, 1, []string{"1"} }); open != 1 {
			t.Errorf("%d cases open for one accident", open)
		}
	})
}

// inTime plays a scene and reports how many cases are open after it. An answer waits for
// its commits. If an empty commit beside the callers takes half of their budget, the disk
// is busy with something else, and late answers say nothing about Sauti. Then, and only
// then, the scene is played again, at most twice. A report that is lost, not dispatched,
// joined to another emergency or not joined to its own always fails the test.
func inTime(t *testing.T, pace time.Duration, scene func(i int) (category, ward int, place []string)) (open int) {
	t.Helper()
	for run := 1; ; run++ {
		open, commit, late := callAtOnce(t, pace, scene)
		if late == "" || t.Failed() {
			return open
		}
		if commit <= load.AnswerP95/2 || run == 3 {
			t.Fatal(late)
		}
		t.Logf("%s, but the disk stood still: once more", late)
	}
}

// callAtOnce plays load.Sessions callers, who take pace for a key on average. It reports
// how many cases are open after them, the slowest empty commit beside them, and how
// their answers were late, if they were.
func callAtOnce(t *testing.T, pace time.Duration, scene func(i int) (category, ward int, place []string)) (open int, commit time.Duration, late string) {
	t.Helper()
	r := newIntakeRig(t)
	var (
		mu      sync.Mutex
		times   []time.Duration
		served  []string // the sessions of the callers who heard that help is coming
		refused int      // intake gave up at the budget and named the free number
		callers sync.WaitGroup
	)
	dial := make(chan struct{})
	for i := range load.Sessions {
		callers.Go(func() {
			s := r.ussd.Dial(fmt.Sprintf("+25677%07d", 5000000+i))
			category, ward, place := scene(i)
			// Language, danger no, a category, adult, no specific sign, a ward,
			// a place, this number.
			keys := slices.Concat([]string{"", "1", "2", strconv.Itoa(category), "3", "2", strconv.Itoa(ward)}, place, []string{"1"})
			<-dial
			for n, key := range keys {
				start := time.Now()
				screen, err := s.Send(key)
				took := time.Since(start)
				gaveUp := err == nil && took >= load.AnswerP95 && strings.Contains(screen.Text, "cannot take this request")
				mu.Lock()
				times = append(times, took)
				if gaveUp {
					refused++
				}
				mu.Unlock()
				if gaveUp {
					return
				}
				last := n == len(keys)-1
				if err != nil || screen.End != last || last && !strings.Contains(screen.Text, "HELP IS COMING") {
					t.Errorf("caller %d, screen %d: %+v %v", i, n, screen, err)
					return
				}
				time.Sleep(pace/2 + rand.N(pace)) //nolint:gosec // how fast a synthetic caller types
			}
			mu.Lock()
			served = append(served, s.ID())
			mu.Unlock()
		})
	}
	db, slowest := r.c.Owner(t, pg.StoreOperational), make(chan time.Duration, 1)
	measure, stop := context.WithCancel(t.Context())
	defer stop()
	go func() { slowest <- slowestCommit(measure, t, db) }()
	close(dial)
	callers.Wait()
	stop()
	slices.Sort(times)
	at := func(q float64) time.Duration { return times[int(q*float64(len(times)-1))].Round(time.Millisecond) }
	commit = (<-slowest).Round(time.Millisecond)
	t.Logf("%d answers to %d callers: p50 %v, p95 %v, slowest %v; one empty commit took up to %v", len(times), load.Sessions, at(.5), at(.95), at(1), commit)
	if refused > 0 || at(.95) > load.AnswerP95 {
		late = fmt.Sprintf("%d callers were refused, and 95 percent of the answers took up to %v, budget %v", refused, at(.95), load.AnswerP95)
	}

	ctx := context.Background()
	cfg, err := config.Load(os.DirFS("../../config"))
	if err != nil {
		t.Fatal(err)
	}
	joinable := func(p, q incident.Projection) bool {
		return p.Category == q.Category && p.LocationQuality != incident.QualityWard && q.LocationQuality != incident.QualityWard &&
			max(p.Zone.Col-q.Zone.Col, q.Zone.Col-p.Zone.Col, p.Zone.Row-q.Zone.Row, q.Zone.Row-p.Zone.Row) <= cfg.Intake.DedupMaxZoneDistance
	}
	ids, err := r.ro.ListIncidentIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reports, dispatched := map[uuid.UUID]incident.Projection{}, map[uuid.UUID]bool{}
	for _, id := range ids {
		p, err := r.ro.Projection(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		dispatched[id] = p.LastScreen == 8 && p.T[2] != nil && (p.State == incident.StateDispatching || p.State == incident.StateMerged)
		if p.State == incident.StateDispatching {
			open++
			for _, q := range reports { // dispatched and joined in one transaction, however late
				if q.State == incident.StateDispatching && joinable(p, q) {
					t.Errorf("reports %s and %s are both open, and may be one emergency", p.ID, q.ID)
				}
			}
		}
		reports[id] = p
	}
	if len(ids) > load.Sessions {
		t.Errorf("%d reports from %d callers", len(ids), load.Sessions)
	}
	rows, err := r.c.Owner(t, pg.StoreOperational).Query(ctx, "SELECT incident_id FROM op.sessions WHERE provider_session_id = ANY($1)", served)
	if err != nil {
		t.Fatal(err)
	}
	own, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil || len(own) != len(served) {
		t.Errorf("%d callers heard that help is coming, and %d have a report (%v)", len(served), len(own), err)
	}
	for _, id := range own {
		if !dispatched[id] {
			t.Errorf("a caller heard that help is coming, and their report %s was not dispatched, or is another caller's too: %+v", id, reports[id])
		}
		dispatched[id] = false // each has their own
	}
	for id, p := range reports {
		if p.MergedInto == nil {
			continue
		}
		into := reports[*p.MergedInto]
		if into.MergedInto != nil || !joinable(p, into) {
			t.Errorf("report %s (%s, %s, zone %v) joined %s (%s, %s, zone %v), which may be another emergency",
				id, p.Category, p.LocationQuality, *p.Zone, into.ID, into.Category, into.LocationQuality, *into.Zone)
		}
	}
	r.noDrift(t)
	return open, commit, late
}

// slowestCommit commits nothing, again and again, until ctx ends. Each answer waits for a
// commit or more, and a disk that is busy with something else makes them slow.
func slowestCommit(ctx context.Context, t *testing.T, db *pgx.Conn) (slowest time.Duration) {
	for ctx.Err() == nil {
		start := time.Now()
		one, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := db.Exec(one, "SELECT pg_logical_emit_message(true, 'load', '')")
		cancel()
		slowest = max(slowest, time.Since(start)) // also of one that the end of the measurement cut off
		if err != nil && ctx.Err() == nil {
			t.Errorf("an empty commit: %v", err)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return slowest
}
