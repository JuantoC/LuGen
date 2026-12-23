//go:build integration

package db_test

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"

	"github.com/JuantoC/LuGen/internal/core/db"
)

const (
	// migrationLockKey repeats the key of db.Migrate, "LuGen" in ASCII: the package does not export it.
	migrationLockKey int64 = 328385127790
	// migrateLimit bounds a Migrate that has everything it needs to finish.
	migrateLimit = 20 * time.Second
	// stepLimit bounds what another session does or waits for around a Migrate.
	stepLimit = 10 * time.Second

	duplicateTable = "42P07"
)

type versionRows struct {
	Version int64
	Rows    int
}

func withLimit(t *testing.T, limit time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	t.Cleanup(cancel)
	return ctx
}

// openSession opens a connection of its own to lugen_test. Closing it releases every lock it holds.
func openSession(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(withLimit(t, stepLimit), testDatabaseURL())
	if err != nil {
		t.Fatalf("open another session on lugen_test: %v", err)
	}
	t.Cleanup(func() { closeSession(t, conn) })
	return conn
}

func closeSession(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	if err := conn.Close(context.WithoutCancel(t.Context())); err != nil {
		t.Errorf("close a session on lugen_test: %v", err)
	}
}

func execSQL(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(withLimit(t, stepLimit), sql, args...); err != nil {
		t.Fatalf("exec %q error = %v", sql, err)
	}
}

// connectWithParam connects to lugen_test with one more parameter in the URL.
func connectWithParam(t *testing.T, key, value string) *pgxpool.Pool {
	t.Helper()
	u, err := url.Parse(testDatabaseURL())
	if err != nil {
		t.Fatal("LUGEN_TEST_DATABASE_URL is not a valid url")
	}
	query := u.Query()
	query.Set(key, value)
	u.RawQuery = query.Encode()
	pool, err := db.Connect(t.Context(), u.String())
	if err != nil {
		t.Fatalf("Connect(test database with %s=%s) error = %v", key, value, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// pendingDatabase leaves lugen_test with goose_db_version created and every goose and River migration pending.
// On an empty database goose retries the creation of its own table, and that hides the race.
func pendingDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := emptyDatabase(t)
	m := newMigrator(t, pool)
	migrateUp(t, m)
	migrateDownToZero(t, m)
	assertRelations(t, pool, "before Migrate()", true, "goose_db_version")
	assertRelations(t, pool, "before Migrate()", false, "content_items", "river_job", "river_migration")
	if t.Failed() {
		t.FailNow()
	}
	return pool
}

// createForeignContentItems empties lugen_test when the test ends: goose cannot migrate it with that table there.
func createForeignContentItems(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		if _, err := pool.Exec(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public"); err != nil {
			t.Errorf("reset lugen_test schema error = %v", err)
		}
	})
	if _, err := pool.Exec(t.Context(), "CREATE TABLE content_items (note TEXT)"); err != nil {
		t.Fatalf("create a foreign content_items: %v", err)
	}
}

// holdTable keeps a table locked by another session until release is called or the test ends.
func holdTable(t *testing.T, name string) (release func()) {
	t.Helper()
	conn := openSession(t)
	execSQL(t, conn, "BEGIN")
	execSQL(t, conn, "LOCK TABLE "+pgx.Identifier{name}.Sanitize()+" IN ACCESS EXCLUSIVE MODE")
	return func() {
		t.Helper()
		execSQL(t, conn, "COMMIT")
	}
}

// startMigrate runs Migrate in the background; the test does not end before it does.
func startMigrate(ctx context.Context, t *testing.T, pool *pgxpool.Pool) <-chan error {
	t.Helper()
	result := make(chan error, 1)
	logger := testLogger(t)
	var running sync.WaitGroup
	running.Go(func() { result <- db.Migrate(ctx, pool, logger) })
	t.Cleanup(running.Wait)
	return result
}

// waitUntil repeats a query that answers one boolean, spaced by the server, until it is true.
func waitUntil(t *testing.T, what, query string, args ...any) {
	t.Helper()
	conn, ctx := openSession(t), withLimit(t, stepLimit)
	for done := false; !done; {
		if err := conn.QueryRow(ctx, query, args...).Scan(&done); err != nil {
			t.Fatalf("wait until %s: %v", what, err)
		}
	}
}

func waitQueuedOn(t *testing.T, table string) {
	t.Helper()
	waitUntil(t, "Migrate() is queued on "+table, `
SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted AND relation = to_regclass($1)) FROM pg_sleep(0.02)`, table)
}

// waitBothMigrating waits until the pools with these application names are both inside Migrate: each one is
// queued on a lock or has already asked for the advisory lock.
func waitBothMigrating(t *testing.T, first, second string) {
	t.Helper()
	waitUntil(t, "both Migrate() overlap", `
SELECT count(DISTINCT application_name) = 2
FROM pg_sleep(0.02), pg_stat_activity
WHERE application_name IN ($1, $2) AND (wait_event_type = 'Lock' OR query ILIKE '%advisory_lock%')`, first, second)
}

