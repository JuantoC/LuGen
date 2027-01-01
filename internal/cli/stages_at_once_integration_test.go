//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/cli"
	"github.com/JuantoC/LuGen/internal/core/config"
)

const (
	// stageLimit bounds every wait: a stage that waits for the other one fails the test instead of hanging it.
	stageLimit = 10 * time.Second

	// holdKey is a lock of one key that only the tests use.
	holdKey = 20270101

	holdAcceptedCommit = `CREATE CONSTRAINT TRIGGER hold_commit AFTER UPDATE ON content_items
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION hold_commit()`
	holdIngestedCommit = `CREATE CONSTRAINT TRIGGER hold_commit AFTER INSERT ON articles
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION hold_commit()`
)

// holdCommits keeps open the transactions that fire the trigger, which only have to commit, until release is called.
func holdCommits(t *testing.T, pool *pgxpool.Pool, trigger string) (release func()) {
	t.Helper()
	execSQL(t, pool, fmt.Sprintf(`
CREATE FUNCTION hold_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	PERFORM pg_advisory_xact_lock(%d);
	RETURN NULL;
END $$`, holdKey))
	t.Cleanup(func() {
		if _, err := pool.Exec(context.WithoutCancel(t.Context()), "DROP FUNCTION hold_commit CASCADE"); err != nil {
			t.Errorf("stop holding commits: %v", err)
		}
	})
	execSQL(t, pool, trigger)
	return takeHoldKey(t, pool)
}

func takeHoldKey(t *testing.T, pool *pgxpool.Pool) (release func()) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the commits: %v", err)
	}
	// After release it is already closed.
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", holdKey); err != nil {
		t.Fatalf("hold the commits: %v", err)
	}
	return func() {
		t.Helper()
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("release the commits: %v", err)
		}
	}
}

// acceptingClaude puts first in the PATH a claude that accepts every note (docs/fase-3-filtro.md §4).
func acceptingClaude(t *testing.T) {
	t.Helper()
	const script = `#!/bin/sh
cat > /dev/null
echo '{"type":"result","subtype":"success","is_error":false,"result":"done","structured_output":{"kind":"discovery","score":5,"repeats":false,"reason":"Hay una historia."}}'
`
	bin := t.TempDir()
	//nolint:gosec // G306: a program has to be executable
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

func seedIngestedNote(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	const query = `
WITH item AS (INSERT INTO content_items (status) VALUES ('ingested') RETURNING id)
INSERT INTO articles (content_item_id, profile, source, url, title, body, published_at, ingested_at)
SELECT id, 'astro', 'Test News', 'https://news.test/' || id, 'A star', 'A telescope looked at it.', now(), now() FROM item
RETURNING content_item_id`
	var id int64
	if err := pool.QueryRow(t.Context(), query).Scan(&id); err != nil {
		t.Fatalf("seed a note: %v", err)
	}
	return id
}

type finished struct {
	code           int
	stdout, stderr string
}

// startStage runs lugen in the background, with a profile that has a source and a filter. Its sessions have the name of
// the stage. The test does not end before it does.
func startStage(t *testing.T, feedURL, stage string, args ...string) <-chan finished {
	t.Helper()
	database, err := url.Parse(testDatabaseURL())
	if err != nil {
		t.Fatal("LUGEN_TEST_DATABASE_URL is not a valid url")
	}
	query := database.Query()
	query.Set("application_name", stage)
	database.RawQuery = query.Encode()
	profile := fmt.Sprintf(`topic: astronomy
language: es
publish:
  network: youtube
source:
  name: Test News
  feed_url: %s
  credit: Test News
  min_text_length: 20
filter:
  audience: people curious about space
  min_score: 4
`, feedURL)
	ctx, cancel := context.WithCancel(t.Context())
	done, ended := make(chan finished, 1), make(chan struct{})
	go func() {
		defer close(ended)
		var out, errOut bytes.Buffer
		code := cli.Run(ctx, args, cli.Deps{
			Config:   config.Config{Env: "dev", DatabaseURL: database.String()},
			Profiles: fstest.MapFS{"astro.yaml": {Data: []byte(profile)}},
			Stdout:   &out,
			Stderr:   &errOut,
		})
		done <- finished{code, out.String(), errOut.String()}
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
	})
	return done
}

func waitStageBlocked(t *testing.T, pool *pgxpool.Pool, stage string) {
	t.Helper()
	const query = `
SELECT EXISTS (SELECT FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock')
FROM pg_sleep(0.02)`
	ctx, cancel := context.WithTimeout(t.Context(), stageLimit)
	defer cancel()
	for blocked := false; !blocked; {
		if err := pool.QueryRow(ctx, query, stage).Scan(&blocked); err != nil {
			t.Fatalf("wait for %s to be committing: %v", stage, err)
		}
	}
}

func assertStageEnds(t *testing.T, stage string, done <-chan finished, stdout string) {
	t.Helper()
	select {
	case got := <-done:
		if want := (finished{stdout: stdout}); got != want {
			t.Errorf("%s = %+v, want %+v", stage, got, want)
		}
	case <-time.After(stageLimit):
		t.Fatalf("%s did not end within %v, want it not to wait for the other stage", stage, stageLimit)
	}
}

func TestCA12_IngestDoesNotWaitForAFilterThatIsSaving(t *testing.T) {
	pool := emptyDatabase(t)
	acceptingClaude(t)
	feed := newsFeed(t)
	item := seedIngestedNote(t, pool)
	release := holdCommits(t, pool, holdAcceptedCommit)
	filtering := startStage(t, feed, "filter", "run", "filter", "--item", fmt.Sprint(item))
	waitStageBlocked(t, pool, "filter")

	ingesting := startStage(t, feed, "ingest", "ingest", "astro")

	assertStageEnds(t, "ingest", ingesting, "ingest: astro: 2 new, 0 rejected, 0 already known, 0 ignored\n")
	if items, articles := countRows(t, pool); items != 3 || articles != 3 {
		t.Errorf("stored items = %d and articles = %d while the filter saves, want 3 and 3", items, articles)
	}
	release()
	assertStageEnds(t, "filter", filtering, fmt.Sprintf("run: filter: item %d: filtered\n", item))
}

func TestCA12_FilterDoesNotWaitForAnIngestThatIsSaving(t *testing.T) {
	pool := emptyDatabase(t)
	acceptingClaude(t)
	feed := newsFeed(t)
	item := seedIngestedNote(t, pool)
	release := holdCommits(t, pool, holdIngestedCommit)
	ingesting := startStage(t, feed, "ingest", "ingest", "astro")
	waitStageBlocked(t, pool, "ingest")

	filtering := startStage(t, feed, "filter", "run", "filter", "--item", fmt.Sprint(item))

	assertStageEnds(t, "filter", filtering, fmt.Sprintf("run: filter: item %d: filtered\n", item))
	release()
	assertStageEnds(t, "ingest", ingesting, "ingest: astro: 2 new, 0 rejected, 0 already known, 0 ignored\n")
}
