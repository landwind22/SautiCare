package main

import (
	"slices"
	"testing"
	"uuid"

	"sautihealth.com/sauti/internal/audit"
)

// An entry that a slow write commits while the stores are compared is not a gap,
// and it hides none.
func TestASlowWriteIsNoGap(t *testing.T) {
	queued, came, lost := uuid.NewV7(), uuid.NewV7(), uuid.NewV7()
	gap := func(problem string, id uuid.UUID) audit.Gap { return audit.Gap{Problem: problem, ID: id} }
	all := []audit.Gap{gap(audit.GapNotInLog, queued), gap(audit.GapNotInLog, came), gap(audit.GapNotInLog, lost),
		gap(audit.GapTimes, came), gap(audit.GapUnread, queued)}
	left, waiting := arrived(all, map[uuid.UUID]bool{queued: true}, map[uuid.UUID]bool{came: true})
	if !slices.Equal(left, []audit.Gap{all[2], all[3], all[4]}) || waiting != 1 {
		t.Errorf("%d waiting, left %v; want 1, and the lost entry and the two other gaps", waiting, left)
	}
}
