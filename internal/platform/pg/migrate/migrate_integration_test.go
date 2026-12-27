//go:build integration

package migrate_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"sautihealth.com/sauti/internal/platform/pg/migrate"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

func conn(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	return pgtest.Connect(t, dsn)
}

func files() fstest.MapFS {
	return fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte("CREATE TABLE a (x int PRIMARY KEY);")},
		"migrations/0002_b.sql": {Data: []byte("CREATE TABLE b (y int REFERENCES a(x));\nCREATE INDEX b_y ON b(y);")},
	}
}

func TestMigrateAppliesInOrderOnce(t *testing.T) {
	c := conn(t, pgtest.EmptyDB(t))
	ctx := pgtest.Context(t)
	got, err := migrate.Run(ctx, c, "test", files())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "0001_a" || got[1] != "0002_b" {
		t.Fatalf("applied = %v", got)
	}
	again, err := migrate.Run(ctx, c, "test", files())
	if err != nil || len(again) != 0 {
		t.Fatalf("second run applied %v, err %v", again, err)
	}
}

// An applied migration is a historical record; editing it must stop the
// migrator rather than silently diverge from what production ran.
func TestMigrateRefusesChangedChecksum(t *testing.T) {
	c := conn(t, pgtest.EmptyDB(t))
	ctx := pgtest.Context(t)
	if _, err := migrate.Run(ctx, c, "test", files()); err != nil {
		t.Fatal(err)
	}
	edited := files()
	edited["migrations/0001_a.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE a (x bigint PRIMARY KEY);")}
	if _, err := migrate.Run(ctx, c, "test", edited); !errors.Is(err, migrate.ErrChecksumMismatch) {
		t.Fatalf("err = %v, want ErrChecksumMismatch", err)
	}
}

func ledgerVersions(ctx context.Context, t *testing.T, c *pgx.Conn) []string {
	t.Helper()
	rows, err := c.Query(ctx, "SELECT version FROM public.schema_migrations ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	v, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func tableExists(ctx context.Context, t *testing.T, c *pgx.Conn, name string) bool {
	t.Helper()
	var ok bool
	if err := c.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", name).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// CodeRabbit PR #3: an applied migration whose file is gone means fresh
// databases would no longer get it. The migrator must refuse, and apply
// nothing, rather than report success.
func TestMigrateRefusesMissingAppliedFile(t *testing.T) {
	c := conn(t, pgtest.EmptyDB(t))
	ctx := pgtest.Context(t)
	if _, err := migrate.Run(ctx, c, "test", files()); err != nil {
		t.Fatal(err)
	}
	gone := files()
	delete(gone, "migrations/0001_a.sql")
	gone["migrations/0003_c.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE c (z int);")}
	applied, err := migrate.Run(ctx, c, "test", gone)
	if !errors.Is(err, migrate.ErrMissingMigration) {
		t.Fatalf("err = %v, want ErrMissingMigration", err)
	}
	if len(applied) != 0 || tableExists(ctx, t, c, "c") {
		t.Fatalf("applied %v (table c exists: %v) despite the missing file", applied, tableExists(ctx, t, c, "c"))
	}
}

// CodeRabbit PR #3: the whole history is checked before anything runs. A new
// earlier-numbered file must not be applied when a later applied file has
// been edited.
func TestMigrateValidatesHistoryBeforeApplying(t *testing.T) {
	c := conn(t, pgtest.EmptyDB(t))
	ctx := pgtest.Context(t)
	if _, err := migrate.Run(ctx, c, "test", files()); err != nil {
		t.Fatal(err)
	}
	changed := files()
	changed["migrations/0000_early.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE early (x int);")}
	changed["migrations/0002_b.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE b (y bigint);")}
	applied, err := migrate.Run(ctx, c, "test", changed)
	if !errors.Is(err, migrate.ErrChecksumMismatch) {
		t.Fatalf("err = %v, want ErrChecksumMismatch", err)
	}
	if len(applied) != 0 || tableExists(ctx, t, c, "early") {
		t.Fatalf("applied %v (table early exists: %v) before refusing", applied, tableExists(ctx, t, c, "early"))
	}
	if got := ledgerVersions(ctx, t, c); len(got) != 2 || got[0] != "0001_a" || got[1] != "0002_b" {
		t.Fatalf("ledger = %v, want [0001_a 0002_b]", got)
	}
}

