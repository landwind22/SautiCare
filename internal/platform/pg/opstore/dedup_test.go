package opstore

import (
	"math"
	"slices"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/incident"
)

// ADR-0068: two decisions exclude each other exactly when one case can concern
// both calls. A missing lock lets two calls about one emergency both survive,
// or wait for each other for ever; one too many makes a caller wait for an
// emergency elsewhere.
func TestJoinLocksMeetExactlyWhenOneCaseCanConcernBoth(t *testing.T) {
	const col, row = 906, 84
	for dist := range 3 {
		mine := joinLocks("trauma", incident.Zone{Col: col, Row: row}, dist)
		if !slices.IsSorted(mine) {
			t.Fatalf("locks not in order: %v", mine)
		}
		for dc := -5; dc <= 5; dc++ {
			for dr := -5; dr <= 5; dr++ {
				for category, may := range map[string]bool{"trauma": max(dc, -dc) <= 2*dist && max(dr, -dr) <= 2*dist, "breathing": false} {
					other := joinLocks(category, incident.Zone{Col: col + dc, Row: row + dr}, dist)
					if meet := slices.ContainsFunc(other, func(k int32) bool { return slices.Contains(mine, k) }); meet != may {
						t.Errorf("distance %d, %s %+d %+d zones away: share a lock %v, want %v", dist, category, dc, dr, meet, may)
					}
				}
			}
		}
	}
}

// The SQL prefilter only narrows the candidates; intake.DedupRule.Survivor
// applies the exact window. A fractional window must therefore round up: a
// truncated prefilter would drop a call Survivor accepts (15m500ms -> 900 s
// excludes a call 15m250ms away).
func TestPrefilterSecondsRoundsUp(t *testing.T) {
	for _, tc := range []struct {
		w    time.Duration
		want int32
	}{
		{15 * time.Minute, 900},
		{15*time.Minute + 500*time.Millisecond, 901},
		{time.Second, 1},
		{time.Nanosecond, 1},
		{1500 * time.Millisecond, 2},
	} {
		got, err := prefilterSeconds(tc.w)
		if err != nil || got != tc.want {
			t.Errorf("prefilterSeconds(%v) = %d, %v; want %d", tc.w, got, err, tc.want)
		}
	}
	if _, err := prefilterSeconds(time.Duration(math.MaxInt64)); err == nil {
		t.Error("a window beyond int32 seconds was accepted")
	}
}