// waitRefusedTheLock waits until the pool with this application name has asked for the advisory lock and did not
// get it: it is blocked on the lock, or it rests between two attempts. The 50 ms tell that rest from the instant
// between preparing a query and running it.
func waitRefusedTheLock(t *testing.T, name string) {
	t.Helper()
	waitUntil(t, "Migrate() waits for the advisory lock", `
SELECT EXISTS (
	SELECT FROM pg_stat_activity
	WHERE application_name = $1 AND query ILIKE '%advisory_lock%'
		AND (wait_event_type = 'Lock' OR (state = 'idle' AND state_change < clock_timestamp() - interval '50 ms'))
) FROM pg_sleep(0.02)`, name)
}

// assertLockHeld fails the test if another session can take the migration lock.
func assertLockHeld(t *testing.T, when string) {
	t.Helper()
	conn := openSession(t)
	var taken bool
	err := conn.QueryRow(withLimit(t, stepLimit), "SELECT pg_try_advisory_lock($1::bigint)", migrationLockKey).Scan(&taken)
	if err != nil {
		t.Fatalf("%s pg_try_advisory_lock error = %v", when, err)
	}
	if taken {
		t.Errorf("%s pg_try_advisory_lock from another session = true, want false: Migrate() does not hold the lock", when)
		execSQL(t, conn, "SELECT pg_advisory_unlock($1::bigint)", migrationLockKey)
	}
}

// assertLockFree fails the test if another session cannot take the migration lock, and leaves it free.
func assertLockFree(t *testing.T, when string) {
	t.Helper()
	conn := openSession(t)
	if _, err := conn.Exec(withLimit(t, stepLimit), "SELECT pg_advisory_lock($1::bigint)", migrationLockKey); err != nil {
		t.Fatalf("%s taking the migration lock from another session error = %v, want it released", when, err)
	}
	execSQL(t, conn, "SELECT pg_advisory_unlock($1::bigint)", migrationLockKey)
}

func assertDuplicateTable(t *testing.T, err error) {
	t.Helper()
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		t.Fatalf("Migrate() with a foreign content_items error = %v, want a *pgconn.PgError", err)
	}
	if pgErr.Code != duplicateTable {
		t.Errorf("Migrate() with a foreign content_items SQLSTATE = %s, want %s", pgErr.Code, duplicateTable)
	}
}

// migrateToTheEnd runs Migrate with a deadline and asserts that it leaves the whole schema.
func migrateToTheEnd(t *testing.T, pool *pgxpool.Pool, when string) {
	t.Helper()
	if err := db.Migrate(withLimit(t, migrateLimit), pool, testLogger(t)); err != nil {
		t.Fatalf("%s Migrate() error = %v, want nil", when, err)
	}
	assertRelations(t, pool, when, true, "content_items", "river_job", "river_migration")
}

func oneRowPerVersion(sources []*goose.Source) []versionRows {
	want := make([]versionRows, 0, len(sources))
	for _, source := range sources {
		want = append(want, versionRows{Version: source.Version, Rows: 1})
	}
	return want
}

