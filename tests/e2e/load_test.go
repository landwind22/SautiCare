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
		open := callAtOnce(t, 500*time.Millisecond, func(i int) (category, ward int, place []string) {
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
		if open := callAtOnce(t, 1500*time.Millisecond, func(int) (category, ward int, place []string) { return 1, 1, []string{"1"} }); open != 1 {
			t.Errorf("%d cases open for one accident", open)
		}
	})
}

// callAtOnce plays load.Sessions callers, who take pace for a key on average,
// and reports how many cases are open after them.
func callAtOnce(t *testing.T, pace time.Duration, scene func(i int) (category, ward int, place []string)) (open int) {
	t.Helper()
	r := newIntakeRig(t)
	var (
		mu      sync.Mutex
		times   []time.Duration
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
				mu.Lock()
				times = append(times, took)
				mu.Unlock()
				last := n == len(keys)-1
				if err != nil || screen.End != last || last && !strings.Contains(screen.Text, "HELP IS COMING") {
					t.Errorf("caller %d, screen %d: %+v %v", i, n, screen, err)
					return
				}
				time.Sleep(pace/2 + rand.N(pace)) //nolint:gosec // how fast a synthetic caller types
			}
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
	commit := (<-slowest).Round(time.Millisecond)
	t.Logf("%d answers to %d callers: p50 %v, p95 %v, slowest %v; one empty commit took up to %v", len(times), load.Sessions, at(.5), at(.95), at(1), commit)
	if commit > load.AnswerP95/2 {
		t.Log("the disk stood still") // tests/load/run.sh looks for this
	}
	if at(.95) > load.AnswerP95 {
		t.Errorf("95 percent of the answers took up to %v, budget %v", at(.95), load.AnswerP95)
	}

	ctx := context.Background()
	ids, err := r.ro.ListIncidentIDs(ctx)
	if err != nil || len(ids) != load.Sessions {
		t.Fatalf("%d reports kept (%v), want %d", len(ids), err, load.Sessions)
	}
	cfg, err := config.Load(os.DirFS("../../config"))
	if err != nil {
		t.Fatal(err)
	}
	reports := map[uuid.UUID]incident.Projection{}
	for _, id := range ids {
		p, err := r.ro.Projection(ctx, id)
		if err != nil || p.LastScreen != 8 || p.T[2] == nil || p.State != incident.StateDispatching && p.State != incident.StateMerged {
			t.Fatalf("report %s was not dispatched: %s, screen %d, T2 %v (%v)", id, p.State, p.LastScreen, p.T[2], err)
		}
		if p.State == incident.StateDispatching {
			open++
		}
		reports[id] = p
	}
	for id, p := range reports {
		if p.MergedInto == nil {
			continue
		}
		into := reports[*p.MergedInto]
		if into.MergedInto != nil || into.Category != p.Category || p.LocationQuality == incident.QualityWard || into.LocationQuality == incident.QualityWard ||
			max(p.Zone.Col-into.Zone.Col, into.Zone.Col-p.Zone.Col, p.Zone.Row-into.Zone.Row, into.Zone.Row-p.Zone.Row) > cfg.Intake.DedupMaxZoneDistance {
			t.Errorf("report %s (%s, %s, zone %v) joined %s (%s, %s, zone %v), which may be another emergency",
				id, p.Category, p.LocationQuality, *p.Zone, into.ID, into.Category, into.LocationQuality, *into.Zone)
		}
	}
	r.noDrift(t)
	return open
}

// slowestCommit commits nothing, again and again, until ctx ends. Each answer waits for a
// commit or more, and a disk that is busy with something else makes them slow. So a
// failed run says whether it was the disk.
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
