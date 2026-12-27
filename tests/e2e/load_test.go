//go:build integration && !race

package e2e

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/tests/load"
)

// ADR-0068: a mass emergency. 200 people dial the shared code at the same
// moment, and each answers all eight screens, five to ten times faster
// than a person would. Every report is kept and dispatched (or joined to the one it
// repeats), every caller hears that help is coming, and the answers stay within
// their budget. The race detector slows everything several times over, so this
// runs without it (tests/load/run.sh).
func TestTwoHundredCallersAtOnce(t *testing.T) {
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
			// Language, danger no, a category, adult, no specific sign, a ward,
			// a place, this number. One caller in three types a place that the
			// gazetteer does not know: such reports never join another.
			keys := []string{"", "1", "2", strconv.Itoa(1 + i%5), "3", "2", strconv.Itoa(1 + i/5%4), strconv.Itoa(1 + i/20%5), "1"}
			if i%3 == 0 {
				keys = slices.Replace(keys, 7, 8, "6", "behind the blue gate")
			}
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
				time.Sleep(250*time.Millisecond + rand.N(500*time.Millisecond)) //nolint:gosec // how fast a synthetic caller types
			}
		})
	}
	close(dial)
	callers.Wait()
	slices.Sort(times)
	at := func(q float64) time.Duration { return times[int(q*float64(len(times)-1))].Round(time.Millisecond) }
	t.Logf("%d answers to %d callers: p50 %v, p95 %v, slowest %v", len(times), load.Sessions, at(.5), at(.95), at(1))
	if at(.95) > load.AnswerP95 {
		t.Errorf("95 percent of the answers took up to %v, budget %v", at(.95), load.AnswerP95)
	}

	ctx := context.Background()
	ids, err := r.ro.ListIncidentIDs(ctx)
	if err != nil || len(ids) != load.Sessions {
		t.Fatalf("%d reports kept (%v), want %d", len(ids), err, load.Sessions)
	}
	open := 0
	for _, id := range ids {
		p, err := r.ro.Projection(ctx, id)
		if err != nil || p.LastScreen != 8 || p.T[2] == nil || p.State != incident.StateDispatching && p.State != incident.StateMerged {
			t.Fatalf("report %s was not dispatched: %s, screen %d, T2 %v (%v)", id, p.State, p.LastScreen, p.T[2], err)
		}
		if p.State == incident.StateDispatching {
			open++
		}
	}
	if open < load.Incidents {
		t.Fatalf("%d emergencies open at once, want at least %d: the callers are no longer spread out", open, load.Incidents)
	}
	r.noDrift(t)
}
