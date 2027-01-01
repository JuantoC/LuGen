//go:build e2e

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/rogpeppe/go-internal/testscript"

	"github.com/JuantoC/LuGen/internal/core/db"
)

// binDirEnv carries the directory of the compiled lugen binary from TestMain to each script.
const binDirEnv = "LUGEN_E2E_BIN_DIR"

const (
	defaultTestDatabaseURL = "postgresql://lugen:lugen@localhost:5432/lugen_test"
	defaultPostgresPort    = "5432"
	wrongPassword          = "contrasena-incorrecta"
	// dbHeldEnv marks, inside a script, that it already holds the test database.
	dbHeldEnv = "LUGEN_E2E_DB_HELD"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "lugen-e2e")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := buildPrograms(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.Setenv(binDirEnv, dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

// buildPrograms compiles the real binary, and lugentest for the scripts that need profiles of their own.
func buildPrograms(dir string) error {
	return errors.Join(
		build(filepath.Join(dir, "lugen"), "github.com/JuantoC/LuGen/cmd/lugen"),
		build(filepath.Join(dir, "lugentest"), "github.com/JuantoC/LuGen/e2e/testdata/lugentest"),
	)
}

// build instruments the binary if GOCOVERDIR is set, so the scripts add to the coverage
// (https://go.dev/doc/build-cover).
func build(output, pkg string) error {
	args := []string{"build", "-o", output}
	if os.Getenv("GOCOVERDIR") != "" {
		args = append(args, "-cover", "-covermode=atomic", "-coverpkg=github.com/JuantoC/LuGen/...")
	}
	//nolint:gosec // G204: builds this module's own binaries; the arguments are fixed above.
	out, err := exec.CommandContext(context.Background(), "go", append(args, pkg)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("build %s: %w\n%s", pkg, err, out)
	}
	return nil
}

// quietT prints the log of a script only if it fails, also with -v: several scripts provoke a refused
// connection on purpose, and in the log of a passing one it reads as a test database that is down.
type quietT struct{ *testing.T }

func (t quietT) Run(name string, f func(testscript.T)) {
	t.T.Run(name, func(t *testing.T) { f(quietT{t}) })
}

func (quietT) Verbose() bool { return false }

func TestScripts(t *testing.T) {
	// testscript runs the scripts in parallel and they all share lugen_test: the scripts that reset
	// or inspect its tables take it for themselves until they end, so one cannot drop or create the
	// tables another one is asserting on.
	var dbMu sync.Mutex
	testscript.RunT(quietT{t}, testscript.Params{
		Dir: "testdata/script",
		Setup: func(env *testscript.Env) error {
			env.Values[scriptStateKey{}] = newScriptState()
			env.Setenv("PATH", os.Getenv(binDirEnv)+string(os.PathListSeparator)+env.Getenv("PATH"))
			env.Setenv(profilesEnv, filepath.Join(env.WorkDir, "profiles"))
			return setTestDatabase(env)
		},
		Cmds: map[string]func(ts *testscript.TestScript, neg bool, args []string){
			"exitcode":        cmdExitCode,
			"resetdb":         holdingDatabase(&dbMu, cmdResetDB),
			"pendingdb":       holdingDatabase(&dbMu, cmdPendingDB),
			"migrateto":       holdingDatabase(&dbMu, cmdMigrateTo),
			"dbtable":         holdingDatabase(&dbMu, cmdDBTable),
			"seeditem":        holdingDatabase(&dbMu, cmdSeedItem),
			"itemstatus":      holdingDatabase(&dbMu, cmdItemStatus),
			"emptytable":      holdingDatabase(&dbMu, cmdEmptyTable),
			"rejectcommit":    holdingDatabase(&dbMu, cmdRejectCommit),
			"enqueuekind":     holdingDatabase(&dbMu, cmdEnqueueKind),
			"stagejobs":       holdingDatabase(&dbMu, cmdStageJobs),
			"seedjob":         holdingDatabase(&dbMu, cmdSeedJob),
			"jobperitem":      holdingDatabase(&dbMu, cmdJobPerItem),
			"rejectenqueue":   holdingDatabase(&dbMu, cmdRejectEnqueue),
			"allowenqueue":    holdingDatabase(&dbMu, cmdAllowEnqueue),
			"everyjob":        holdingDatabase(&dbMu, cmdEveryJob),
			"rejectfetch":     holdingDatabase(&dbMu, cmdRejectFetch),
			"waitrejected":    holdingDatabase(&dbMu, cmdWaitRejected),
			"locktable":       holdingDatabase(&dbMu, cmdLockTable),
			"waitlocked":      holdingDatabase(&dbMu, cmdWaitLocked),
			"dumpitems":       holdingDatabase(&dbMu, cmdDumpItems),
			"waitblocked":     holdingDatabase(&dbMu, cmdWaitBlocked),
			"seednote":        holdingDatabase(&dbMu, cmdSeedNote),
			"seedarticle":     holdingDatabase(&dbMu, cmdSeedArticle),
			"setstatus":       holdingDatabase(&dbMu, cmdSetStatus),
			"itemreason":      holdingDatabase(&dbMu, cmdItemReason),
			"dumpresults":     holdingDatabase(&dbMu, cmdDumpResults),
			"fakeclaude":      cmdFakeClaude,
			"fakeclaudeabout": cmdFakeClaudeAbout,
			"hangclaude":      cmdHangClaude,
			"noclaude":        cmdNoClaude,
			"waitclaude":      cmdWaitClaude,
			"clauderuns":      cmdClaudeRuns,
			"maxclauderuns":   cmdMaxClaudeRuns,
			"heldclaude":      cmdHeldClaude,
			"releaseclaude":   cmdReleaseClaude,
			"holdsave":        holdingDatabase(&dbMu, cmdHoldSave),
			"finishsave":      holdingDatabase(&dbMu, cmdFinishSave),
			"servefeed":       cmdServeFeed,
			"feedstatus":      cmdFeedStatus,
			"feedrequests":    cmdFeedRequests,
			"feedprofile":     cmdFeedProfile,
			"waitmigrating":   holdingDatabase(&dbMu, cmdWaitMigrating),
			"unlocktable":     holdingDatabase(&dbMu, cmdUnlockTable),
			"muteport":        cmdMutePort,
			"waitdial":        cmdWaitDial,
			"killafter":       cmdKillAfter,
			"killlastafter":   cmdKillLastAfter,
			"signal":          cmdSignal,
			"signaluntildead": cmdSignalUntilDead,
			"exited":          cmdExited,
			"killedby":        cmdKilledBy,
			"fifo":            cmdFifo,
			"fillfifo":        cmdFillFifo,
		},
	})
}

// setTestDatabase points lugen at the test database and exposes to the scripts what they assert
// against: the address without credentials, the user:password pair, a URL with a wrong password, one that
// limits the pool to a single connection and one whose transactions are repeatable read by default.
func setTestDatabase(env *testscript.Env) error {
	raw := testDatabaseURL()
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("LUGEN_TEST_DATABASE_URL is not a valid url")
	}
	password, _ := u.User.Password()
	port := u.Port()
	if port == "" {
		port = defaultPostgresPort
	}
	wrong := *u
	wrong.User = url.UserPassword(u.User.Username(), wrongPassword)

	env.Setenv("LUGEN_DATABASE_URL", raw)
	env.Setenv("TEST_DB_ADDRESS", net.JoinHostPort(u.Hostname(), port)+u.Path)
	env.Setenv("TEST_DB_USERINFO", u.User.Username()+":"+password)
	env.Setenv("TEST_DB_WRONG_PASSWORD_URL", wrong.String())
	env.Setenv("TEST_DB_SINGLE_CONN_URL", withParameter(u, "pool_max_conns", "1"))
	env.Setenv("TEST_DB_REPEATABLE_READ_URL",
		withParameter(u, "options", `-c default_transaction_isolation=repeatable\ read`))
	return nil
}

func withParameter(base *url.URL, name, value string) string {
	u := *base
	query := u.Query()
	query.Set(name, value)
	// pgx takes a plus sign as it is, and not as a space.
	u.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	return u.String()
}

// cmdExitCode runs a program like exec and asserts its exact exit code: exitcode <n> <prog> [args...].
func cmdExitCode(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("usage: exitcode <n> <prog> [args...]")
	}
	want, err := strconv.Atoi(args[0])
	if err != nil {
		ts.Fatalf("exitcode: invalid code %q", args[0])
	}
	got := exitCode(ts, args[1], ts.Exec(args[1], args[2:]...))
	if got != want {
		ts.Fatalf("%s exit code = %d, want %d", args[1], got, want)
	}
}

