//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/rogpeppe/go-internal/testscript"

	"github.com/JuantoC/LuGen/internal/core/db"
	"github.com/JuantoC/LuGen/internal/stages/dummy"
)

// cmdEnqueue enqueues the job of a stage for one item, as a producer would, with the options that the job
// itself declares: enqueue dummy <id>.
func cmdEnqueue(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 || args[0] != "dummy" {
		ts.Fatalf("usage: enqueue dummy <id>")
	}
	id, err := strconv.ParseInt(args[1], 10, 64)
	ts.Check(err)
	job := dummy.JobArgs{ItemID: id}
	if got := job.Kind(); got != "dummy" {
		ts.Fatalf("kind of the dummy job = %q, want \"dummy\"", got)
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, testDatabaseURL())
	ts.Check(err)
	defer pool.Close()
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	ts.Check(err)
	_, err = client.Insert(ctx, job, nil)
	ts.Check(err)
}

// cmdEnqueueKind leaves in the queue of dummy a job of another kind, as one enqueued before a rename:
// enqueuekind <kind> <id>.
func cmdEnqueueKind(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: enqueuekind <kind> <id>")
	}
	id, err := strconv.ParseInt(args[1], 10, 64)
	ts.Check(err)
	const query = `
INSERT INTO river_job (kind, queue, max_attempts, args)
VALUES ($1, 'dummy', 3, jsonb_build_object('item_id', $2::bigint))`
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, query, args[0], id)
		return err
	})
}

// cmdJobCount asserts how many jobs of the queue of dummy are in any of these states: jobcount <n> <state>...
func cmdJobCount(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("usage: jobcount <n> <state>...")
	}
	assertStageJobs(ts, "dummy", args[0], args[1:])
}

// cmdStageJobs is jobcount for the queue of any stage: stagejobs <stage> <n> <state>...
func cmdStageJobs(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 3 {
		ts.Fatalf("usage: stagejobs <stage> <n> <state>...")
	}
	assertStageJobs(ts, args[0], args[1], args[2:])
}

func assertStageJobs(ts *testscript.TestScript, stage, count string, states []string) {
	want, err := strconv.Atoi(count)
	ts.Check(err)
	var got int
	const query = "SELECT count(*) FROM river_job WHERE queue = $1 AND state::text = ANY($2)"
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, query, stage, states).Scan(&got)
	})
	if got != want {
		ts.Fatalf("jobs of %s in %v = %d, want %d", stage, states, got, want)
	}
}

// cmdSeedJob leaves in the queue of a stage one new job per item, in that order: seedjob <stage> <id>...
func cmdSeedJob(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("usage: seedjob <stage> <id>...")
	}
	const query = `
INSERT INTO river_job (kind, queue, max_attempts, args)
VALUES ($1::text, $1::text, 3, jsonb_build_object('item_id', $2::text::bigint))`
	insertJobs(ts, query, args[0], args[1:])
}

// cmdOrphanJob leaves in the queue of a stage the job that a process which died two hours ago was running, in its
// first attempt: orphanjob <stage> <id>.
func cmdOrphanJob(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: orphanjob <stage> <id>")
	}
	const query = `
INSERT INTO river_job (kind, queue, max_attempts, args, state, attempt, attempted_by, attempted_at, scheduled_at)
VALUES ($1::text, $1::text, 3, jsonb_build_object('item_id', $2::text::bigint), 'running', 1, '{dead-process}',
	now() - interval '2 hours', now() - interval '2 hours')`
	insertJobs(ts, query, args[0], args[1:])
}

func insertJobs(ts *testscript.TestScript, query, stage string, ids []string) {
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		for _, id := range ids {
			if _, err := conn.Exec(ctx, query, stage, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// cmdJobPerItem asserts that the queue of filter has that many jobs, one per ingested item and in the order of their
// ids, with the id as the only argument: jobperitem <n>.
func cmdJobPerItem(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: jobperitem <n>")
	}
	const query = `
SELECT
	(SELECT coalesce(array_agg(args::text ORDER BY id), '{}') FROM river_job WHERE queue = 'filter'),
	(SELECT coalesce(array_agg(jsonb_build_object('item_id', id)::text ORDER BY id), '{}')
		FROM content_items WHERE status = 'ingested')`
	var got, want []string
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, query).Scan(&got, &want)
	})
	if strconv.Itoa(len(got)) != args[0] || !slices.Equal(got, want) {
		ts.Fatalf("arguments of the jobs of filter = %v, want %s jobs: %v", got, args[0], want)
	}
}

