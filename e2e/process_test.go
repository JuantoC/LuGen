//go:build e2e

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rogpeppe/go-internal/testscript"
)

const (
	// waitLimit bounds every wait of a script command for something lugen has to do first.
	waitLimit = 10 * time.Second
	// resendEvery spaces the repeated signals: two of them too close can count as one.
	resendEvery = 50 * time.Millisecond
	pipePage    = 4096
)

type scriptStateKey struct{}

// scriptState is what the commands of one script leave for the next ones.
type scriptState struct {
	// background is the command under test: wait forgets it, and its exit is asserted after wait.
	background *exec.Cmd
	mutePorts  map[string]*net.TCPListener
	fifos      map[string]int
	lock       *pgx.Conn
	feed       *feedServer
	save       *heldSave
}

func newScriptState() *scriptState {
	return &scriptState{mutePorts: map[string]*net.TCPListener{}, fifos: map[string]int{}}
}

func stateOf(ts *testscript.TestScript) *scriptState {
	state, ok := ts.Value(scriptStateKey{}).(*scriptState)
	if !ok {
		ts.Fatalf("the script has no state: Setup did not run")
	}
	return state
}

func backgroundCmd(ts *testscript.TestScript) *exec.Cmd {
	state := stateOf(ts)
	if state.background != nil {
		return state.background
	}
	cmds := ts.BackgroundCmds()
	if len(cmds) != 1 {
		ts.Fatalf("background commands = %d, want 1", len(cmds))
	}
	state.background = cmds[0]
	return state.background
}

// cmdMutePort leaves in an environment variable a local port that takes connections and never answers,
// until the script ends: muteport <variable>. The kernel completes the handshake, so nobody has to accept.
func cmdMutePort(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: muteport <variable>")
	}
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	ts.Check(err)
	ts.Defer(func() {
		if err := listener.Close(); err != nil {
			ts.Logf("muteport: close: %v", err)
		}
	})
	stateOf(ts).mutePorts[args[0]] = listener
	ts.Setenv(args[0], strings.TrimPrefix(listener.Addr().String(), "127.0.0.1:"))
}

// cmdWaitDial waits until a connection reaches a mute port, and keeps it open and unanswered until the
// script ends: waitdial <variable>.
func cmdWaitDial(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: waitdial <variable>")
	}
	// Without a muteport for that variable the listener is nil, and setting its deadline fails.
	listener := stateOf(ts).mutePorts[args[0]]
	ts.Check(listener.SetDeadline(time.Now().Add(waitLimit)))
	conn, err := listener.Accept()
	if err != nil {
		ts.Fatalf("waitdial: no connection reached the mute port: %v", err)
	}
	ts.Defer(func() {
		if err := conn.Close(); err != nil {
			ts.Logf("waitdial: close: %v", err)
		}
	})
}

// cmdKillAfter kills the background command if it is still running after a while, so that wait always
// returns and exited tells it apart from a command that ended by itself: killafter <duration>.
func cmdKillAfter(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: killafter <duration>")
	}
	limit, err := time.ParseDuration(args[0])
	ts.Check(err)
	process := backgroundCmd(ts).Process
	// The only possible error is that it already ended.
	time.AfterFunc(limit, func() { _ = process.Kill() })
}

func parseSignal(ts *testscript.TestScript, name string) syscall.Signal {
	switch name {
	case "INT":
		return syscall.SIGINT
	case "TERM":
		return syscall.SIGTERM
	}
	ts.Fatalf("unknown signal %q, want INT or TERM", name)
	return 0
}

// cmdSignal sends one signal to the background command: signal INT|TERM.
func cmdSignal(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: signal INT|TERM")
	}
	ts.Check(backgroundCmd(ts).Process.Signal(parseSignal(ts, args[0])))
}

// cmdSignalUntilDead repeats a signal until the background command ends; killafter is what bounds it:
// signaluntildead INT|TERM.
func cmdSignalUntilDead(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: signaluntildead INT|TERM")
	}
	signal, process := parseSignal(ts, args[0]), backgroundCmd(ts).Process
	ticker := time.NewTicker(resendEvery)
	defer ticker.Stop()
	err := process.Signal(signal)
	for ; err == nil; err = process.Signal(signal) {
		<-ticker.C
	}
	if !errors.Is(err, os.ErrProcessDone) {
		ts.Fatalf("signaluntildead: %v", err)
	}
}

// waitStatus tells how the background command ended; the script has to wait for it first.
func waitStatus(ts *testscript.TestScript) syscall.WaitStatus {
	state := backgroundCmd(ts).ProcessState
	if state == nil {
		ts.Fatalf("the background command has not ended: wait comes first")
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok {
		ts.Fatalf("no wait status on this system")
	}
	return status
}

// cmdExited asserts that the background command ended by itself with that exact code, and not by a
// signal: exited <n>.
func cmdExited(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: exited <n>")
	}
	if status := waitStatus(ts); !status.Exited() || strconv.Itoa(status.ExitStatus()) != args[0] {
		ts.Fatalf("background command ended with %q, want \"exit status %s\"", backgroundCmd(ts).ProcessState, args[0])
	}
}