func TestMigrateSerializesConcurrentRunners(t *testing.T) {
	dsn := pgtest.EmptyDB(t)
	ctx := pgtest.Context(t)
	var wg sync.WaitGroup
	results := make([][]string, 2)
	errs := make([]error, 2)
	for i := range 2 {
		c := conn(t, dsn)
		wg.Go(func() { results[i], errs[i] = migrate.Run(ctx, c, "test", files()) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("concurrent run error: %v", err)
		}
	}
	if total := len(results[0]) + len(results[1]); total != 2 {
		t.Fatalf("files applied in total = %d, want 2 (%v)", total, results)
	}
}

func TestMigrateRollsBackFailedFile(t *testing.T) {
	c := conn(t, pgtest.EmptyDB(t))
	ctx := pgtest.Context(t)
	bad := fstest.MapFS{"migrations/0001_bad.sql": {Data: []byte("CREATE TABLE ok1 (x int);\nSELECT no_such_function();")}}
	if _, err := migrate.Run(ctx, c, "test", bad); err == nil {
		t.Fatal("failing migration reported success")
	}
	var n int
	if err := c.QueryRow(ctx, "SELECT count(*) FROM pg_tables WHERE tablename = 'ok1'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("partial migration left table behind (n=%d, err=%v)", n, err)
	}
}

func TestMigrateRejectsBadFileName(t *testing.T) {
	c := conn(t, pgtest.EmptyDB(t))
	bad := fstest.MapFS{"migrations/1_x.sql": {Data: []byte("SELECT 1;")}}
	if _, err := migrate.Run(pgtest.Context(t), c, "test", bad); err == nil {
		t.Fatal("badly named migration accepted")
	}
}

// addColumn is a migration that needs an exclusive lock on table a.
func addColumn() fstest.MapFS {
	fsys := files()
	fsys["migrations/0003_c.sql"] = &fstest.MapFile{Data: []byte("ALTER TABLE a ADD COLUMN z int;")}
	return fsys
}

// openRead leaves a transaction open that has read table a, as a forgotten
// psql session does, and returns its pid.
func openRead(ctx context.Context, t *testing.T, c *pgx.Conn) (tx pgx.Tx, pid int) {
	t.Helper()
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM (SELECT count(*) FROM a)").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// F-18: a migration that cannot get its lock lets the writes behind it go on,
// tries again a few times, and then fails naming the session in its way.
func TestMigrationGivesUpOnALockInsteadOfQueueingWrites(t *testing.T) {
	const lock = 500 * time.Millisecond
	dsn := pgtest.EmptyDB(t)
	c, ctx := conn(t, dsn), pgtest.Context(t)
	if _, err := migrate.Run(ctx, c, "test", files()); err != nil {
		t.Fatal(err)
	}
	tx, pid := openRead(ctx, t, conn(t, dsn))
	defer func() { _ = tx.Rollback(ctx) }()

	stop, slowest := make(chan struct{}), make(chan time.Duration, 1)
	writer := conn(t, dsn)
	go func() { // intake, writing to the same table all the while
		var worst time.Duration
		defer func() { slowest <- worst }()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			start := time.Now()
			if _, err := writer.Exec(ctx, "INSERT INTO a VALUES ($1)", i); err != nil {
				t.Errorf("write: %v", err)
				return
			}
			worst = max(worst, time.Since(start))
		}
	}()

	migrate.ShortWaits(t, lock, 50*time.Millisecond, 100*time.Millisecond)
	mctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	applied, err := migrate.Run(mctx, c, "test", addColumn())
	close(stop)
	worst := <-slowest // the writer has ended, whatever the checks find
	var pe *pgconn.PgError
	if len(applied) != 0 || !errors.As(err, &pe) || pe.Code != "55P03" {
		t.Fatalf("applied %v, err %v; want lock_not_available", applied, err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("pid %d ", pid)) {
		t.Fatalf("err = %v, want it to name pid %d", err, pid)
	}
	if worst < lock/2 || worst > lock+time.Second {
		t.Fatalf("the slowest write waited %v; want about the lock timeout, %v", worst, lock)
	}
}

// stalls is a connection whose server takes no more once the client says
// goodbye: a write then waits for its deadline, if it has one.
type stalls struct {
	net.Conn
	late chan struct{}
	once sync.Once
}

func (s *stalls) Write(b []byte) (int, error) {
	if len(b) > 0 && b[0] == 'X' { // Terminate
		<-s.late
		return 0, os.ErrDeadlineExceeded
	}
	return s.Conn.Write(b)
}

func (s *stalls) SetDeadline(t time.Time) error {
	if !t.IsZero() && !t.After(time.Now()) {
		s.once.Do(func() { close(s.late) })
	}
	return s.Conn.SetDeadline(t)
}

// The second connection, which only watches, cannot keep the migrator and its
// lock waiting when its goodbye is not taken.
func TestAStalledWatcherDoesNotHoldTheMigrationUp(t *testing.T) {
	dsn, ctx := pgtest.EmptyDB(t), pgtest.Context(t)
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	dial, dialled := cfg.DialFunc, 0
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if dialled++; dialled == 1 || err != nil {
			return c, err
		}
		return &stalls{Conn: c, late: make(chan struct{})}, nil
	}
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	if _, err := migrate.Run(ctx, c, "test", files()); err != nil {
		t.Fatal(err)
	}
	tx, pid := openRead(ctx, t, conn(t, dsn))
	defer func() { _ = tx.Rollback(ctx) }()
	migrate.ShortWaits(t, 200*time.Millisecond)
	done := make(chan error, 1)
	go func() { _, err := migrate.Run(ctx, c, "test", addColumn()); done <- err }()
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the migrator still waits for its watcher")
	}
	if dialled != 2 || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("pid %d ", pid)) {
		t.Fatalf("%d connections, err = %v; want a watcher that names pid %d", dialled, err, pid)
	}
}

