package lifecycle

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// F-16, and CodeRabbit PR #10 (4557205801): whatever ends a process, its loops are
// cancelled and have returned before Await does, because what follows closes
// the pool whose connection a leader still holds.
func TestAwaitStopsThenWaitsForEveryLoop(t *testing.T) {
	listen := errors.New("listen tcp 127.0.0.1:9102: bind: address already in use")
	poison := errors.New("leader stopped on its own")
	for name, tc := range map[string]struct {
		end  func(stop context.CancelFunc, failed, loop chan error)
		want error
		late error // what the loop gives when it is cancelled, if not that
	}{
		"signal":                   {end: func(stop context.CancelFunc, _, _ chan error) { stop() }},
		"listener fails":           {end: func(_ context.CancelFunc, failed, _ chan error) { failed <- listen }, want: listen},
		"listener closed":          {end: func(_ context.CancelFunc, failed, _ chan error) { failed <- http.ErrServerClosed }},
		"a loop ends by itself":    {end: func(_ context.CancelFunc, _, loop chan error) { loop <- nil }},
		"a loop fails":             {end: func(_ context.CancelFunc, _, loop chan error) { loop <- poison }, want: poison},
		"a listener, then a loop":  {end: func(_ context.CancelFunc, failed, _ chan error) { failed <- listen }, want: listen, late: poison},
		"a signal, then a loop":    {end: func(stop context.CancelFunc, _, _ chan error) { stop() }, want: poison, late: poison},
		"a cancelled loop is fine": {end: func(_ context.CancelFunc, _, loop chan error) { loop <- context.Canceled }},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				failed, own := make(chan error, 1), make(chan error, 2)
				var stopped atomic.Int32
				leaders := []<-chan error{own}
				for range 2 {
					l := make(chan error, 1)
					leaders = append(leaders, l)
					go func() { // a leader: holds its connection until ctx ends, then unlocks
						<-ctx.Done()
						time.Sleep(time.Second)
						stopped.Add(1)
						l <- ctx.Err()
					}()
				}
				go func() { <-ctx.Done(); own <- cmp.Or(tc.late, ctx.Err()) }()
				time.Sleep(time.Minute)
				tc.end(stop, failed, own)
				if err := Await(ctx, stop, failed, leaders...); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
					t.Fatalf("Await = %v, want %v", err, tc.want)
				}
				if n := stopped.Load(); n != 2 {
					t.Fatalf("%d of 2 leaders had stopped", n)
				}
			})
		})
	}
}

// A loop that ignores its cancellation cannot keep the process, and the lock
// with it, alive.
func TestAwaitGivesUpOnALoopThatDoesNotStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		listen := errors.New("bind: address already in use")
		failed, stuck := make(chan error, 1), make(chan error, 1)
		failed <- listen
		start := time.Now()
		err := Await(ctx, stop, failed, stuck)
		if !errors.Is(err, ErrNotStopped) || !errors.Is(err, listen) || time.Since(start) != 10*time.Second {
			t.Fatalf("Await = %v after %v, want both faults after 10s", err, time.Since(start))
		}
		stuck <- nil // let Await's reader end with the test
	})
}

func TestCloseIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, never := time.Now(), make(chan struct{})
		Close(func() { <-never })
		if d := time.Since(start); d != 5*time.Second {
			t.Fatalf("a stuck close took %v, want 5s", d)
		}
		close(never)
		start = time.Now()
		Close(func() { time.Sleep(time.Second) })
		if d := time.Since(start); d != time.Second {
			t.Fatalf("a close of 1s took %v", d)
		}
	})
}

// Whoever stops a process twice does not cut its last work off: the second
// signal does nothing while the process ends in order.
func TestASecondSignalDoesNotCutTheShutdownOff(t *testing.T) {
	ctx, stop, release := Signals()
	defer release()
	for range 2 {
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		<-ctx.Done()
		stop()                            // as Await does
		time.Sleep(50 * time.Millisecond) // the default action of a second SIGTERM would end this test
	}
}