// cmdKilledBy asserts that the background command died by that signal: killedby INT|TERM.
func cmdKilledBy(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: killedby INT|TERM")
	}
	want := parseSignal(ts, args[0])
	if status := waitStatus(ts); !status.Signaled() || status.Signal() != want {
		ts.Fatalf("background command ended with %q, want \"signal: %v\"", backgroundCmd(ts).ProcessState, want)
	}
}

// cmdFifo creates a named pipe that nobody reads, open until the script ends so that writing to it neither
// fails nor waits for a reader: fifo <file>.
func cmdFifo(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: fifo <file>")
	}
	path := ts.MkAbs(args[0])
	ts.Check(syscall.Mkfifo(path, 0o600))
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	ts.Check(err)
	ts.Defer(func() {
		if err := syscall.Close(fd); err != nil {
			ts.Logf("fifo: close: %v", err)
		}
	})
	stateOf(ts).fifos[args[0]] = fd
}

// cmdFillFifo leaves a pipe with no room, so the next write to it blocks: fillfifo <file>.
func cmdFillFifo(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: fillfifo <file>")
	}
	fd, ok := stateOf(ts).fifos[args[0]]
	if !ok {
		ts.Fatalf("fillfifo: %s is not a fifo of this script", args[0])
	}
	if err := writeUntilError(fd); !errors.Is(err, syscall.EAGAIN) {
		ts.Fatalf("fillfifo: %v", err)
	}
}

func writeUntilError(fd int) error {
	page := make([]byte, pipePage)
	for {
		if _, err := syscall.Write(fd, page); err != nil {
			return err
		}
	}
}

// cmdLockTable takes a table of the test database for a session of its own, until unlocktable or the end
// of the script; another call adds a table to the same session: locktable <name>.
func cmdLockTable(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: locktable <name>")
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	if stateOf(ts).lock == nil {
		beginLock(ts)
	}
	_, err := stateOf(ts).lock.Exec(ctx, "LOCK TABLE "+pgx.Identifier{args[0]}.Sanitize()+" IN ACCESS EXCLUSIVE MODE")
	ts.Check(err)
}

func beginLock(ts *testscript.TestScript) {
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	conn, err := pgx.Connect(ctx, testDatabaseURL())
	ts.Check(err)
	stateOf(ts).lock = conn
	ts.Defer(func() { releaseLock(ts) })
	_, err = conn.Exec(ctx, "BEGIN")
	ts.Check(err)
}

// cmdWaitLocked waits until another session is queued behind the lock of locktable, if a text is given with a
// query that contains it: waitlocked <name> [text].
func cmdWaitLocked(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 1 || len(args) > 2 {
		ts.Fatalf("usage: waitlocked <name> [text]")
	}
	text := strings.Join(args[1:], "")
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return waitForQueuedSession(ctx, conn, args[0], text)
	})
}

func waitForQueuedSession(ctx context.Context, conn *pgx.Conn, table, text string) error {
	const query = `
SELECT EXISTS (
	SELECT FROM pg_locks JOIN pg_stat_activity USING (pid)
	WHERE NOT granted AND relation = to_regclass($1) AND strpos(query, $2) > 0
) FROM pg_sleep(0.02)`
	ctx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	for waiting := false; !waiting; {
		if err := conn.QueryRow(ctx, query, table, text).Scan(&waiting); err != nil {
			return fmt.Errorf("wait for a session queued on %s with %q in its query: %w", table, text, err)
		}
	}
	return nil
}

// cmdWaitMigrating waits until the lugen migrate with each of these PGAPPNAME is migrating: queued on a lock or
// having asked for the advisory lock of the migrations: waitmigrating <name>...
func cmdWaitMigrating(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) == 0 {
		ts.Fatalf("usage: waitmigrating <name>...")
	}
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return waitForMigrators(ctx, conn, args)
	})
}

func waitForMigrators(ctx context.Context, conn *pgx.Conn, names []string) error {
	const query = `
SELECT count(DISTINCT application_name)
FROM pg_sleep(0.02), pg_stat_activity
WHERE application_name = ANY($1) AND (wait_event_type = 'Lock' OR query ILIKE '%advisory_lock%')`
	ctx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	for migrating := 0; migrating < len(names); {
		if err := conn.QueryRow(ctx, query, names).Scan(&migrating); err != nil {
			return fmt.Errorf("wait for %v to be migrating: %w", names, err)
		}
	}
	return nil
}

// cmdUnlockTable asserts that the lock was still held up to now, and releases it: unlocktable.
func cmdUnlockTable(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 || stateOf(ts).lock == nil {
		ts.Fatalf("usage: unlocktable, after locktable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	_, err := stateOf(ts).lock.Exec(ctx, "COMMIT")
	if err != nil {
		ts.Fatalf("unlocktable: the lock was lost before releasing it: %v", err)
	}
}

func releaseLock(ts *testscript.TestScript) {
	if err := stateOf(ts).lock.Close(context.Background()); err != nil {
		ts.Logf("locktable: close: %v", err)
	}
}
