// Package lifecycle ends a process, or one leader term, in order: what runs
// is stopped and waited for before what it uses is closed (ADR-0035).
package lifecycle

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// How long Await waits for the loops, and Close for the pool. A leader needs at
// most 5 s to release its lock (pg.RunAsLeader) once its work has stopped.
const (
	stopTimeout  = 10 * time.Second
	closeTimeout = 5 * time.Second
)

// ErrNotStopped reports a loop that was still running when Await stopped
// waiting for it. The process exits all the same, which closes its database
// sessions and so frees any lock they hold.
var ErrNotStopped = errors.New("lifecycle: a loop did not stop in time")

// Await blocks until ctx ends, a listener fails (failed) or one of loops
// returns. It then cancels the loops (stop) and waits for all of them, at most
// stopTimeout. Each of loops gives one result, when its goroutine has ended.
//
// A leader holds a pool connection until its context ends, and closing the
// pool waits for every connection. A process that closed its pool first would
// hang for ever with the lock held, and no standby could take over (F-16).
//
// Await returns the first failure; a cancelled loop and a closed server are
// not failures.
func Await(ctx context.Context, stop context.CancelFunc, failed <-chan error, loops ...<-chan error) error {
	ended := make(chan error, len(loops))
	for _, l := range loops {
		go func() { ended <- <-l }()
	}
	var err error
	running := len(loops)
	select {
	case <-ctx.Done():
	case err = <-failed:
	case err = <-ended:
		running--
	}
	err = failure(err)
	stop()
	late := time.After(stopTimeout)
	for ; running > 0; running-- {
		select {
		case lerr := <-ended:
			if err == nil {
				err = failure(lerr)
			}
		case <-late:
			return errors.Join(err, ErrNotStopped)
		}
	}
	return err
}

func failure(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Close calls closeAll and waits for it, at most closeTimeout. A pool's Close
// waits for every connection, so work that never gives one back would keep a
// stopped process alive.
func Close(closeAll func()) {
	done := make(chan struct{})
	go func() { defer close(done); closeAll() }()
	select {
	case <-done:
	case <-time.After(closeTimeout):
	}
}
