//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rogpeppe/go-internal/testscript"
)

// savingElsewhere is the PGAPPNAME of the lugen that holdsave starts.
const savingElsewhere = "lugen-saving-elsewhere"

// holdKey is a lock of one key that only the tests use.
const holdKey = 20270101

// The trigger is deferred: lugen has written everything and is committing.
const createHold = `
CREATE FUNCTION hold_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	PERFORM pg_advisory_xact_lock(%d);
	RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER hold_commit AFTER UPDATE ON content_items
	DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.id = %d) EXECUTE FUNCTION hold_commit()`

// heldSave is a lugen whose commit waits for the lock of a session of the test.
type heldSave struct {
	lock  *pgx.Conn
	lugen *exec.Cmd
}

// cmdHoldSave starts another lugen run filter on an item, with the claude of the script, and returns when it only has to
// commit. It stays there until finishsave or the end of the script: holdsave <id>.
func cmdHoldSave(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: holdsave <id>, after lugen migrate")
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	ts.Check(err)
	execute := func(sql string) {
		withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, sql)
			return err
		})
	}
	execute(fmt.Sprintf(createHold, holdKey, id))
	// The integration tests reuse the migrated tables, so the trigger must not outlive the script.
	ts.Defer(func() { execute("DROP FUNCTION IF EXISTS hold_commit CASCADE") })
	stateOf(ts).save = &heldSave{lock: lockHoldKey(ts), lugen: startRunFilter(ts, args[0])}
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return waitForBlockedSession(ctx, conn, savingElsewhere)
	})
}

func lockHoldKey(ts *testscript.TestScript) *pgx.Conn {
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	conn, err := pgx.Connect(ctx, testDatabaseURL())
	ts.Check(err)
	ts.Defer(func() {
		if err := conn.Close(context.Background()); err != nil {
			ts.Logf("holdsave: close: %v", err)
		}
	})
	_, err = conn.Exec(ctx, "SELECT pg_advisory_lock($1::bigint)", holdKey)
	ts.Check(err)
	return conn
}

func startRunFilter(ts *testscript.TestScript, id string) *exec.Cmd {
	program := filepath.Join(os.Getenv(binDirEnv), "lugen")
	//nolint:gosec // G204: this module's own binary, with the id of an item.
	lugen := exec.CommandContext(context.Background(), program, "run", "filter", "--item", id)
	lugen.Dir = ts.MkAbs(".")
	lugen.Env = append(os.Environ(),
		"PATH="+ts.Getenv("PATH"), "LUGEN_DATABASE_URL="+testDatabaseURL(), "PGAPPNAME="+savingElsewhere)
	ts.Check(lugen.Start())
	ts.Defer(func() {
		if lugen.ProcessState == nil {
			// It ends with an error because it is killed.
			_, _ = lugen.Process.Kill(), lugen.Wait()
		}
	})
	return lugen
}

// cmdFinishSave asserts that the commit of holdsave was still held up to now, lets it go on and asserts that lugen ends
// well: finishsave.
func cmdFinishSave(ts *testscript.TestScript, neg bool, args []string) {
	save := stateOf(ts).save
	if neg || len(args) != 0 || save == nil {
		ts.Fatalf("usage: finishsave, after holdsave")
	}
	save.letCommit(ts)
	if err := save.waitLugen(); err != nil {
		ts.Fatalf("finishsave: lugen run filter ended with %v, want exit 0", err)
	}
}

func (s *heldSave) letCommit(ts *testscript.TestScript) {
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	var held bool
	ts.Check(s.lock.QueryRow(ctx, "SELECT pg_advisory_unlock($1::bigint)", holdKey).Scan(&held))
	if !held {
		ts.Fatalf("finishsave: the commit was not held any more")
	}
}

// waitLugen kills it at the limit, which makes it end with an error.
func (s *heldSave) waitLugen() error {
	// The only possible error is that it already ended.
	killer := time.AfterFunc(waitLimit, func() { _ = s.lugen.Process.Kill() })
	defer killer.Stop()
	return s.lugen.Wait()
}

// cmdHeldClaude installs a claude that holds its first answer about the note with that title until releaseclaude. It
// prints the first file then, the second one if asked again about that note, and the third one about any other:
// heldclaude <title> <held file> <again file> <other file>.
func cmdHeldClaude(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 4 {
		ts.Fatalf("usage: heldclaude <title> <held file> <again file> <other file>")
	}
	installFakeClaude(ts, fmt.Sprintf(`if ! grep -qF '"title":"%s"' "$dir/question"; then
	cat '%s'
elif [ -e "$dir/ready" ]; then
	cat '%s'
else
	: > "$dir/ready"
	while [ ! -e "$dir/release" ]; do sleep 0.01; done
	cat '%s'
fi`, args[0], ts.MkAbs(args[3]), ts.MkAbs(args[2]), ts.MkAbs(args[1])))
}

// cmdReleaseClaude lets the claude of heldclaude give the answer it holds: releaseclaude.
func cmdReleaseClaude(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: releaseclaude, after heldclaude")
	}
	ts.Check(os.WriteFile(filepath.Join(ts.MkAbs(claudeDir), "release"), nil, 0o600))
}