func TestMigrationAppliesOnceTheLockIsFree(t *testing.T) {
	dsn := pgtest.EmptyDB(t)
	c, ctx := conn(t, dsn), pgtest.Context(t)
	if _, err := migrate.Run(ctx, c, "test", files()); err != nil {
		t.Fatal(err)
	}
	tx, _ := openRead(ctx, t, conn(t, dsn))
	freed := make(chan error, 1)
	go func() { time.Sleep(300 * time.Millisecond); freed <- tx.Rollback(ctx) }()
	migrate.ShortWaits(t, 100*time.Millisecond, 100*time.Millisecond, 500*time.Millisecond)
	applied, err := migrate.Run(ctx, c, "test", addColumn())
	if err != nil || len(applied) != 1 {
		t.Fatalf("applied %v, err %v; want the file applied after a retry", applied, err)
	}
	if err := <-freed; err != nil {
		t.Fatal(err)
	}
}

// The limits hold inside each file, a file may set its own, and neither
// outlives its transaction.
func TestMigrationsRunUnderTheirLimits(t *testing.T) {
	c, ctx := conn(t, pgtest.EmptyDB(t)), pgtest.Context(t)
	limits := "INSERT INTO limits SELECT current_setting('lock_timeout') || ' ' || current_setting('statement_timeout');"
	if _, err := migrate.Run(ctx, c, "test", fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte("CREATE TABLE limits (v text);" + limits)},
		"migrations/0002_b.sql": {Data: []byte("SET LOCAL statement_timeout = '10min';" + limits)},
	}); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := c.QueryRow(ctx, `SELECT string_agg(v, ', ' ORDER BY v DESC) || ', ' || current_setting('lock_timeout') || ' ' ||
		current_setting('statement_timeout') FROM limits`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "3s 1min, 3s 10min, 0 0"; got != want {
		t.Fatalf("limits %q, want %q", got, want)
	}
}

// A file that alters two tables meets a transaction that takes them in the
// other order. PostgreSQL ends one of the two after a second, and if that is
// the migration, it is run again.
func TestMigrationSurvivesADeadlock(t *testing.T) {
	dsn := pgtest.EmptyDB(t)
	c, other, ctx := conn(t, dsn), conn(t, dsn), pgtest.Context(t)
	if _, err := migrate.Run(ctx, c, "test", fstest.MapFS{"migrations/0001_a.sql": {Data: []byte("CREATE TABLE a (v int); CREATE TABLE b (v int);")}}); err != nil {
		t.Fatal(err)
	}
	tx, err := other.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The service never gives way, so the migration is the one that is ended.
	if _, err := tx.Exec(ctx, "SET LOCAL deadlock_timeout = '1min'; INSERT INTO b VALUES (1)"); err != nil {
		t.Skip("this role may not set deadlock_timeout: ", err)
	}
	service := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond) // the migration holds a and waits for b
		_, err := tx.Exec(ctx, "INSERT INTO a VALUES (1)")
		service <- errors.Join(err, tx.Commit(ctx))
	}()
	applied, err := migrate.Run(ctx, c, "test", fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte("CREATE TABLE a (v int); CREATE TABLE b (v int);")},
		"migrations/0002_b.sql": {Data: []byte("ALTER TABLE a ADD COLUMN w int; ALTER TABLE b ADD COLUMN w int;")},
	})
	if err != nil || len(applied) != 1 {
		t.Fatalf("applied %v, err %v; want the file applied after the deadlock", applied, err)
	}
	if err := <-service; err != nil {
		t.Fatalf("the service's transaction: %v", err)
	}
}
