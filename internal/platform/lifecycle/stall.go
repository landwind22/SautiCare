package lifecycle

import (
	"context"
	"time"
)

// abandonAfter is how long a stalled term may take to return once it is
// cancelled: longer than any one database call or provider call.
const abandonAfter = 10 * time.Second

// Stalled is the error of a term that StepDownOnStall ended.
type Stalled struct{ ended chan struct{} }

func (*Stalled) Error() string { return "lifecycle: the leader's loop has stalled" }

// Ended is closed once the work of the term has returned. Work that ignores its
// context may never return.
func (s *Stalled) Ended() <-chan struct{} { return s.ended }

// Running reports whether the work of the term still has not returned.
func (s *Stalled) Running() bool {
	select {
	case <-s.ended:
		return false
	default:
		return true
	}
}

// StepDownOnStall is run, one leader term, for as long as lastProgress moves.
// The leader's lock lives on a connection of its own, so a loop that is stuck
// keeps the lock and no standby takes over (F-20). When lastProgress is older
// than limit, StepDownOnStall cancels run and returns a *Stalled: at the latest
// abandonAfter later, whether run has returned or not. A term starts with the
// full limit, whatever an earlier one left behind.
func StepDownOnStall(ctx context.Context, lastProgress func() time.Time, limit time.Duration, run func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan struct{})
	var err error
	go func() { defer close(ended); err = run(ctx) }()
	for seen := time.Now(); ; {
		if last := lastProgress(); last.After(seen) {
			seen = last
		}
		idle := time.Since(seen)
		if idle >= limit {
			break
		}
		select {
		case <-ended:
			return err
		case <-time.After(limit - idle):
		}
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(min(limit, abandonAfter)):
	}
	return &Stalled{ended}
}
