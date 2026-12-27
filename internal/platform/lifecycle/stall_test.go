package lifecycle

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const limit = 2 * time.Minute

// progress is a loop's record of when it last got somewhere.
type progress struct{ at atomic.Pointer[time.Time] }

func (p *progress) touch() { now := time.Now(); p.at.Store(&now) }
func (p *progress) last() time.Time {
	if at := p.at.Load(); at != nil {
		return *at
	}
	return time.Time{}
}

func stalled(t *testing.T, err error) *Stalled {
	t.Helper()
	s, ok := errors.AsType[*Stalled](err)
	if !ok {
		t.Fatalf("err = %v, want a stalled term", err)
	}
	return s
}

// F-20: a loop that hangs loses leadership once the limit has passed, counted
// from its last progress.
func TestABlockedLoopLosesLeadership(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p progress
		start := time.Now()
		s := stalled(t, StepDownOnStall(t.Context(), p.last, limit, func(ctx context.Context) error {
			time.Sleep(time.Minute)
			p.touch()
			<-ctx.Done()
			return ctx.Err()
		}))
		if took := time.Since(start); took != time.Minute+limit || s.Running() {
			t.Fatalf("stepped down after %v, still running %v; want %v and ended", took, s.Running(), time.Minute+limit)
		}
	})
}

// Work that ignores its context cannot be stopped: the term ends without it.
func TestAStalledLoopThatCannotBeStoppedIsAbandoned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p progress
		stuck, start := make(chan struct{}), time.Now()
		s := stalled(t, StepDownOnStall(t.Context(), p.last, limit, func(context.Context) error { <-stuck; return nil }))
		if took := time.Since(start); took != limit+10*time.Second || !s.Running() {
			t.Fatalf("stepped down after %v, still running %v; want %v and running", took, s.Running(), limit+10*time.Second)
		}
		close(stuck)
		<-s.Ended()
		if s.Running() {
			t.Fatal("still running after it returned")
		}
	})
}

// A slow loop that gets somewhere within the limit leads for as long as it
// runs, also when an earlier term's progress is old; its own result is kept.
func TestASlowLoopKeepsLeadership(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p progress
		p.touch()
		time.Sleep(time.Hour)
		done := errors.New("a result")
		if err := StepDownOnStall(t.Context(), p.last, limit, func(ctx context.Context) error {
			for range 100 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(limit - time.Second):
				}
				p.touch()
			}
			return done
		}); !errors.Is(err, done) {
			t.Fatalf("err = %v, want the loop's own result", err)
		}
	})
}

func TestShutdownIsNotAStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		err := StepDownOnStall(ctx, func() time.Time { return time.Time{} }, limit, func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want the term's own", err)
		}
	})
}
