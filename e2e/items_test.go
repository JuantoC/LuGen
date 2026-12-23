//go:build e2e

package e2e_test

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/rogpeppe/go-internal/testscript"
)

// cmdSeedItem inserts one content item per variable, in order, and leaves its id there:
// seeditem <status> <variable>...
func cmdSeedItem(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("usage: seeditem <status> <variable>...")
	}
	for _, variable := range args[1:] {
		var id int64
		withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
			return conn.QueryRow(ctx, "INSERT INTO content_items (status) VALUES ($1) RETURNING id", args[0]).Scan(&id)
		})
		ts.Setenv(variable, strconv.FormatInt(id, 10))
	}
}

// cmdItemStatus asserts the status of a content item: itemstatus <id> <status>.
func cmdItemStatus(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: itemstatus <id> <status>")
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	ts.Check(err)
	var got string
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, "SELECT status FROM content_items WHERE id = $1", id).Scan(&got)
	})
	if got != args[1] {
		ts.Fatalf("status of item %d = %q, want %q", id, got, args[1])
	}
}

// cmdEmptyTable asserts that a table exists and has no rows: emptytable <name>.
func cmdEmptyTable(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: emptytable <name>")
	}
	var rows int
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{args[0]}.Sanitize()).Scan(&rows)
	})
	if rows != 0 {
		ts.Fatalf("table %s rows = %d, want 0", args[0], rows)
	}
}

// The trigger is deferred: the UPDATE of an item succeeds and Postgres rejects only its COMMIT.
const rejectItemCommits = `
CREATE FUNCTION reject_item_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	RAISE EXCEPTION 'commit rejected by the test';
END $$;
CREATE CONSTRAINT TRIGGER reject_item_commit AFTER UPDATE ON content_items
	DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_item_commit()`

// cmdRejectCommit makes the commit of any update of content_items fail until the script ends: rejectcommit.
func cmdRejectCommit(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: rejectcommit, after lugen migrate")
	}
	execute := func(sql string) {
		withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, sql)
			return err
		})
	}
	execute(rejectItemCommits)
	// The integration tests reuse the migrated tables, so the trigger must not outlive the script.
	ts.Defer(func() { execute("DROP FUNCTION IF EXISTS reject_item_commit CASCADE") })
}