func appliedGooseVersions(t *testing.T, pool *pgxpool.Pool) []versionRows {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
SELECT version_id, count(*) FROM goose_db_version
WHERE version_id > 0 AND is_applied GROUP BY version_id ORDER BY version_id`)
	if err != nil {
		t.Fatalf("query goose_db_version: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[versionRows])
	if err != nil {
		t.Fatalf("read goose_db_version: %v", err)
	}
	return got
}

func assertRiverVersionsNotRepeated(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	type lineVersion struct {
		line    string
		version int64
	}
	recorded := riverMigrations(t, pool)
	if len(recorded) == 0 {
		t.Errorf("river_migration is empty, want the River versions recorded")
	}
	seen := map[lineVersion]bool{}
	for _, m := range recorded {
		key := lineVersion{m.Line, m.Version}
		if seen[key] {
			t.Errorf("river_migration repeats line %q version %d, want it once", m.Line, m.Version)
		}
		seen[key] = true
	}
}

func TestCA1_TwoMigrateAtOnceApplyTheSchemaOnce(t *testing.T) {
	const firstName, secondName = "lugen_test_migrate_1", "lugen_test_migrate_2"
	pool := pendingDatabase(t)
	first := connectWithParam(t, "application_name", firstName)
	second := connectWithParam(t, "application_name", secondName)
	ctx := withLimit(t, migrateLimit)

	release := holdTable(t, "goose_db_version")
	firstResult, secondResult := startMigrate(ctx, t, first), startMigrate(ctx, t, second)
	waitBothMigrating(t, firstName, secondName)
	release()

	if err := <-firstResult; err != nil {
		t.Errorf("first concurrent Migrate() error = %v, want nil", err)
	}
	if err := <-secondResult; err != nil {
		t.Errorf("second concurrent Migrate() error = %v, want nil", err)
	}
	assertRelations(t, pool, "after both Migrate()", true, "content_items", "river_job", "river_migration")
	want := oneRowPerVersion(newMigrator(t, pool).ListSources())
	if diff := cmp.Diff(want, appliedGooseVersions(t, pool)); diff != "" {
		t.Errorf("after both Migrate() goose_db_version applied rows mismatch (-want +got):\n%s", diff)
	}
	assertRiverVersionsNotRepeated(t, pool)
}

func TestCA1_WaitingForTheLockDoesNotStallAConcurrentIndex(t *testing.T) {
	const waitingName = "lugen_test_migrate_waiting"
	pool := emptyDatabase(t)
	migrate(t, pool)
	holder := openSession(t)
	execSQL(t, holder, "SELECT pg_advisory_lock($1::bigint)", migrationLockKey)
	result := startMigrate(withLimit(t, migrateLimit), t, connectWithParam(t, "application_name", waitingName))
	waitRefusedTheLock(t, waitingName)

	const createIndex = "CREATE INDEX CONCURRENTLY content_items_status_test ON content_items (status)"
	if _, err := openSession(t).Exec(withLimit(t, stepLimit), createIndex); err != nil {
		t.Fatalf("CREATE INDEX CONCURRENTLY while Migrate() waits for the lock error = %v, want nil", err)
	}

	execSQL(t, holder, "SELECT pg_advisory_unlock($1::bigint)", migrationLockKey)
	if err := <-result; err != nil {
		t.Errorf("Migrate() after the lock was released error = %v, want nil", err)
	}
}

func TestCA3_MigrateGivesUpWhenTheLockIsNeverReleased(t *testing.T) {
	// Enough for an unlocked Migrate to finish: only the lock can make it run out of time.
	const patience = 3 * time.Second
	pool := emptyDatabase(t)
	execSQL(t, openSession(t), "SELECT pg_advisory_lock($1::bigint)", migrationLockKey)

	err := db.Migrate(withLimit(t, patience), pool, testLogger(t))

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Migrate() with the lock taken by another session error = %v, want context.DeadlineExceeded", err)
	}
	assertRelations(t, pool, "after giving up on the lock", false, "content_items", "river_job", "river_migration")
}

func TestCA4_MigrateHoldsTheLockWhileItRunsRiver(t *testing.T) {
	pool := emptyDatabase(t)
	migrate(t, pool)

	release := holdTable(t, "river_migration")
	result := startMigrate(withLimit(t, migrateLimit), t, pool)
	waitQueuedOn(t, "river_migration")
	assertLockHeld(t, "while Migrate() waits for river_migration,")
	release()

	if err := <-result; err != nil {
		t.Errorf("Migrate() after releasing river_migration error = %v, want nil", err)
	}
}

func TestCA5_MigrateReleasesTheLockAfterAGooseFailure(t *testing.T) {
	pool := pendingDatabase(t)
	createForeignContentItems(t, pool)

	release := holdTable(t, "goose_db_version")
	result := startMigrate(withLimit(t, migrateLimit), t, pool)
	waitQueuedOn(t, "goose_db_version")
	// Without this, a Migrate that never takes the lock would also leave it free.
	assertLockHeld(t, "before goose fails,")
	release()

	assertDuplicateTable(t, <-result)
	assertLockFree(t, "after goose failed,")
	if _, err := pool.Exec(t.Context(), "DROP TABLE content_items"); err != nil {
		t.Fatalf("drop the foreign content_items: %v", err)
	}
	migrateToTheEnd(t, pool, "after dropping the foreign content_items,")
}

func TestCA6_MigrateReleasesTheLockWhenItIsCanceled(t *testing.T) {
	pool := pendingDatabase(t)
	ctx, cancel := context.WithCancel(withLimit(t, migrateLimit))
	defer cancel()

	release := holdTable(t, "goose_db_version")
	result := startMigrate(ctx, t, pool)
	waitQueuedOn(t, "goose_db_version")
	assertLockHeld(t, "before canceling,")
	cancel()

	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Errorf("canceled Migrate() error = %v, want context.Canceled", err)
	}
	assertLockFree(t, "after canceling,")
	release()
	migrateToTheEnd(t, pool, "after a canceled run,")
}

func TestCA7_MigrateFinishesWithASingleConnectionPool(t *testing.T) {
	assertRelations(t, emptyDatabase(t), "before Migrate()", false, "content_items", "river_job", "river_migration")
	pool := connectWithParam(t, "pool_max_conns", "1")
	if got := pool.Config().MaxConns; got != 1 {
		t.Fatalf("pool MaxConns = %d, want 1", got)
	}

	migrateToTheEnd(t, pool, "with pool_max_conns=1,")
}

func TestCA8_AGooseFailureLeavesTheRiverTablesUncreated(t *testing.T) {
	pool := emptyDatabase(t)
	createForeignContentItems(t, pool)

	err := db.Migrate(withLimit(t, migrateLimit), pool, testLogger(t))

	assertDuplicateTable(t, err)
	assertRelations(t, pool, "after goose failed,", false, "river_job", "river_migration")
}