const rejectEnqueues = `
CREATE FUNCTION reject_enqueue() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	RAISE EXCEPTION 'enqueue rejected by the test';
END $$;
CREATE TRIGGER reject_enqueue BEFORE INSERT ON river_job FOR EACH ROW EXECUTE FUNCTION reject_enqueue()`

// cmdRejectEnqueue makes Postgres reject every new job until allowenqueue or the end of the script: rejectenqueue.
func cmdRejectEnqueue(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: rejectenqueue, after lugen migrate")
	}
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, rejectEnqueues)
		return err
	})
	// The integration tests reuse the migrated tables, so the trigger must not outlive the script.
	ts.Defer(func() { allowEnqueues(ts) })
}

// cmdAllowEnqueue undoes rejectenqueue: allowenqueue.
func cmdAllowEnqueue(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: allowenqueue, after rejectenqueue")
	}
	allowEnqueues(ts)
}

func allowEnqueues(ts *testscript.TestScript) {
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "DROP FUNCTION IF EXISTS reject_enqueue CASCADE")
		return err
	})
}

// cmdEveryJob asserts that there are jobs and that a column has the same value in all of them:
// everyjob <column> <value>.
func cmdEveryJob(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: everyjob <column> <value>")
	}
	var got []string
	query := "SELECT coalesce(array_agg(DISTINCT " + pgx.Identifier{args[0]}.Sanitize() + "::text), '{}') FROM river_job"
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, query).Scan(&got)
	})
	if len(got) != 1 || got[0] != args[1] {
		ts.Fatalf("%s of the jobs = %v, want only %s", args[0], got, args[1])
	}
}

// cmdKillLastAfter is killafter for the background command started last, when a script has more than one:
// killlastafter <duration>. Its exit is asserted by wait, which fails if it was killed.
func cmdKillLastAfter(ts *testscript.TestScript, neg bool, args []string) {
	cmds := ts.BackgroundCmds()
	if neg || len(args) != 1 || len(cmds) == 0 {
		ts.Fatalf("usage: killlastafter <duration>, after a background command")
	}
	limit, err := time.ParseDuration(args[0])
	ts.Check(err)
	process := cmds[len(cmds)-1].Process
	// The only possible error is that it already ended.
	time.AfterFunc(limit, func() { _ = process.Kill() })
}

// The sequence counts the rejected searches: unlike a row, its value outlives the rollback of each one.
const rejectJobFetches = `
CREATE SEQUENCE rejected_fetches;
CREATE FUNCTION reject_job_fetch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	PERFORM nextval('rejected_fetches');
	RAISE EXCEPTION 'fetch rejected by the test';
END $$;
CREATE TRIGGER reject_job_fetch BEFORE UPDATE ON river_job
	FOR EACH ROW WHEN (NEW.state = 'running') EXECUTE FUNCTION reject_job_fetch()`

// cmdRejectFetch makes Postgres reject every attempt to take a job until the script ends: rejectfetch.
func cmdRejectFetch(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: rejectfetch, after lugen migrate")
	}
	execute := func(sql string) {
		withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, sql)
			return err
		})
	}
	execute(rejectJobFetches)
	// The integration tests reuse the migrated tables, so the trigger must not outlive the script.
	ts.Defer(func() {
		execute("DROP FUNCTION IF EXISTS reject_job_fetch CASCADE; DROP SEQUENCE IF EXISTS rejected_fetches")
	})
}

// cmdWaitRejected waits until that many attempts to take a job were rejected. The client searches again only
// after handling the previous rejection, so with two the first one was already reported: waitrejected <n>.
func cmdWaitRejected(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: waitrejected <n>, after rejectfetch")
	}
	want, err := strconv.Atoi(args[0])
	ts.Check(err)
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return waitForRejectedFetches(ctx, conn, want)
	})
}

func waitForRejectedFetches(ctx context.Context, conn *pgx.Conn, want int) error {
	const query = "SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM rejected_fetches, pg_sleep(0.02)"
	ctx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	for rejected := 0; rejected < want; {
		if err := conn.QueryRow(ctx, query).Scan(&rejected); err != nil {
			return fmt.Errorf("wait for %d rejected fetches, got %d: %w", want, rejected, err)
		}
	}
	return nil
}