// exitCode turns the result of ts.Exec into the process exit code; any other failure stops the script.
func exitCode(ts *testscript.TestScript, prog string, err error) int {
	if err == nil {
		return 0
	}
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		ts.Fatalf("exitcode: run %s: %v", prog, err)
	}
	return exitErr.ExitCode()
}

func testDatabaseURL() string {
	if raw := os.Getenv("LUGEN_TEST_DATABASE_URL"); raw != "" {
		return raw
	}
	return defaultTestDatabaseURL
}

// withTestDatabase runs query on the test database, whatever LUGEN_DATABASE_URL the script set.
func withTestDatabase(ts *testscript.TestScript, query func(ctx context.Context, conn *pgx.Conn) error) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testDatabaseURL())
	if err != nil {
		ts.Fatalf("connect to the test database: %v", err)
	}
	defer func() {
		if err := conn.Close(ctx); err != nil {
			ts.Fatalf("close the test database connection: %v", err)
		}
	}()
	if err := query(ctx, conn); err != nil {
		ts.Fatalf("query the test database: %v", err)
	}
}

// holdingDatabase wraps a script command so that the script holds the test database, from its first
// such command until the script ends.
func holdingDatabase(
	mu *sync.Mutex,
	cmd func(ts *testscript.TestScript, neg bool, args []string),
) func(ts *testscript.TestScript, neg bool, args []string) {
	return func(ts *testscript.TestScript, neg bool, args []string) {
		if ts.Getenv(dbHeldEnv) == "" {
			mu.Lock()
			ts.Defer(mu.Unlock)
			ts.Setenv(dbHeldEnv, "1")
		}
		cmd(ts, neg, args)
	}
}

