package pgtest

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"syscall"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/platform/pg"
)

// ReleasesItsLock runs a process (its run function) whose admin port is taken,
// and fails the test unless the process returns that error soon and leaves the
// leader lock key free for a standby (F-16). started is the message that the
// process logs once it runs: the log holds it there until it leads, so that the
// failure always finds the lock held.
func (c *TestCluster) ReleasesItsLock(t *testing.T, key int64, started string, run func(*slog.Logger) error) {
	t.Helper()
	taken, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	t.Setenv("SAUTI_ADMIN_ADDR", taken.Addr().String())

	super := c.Superuser(t, pg.StoreOperational)
	locked := func(want bool) bool {
		for range 100 {
			var held bool
			if err := super.QueryRow(Context(t), `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND objid = $1
				AND granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`, key).Scan(&held); err != nil {
				t.Error(err)
				return false
			}
			if held == want {
				return true
			}
			time.Sleep(50 * time.Millisecond)
		}
		return false
	}
	led := false
	log := slog.New(onMessage{started, func() { led = locked(true) }})
	done := make(chan error, 1)
	go func() { done <- run(log) }()
	select {
	case err := <-done:
		if !led || !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("led %v, returned %v; want a leader that reports the taken port", led, err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the process hangs with its leader lock held")
	}
	if !locked(false) {
		t.Fatal("the process has ended and its leader lock is still held")
	}
}

// onMessage is a log that calls f when the message msg is logged.
type onMessage struct {
	msg string
	f   func()
}

func (h onMessage) Enabled(context.Context, slog.Level) bool { return true }
func (h onMessage) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h onMessage) WithGroup(string) slog.Handler            { return h }
func (h onMessage) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.msg {
		h.f()
	}
	return nil
}
