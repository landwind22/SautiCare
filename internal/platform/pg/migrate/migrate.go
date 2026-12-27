// Package migrate is Sauti's forward-only schema migrator (ADR-0010).
//
// Each store embeds its migrations as migrations/NNNN_name.sql. A migration
// runs once, in its own transaction, under a session advisory lock so
// concurrent deploys serialise. The sha256 of every applied file is recorded;
// if an applied file is later edited or removed the migrator refuses to run,
// before applying anything, because the database would no longer match what
// its history says it ran. Problems are fixed forward with a new migration —
// there are no down migrations.
//
// A migration waits only a short time for each lock and then starts again, a
// few times (F-18): while it waits, every write to the table waits behind it.
package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrChecksumMismatch reports an applied migration whose file has changed.
var ErrChecksumMismatch = errors.New("migrate: applied migration file has changed")

// ErrMissingMigration reports an applied migration whose file is gone.
var ErrMissingMigration = errors.New("migrate: applied migration file is missing")

var fileName = regexp.MustCompile(`^[0-9]{4}_[a-z0-9_]+\.sql$`)

// How long a migration waits for one lock, and how long after each refusal it
// is tried again: at most 19 s in all for a file that needs one lock. No
// statement may run for longer than statementTimeout; a file that needs more
// sets its own with SET LOCAL.
var (
	lockTimeout = 3 * time.Second
	retryAfter  = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
)

const statementTimeout = time.Minute

var watchTimeout = 5 * time.Second // each step of watchHolders

const ledgerDDL = `CREATE TABLE IF NOT EXISTS public.schema_migrations (
	version    text PRIMARY KEY,
	sha256     text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT clock_timestamp()
)`

type file struct {
	version, sha, body string
}

func load(fsys fs.FS) ([]file, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	var out []file
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !fileName.MatchString(e.Name()) {
			return nil, fmt.Errorf("migrate: bad migration file name %q (want NNNN_name.sql)", e.Name())
		}
		b, err := fs.ReadFile(fsys, path.Join("migrations", e.Name()))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		out = append(out, file{
			version: strings.TrimSuffix(e.Name(), ".sql"),
			sha:     hex.EncodeToString(sum[:]),
			body:    string(b),
		})
	}
	slices.SortFunc(out, func(a, b file) int { return strings.Compare(a.version, b.version) })
	return out, nil
}

// Run applies pending migrations from fsys to the database behind conn and
// returns the versions it applied, in order.
func Run(ctx context.Context, conn *pgx.Conn, store string, fsys fs.FS) ([]string, error) {
	files, err := load(fsys)
	if err != nil {
		return nil, err
	}
	lockKey := "sauti-migrate:" + store
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", lockKey); err != nil {
		return nil, fmt.Errorf("migrate: lock: %w", err)
	}
	defer func() {
		// Unlock on a fresh, bounded context so a cancelled ctx cannot leak
		// the lock and a stalled connection cannot hang the migrator.
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(uctx, "SELECT pg_advisory_unlock(hashtext($1))", lockKey)
	}()
	if _, err := conn.Exec(ctx, ledgerDDL); err != nil {
		return nil, fmt.Errorf("migrate: ledger: %w", err)
	}
	applied := map[string]string{}
	rows, err := conn.Query(ctx, "SELECT version, sha256 FROM public.schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("migrate: read ledger: %w", err)
	}
	for rows.Next() {
		var v, s string
		if err := rows.Scan(&v, &s); err != nil {
			rows.Close()
			return nil, err
		}
		applied[v] = s
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Check the whole recorded history against the files before applying
	// anything: a pending file must never run when an applied one is gone
	// or has changed.
	shaOf := make(map[string]string, len(files))
	for _, f := range files {
		shaOf[f.version] = f.sha
	}
	for _, v := range slices.Sorted(maps.Keys(applied)) {
		sha, ok := shaOf[v]
		if !ok {
			return nil, fmt.Errorf("%w: %s/%s", ErrMissingMigration, store, v)
		}
		if sha != applied[v] {
			return nil, fmt.Errorf("%w: %s/%s", ErrChecksumMismatch, store, v)
		}
	}

	var done []string
	for _, f := range files {
		if _, ok := applied[f.version]; ok {
			continue
		}
		if err := applyPatiently(ctx, conn, f); err != nil {
			return done, fmt.Errorf("migrate: %s/%s: %w", store, f.version, err)
		}
		done = append(done, f.version)
	}
	return done, nil
}

// applyPatiently applies f, starting again when it could not get its locks. The
// last refusal names the sessions in its way.
func applyPatiently(ctx context.Context, conn *pgx.Conn, f file) error {
	for _, wait := range retryAfter {
		if err := apply(ctx, conn, f); !lockRefused(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	holders := watchHolders(ctx, conn)
	err := apply(ctx, conn, f)
	if who := holders(); lockRefused(err) {
		return fmt.Errorf("%w (tried %d times; in its way was %s)", err, len(retryAfter)+1, who)
	}
	return err
}

// lockRefused reports that lock_timeout passed, or that PostgreSQL chose this
// migration to end a deadlock: a file that alters two tables can meet a
// transaction that takes them in the other order.
func lockRefused(err error) bool {
	const lockNotAvailable, deadlockDetected = "55P03", "40P01"
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == lockNotAvailable || pe.Code == deadlockDetected)
}

// watchHolders asks, from a second connection, which sessions block conn: once
// its lock is refused, nobody can tell any more. It connects before it returns,
// so that it is watching when the caller starts to wait. The result stops the
// watch and gives the last answer.
func watchHolders(ctx context.Context, conn *pgx.Conn) func() string {
	const unknown = "an unknown session"
	cctx, cancel := context.WithTimeout(ctx, watchTimeout)
	defer cancel()
	c, err := pgx.ConnectConfig(cctx, conn.Config())
	if err != nil {
		return func() string { return unknown }
	}
	stop, last := make(chan struct{}), make(chan string, 1)
	go func() {
		who := unknown
		defer func() { last <- who }()
		defer func() {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), watchTimeout)
			defer cancel()
			_ = c.Close(cctx)
		}()
		for {
			var now *string
			qctx, cancel := context.WithTimeout(ctx, watchTimeout)
			if err := c.QueryRow(qctx, `SELECT string_agg(format('pid %s (%s)', pid, application_name), ', ')
				FROM pg_stat_activity WHERE pid = ANY (pg_blocking_pids($1))`, conn.PgConn().PID()).Scan(&now); err == nil && now != nil {
				who = *now
			}
			cancel()
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-time.After(lockTimeout / 10):
			}
		}
	}()
	return func() string { close(stop); return <-last }
}

func apply(ctx context.Context, conn *pgx.Conn, f file) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = %d; SET LOCAL statement_timeout = %d",
		lockTimeout.Milliseconds(), statementTimeout.Milliseconds())); err != nil {
		return err
	}
	// No arguments: pgx uses the simple protocol, so a file may hold many statements.
	if _, err := tx.Exec(ctx, f.body); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO public.schema_migrations (version, sha256) VALUES ($1, $2)", f.version, f.sha); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