// resetSchema drops every table, but only in a test database: LUGEN_TEST_DATABASE_URL could point anywhere.
const resetSchema = `
DO $$ BEGIN
	IF current_database() NOT LIKE 'lugen\_test%' THEN
		RAISE EXCEPTION 'refusing to reset %: its name does not start with lugen_test', current_database();
	END IF;
	DROP SCHEMA public CASCADE;
	CREATE SCHEMA public;
END $$`

// cmdResetDB leaves the test database with no table at all, as before any migration: resetdb.
func cmdResetDB(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: resetdb")
	}
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, resetSchema)
		return err
	})
}

// cmdPendingDB leaves the database of resetdb with the goose table created and every migration pending: pendingdb.
func cmdPendingDB(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: pendingdb, after resetdb")
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, testDatabaseURL())
	ts.Check(err)
	defer pool.Close()
	migrator, err := db.NewMigrator(pool)
	ts.Check(err)
	_, upErr := migrator.Up(ctx)
	_, downErr := migrator.DownTo(ctx, 0)
	ts.Check(errors.Join(upErr, downErr, migrator.Close()))
}

// cmdMigrateTo applies the goose migrations up to a version and leaves the later ones pending: migrateto <version>.
func cmdMigrateTo(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: migrateto <version>, after resetdb")
	}
	version, err := strconv.ParseInt(args[0], 10, 64)
	ts.Check(err)
	ctx := context.Background()
	pool, err := db.Connect(ctx, testDatabaseURL())
	ts.Check(err)
	defer pool.Close()
	migrator, err := db.NewMigrator(pool)
	ts.Check(err)
	_, upErr := migrator.UpTo(ctx, version)
	ts.Check(errors.Join(upErr, migrator.Close()))
}

// cmdDBTable asserts that a table exists in the test database, or with ! that it does not: [!] dbtable <name>.
func cmdDBTable(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 1 {
		ts.Fatalf("usage: [!] dbtable <name>")
	}
	var exists bool
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", args[0]).Scan(&exists)
	})
	if exists == neg {
		ts.Fatalf("table %s exists = %t, want %t", args[0], exists, !neg)
	}
}
