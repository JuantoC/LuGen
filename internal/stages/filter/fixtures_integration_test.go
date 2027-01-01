//go:build integration

package filter_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/db"
	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/profiles"
	"github.com/JuantoC/LuGen/internal/stages/filter"
)

const (
	defaultTestDatabaseURL = "postgresql://lugen:lugen@localhost:5432/lugen_test"

	// askLimit is never reached unless claude hangs.
	askLimit = 30 * time.Second
	// stepLimit bounds every wait of these tests: a step that never happens fails the test instead of hanging it.
	stepLimit = 10 * time.Second
	pollEvery = 5 * time.Millisecond
	day       = 24 * time.Hour

	// astro is the profile of the notes, with a minimum score of 4.
	astro   = "astro"
	fitness = "fitness"

	reasonLowScore = "score too low"
	reasonRepeated = "repeated story"
)

// emptyTables protects whatever LUGEN_TEST_DATABASE_URL points at: these tests delete every item. CASCADE reaches
// the tables that reference them.
const emptyTables = `
DO $$ BEGIN
	IF current_database() NOT LIKE 'lugen\_test%' THEN
		RAISE EXCEPTION 'refusing to run on %: its name does not start with lugen_test', current_database();
	END IF;
	TRUNCATE content_items CASCADE;
END $$`

func testDatabaseURL() string {
	if u := os.Getenv("LUGEN_TEST_DATABASE_URL"); u != "" {
		return u
	}
	return defaultTestDatabaseURL
}

// connect opens another pool to lugen_test, with these parameters in its URL.
func connect(t *testing.T, params map[string]string) *pgxpool.Pool {
	t.Helper()
	u, err := url.Parse(testDatabaseURL())
	if err != nil {
		t.Fatal("LUGEN_TEST_DATABASE_URL is not a valid url")
	}
	query := u.Query()
	for name, value := range params {
		query.Set(name, value)
	}
	// pgx takes a plus sign as it is, and not as a space.
	u.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	pool, err := db.Connect(t.Context(), u.String())
	if err != nil {
		t.Fatalf("Connect(test database) error = %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// emptyDatabase connects to lugen_test with every migration applied and no items.
func emptyDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := connect(t, nil)
	if err := db.Check(t.Context(), pool); err != nil {
		t.Fatalf("Check(test database) error = %v, want nil: is lugen_test up?", err)
	}
	if err := db.Migrate(t.Context(), pool, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("Migrate(test database) error = %v", err)
	}
	execSQL(t, pool, emptyTables)
	return pool
}

func execSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("exec %q error = %v", sql, err)
	}
}

func withLimit(t *testing.T, limit time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	t.Cleanup(cancel)
	return ctx
}

type note struct {
	profile, status, reason, title, body string
	publishedAt                          time.Time
}

func ingestedNote() note {
	return note{
		profile:     astro,
		status:      "ingested",
		title:       "Webb looks at a star",
		body:        "The telescope looked at a star.",
		publishedAt: time.Date(2026, time.December, 18, 10, 30, 0, 0, time.UTC),
	}
}

func (n note) titled(title string) note {
	n.title = title
	return n
}

func (n note) of(profile string) note {
	n.profile = profile
	return n
}

func (n note) in(status string) note {
	n.status = status
	return n
}

func seedNote(t *testing.T, pool *pgxpool.Pool, n note) int64 {
	t.Helper()
	const query = `
WITH item AS (INSERT INTO content_items (status, status_reason) VALUES ($1, nullif($2, '')) RETURNING id)
INSERT INTO articles (content_item_id, profile, source, url, title, body, published_at, ingested_at)
SELECT id, $3, 'Test News', 'https://news.test/' || id, $4, $5, $6, now() FROM item
RETURNING content_item_id`
	var id int64
	err := pool.QueryRow(t.Context(), query, n.status, n.reason, n.profile, n.title, n.body, n.publishedAt).Scan(&id)
	if err != nil {
		t.Fatalf("seed the note %q: %v", n.title, err)
	}
	return id
}

// judgment is a row of filter_results without its item.
type judgment struct {
	Kind          string
	Score         int
	Repeats       bool
	Reason        string
	Accepted      bool
	Model         string
	PromptVersion int
	JudgedAt      time.Time
}

// judgedAgo is an accepted judgment, whatever its score: the minimum of the profile may have been another.
func judgedAgo(age time.Duration, score int) judgment {
	return judgment{
		Kind: "recap", Score: score, Reason: "un juicio anterior", Accepted: true, Model: "an-older-model",
		PromptVersion: 7, JudgedAt: time.Now().Add(-age).Truncate(time.Second),
	}
}

func (j judgment) rejected() judgment {
	j.Accepted = false
	return j
}

func (j judgment) repeated() judgment {
	j.Repeats = true
	return j.rejected()
}

// executor is a pool or the transaction of another process.
type executor interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func seedJudgment(t *testing.T, conn executor, itemID int64, j judgment) {
	t.Helper()
	const query = `
INSERT INTO filter_results (content_item_id, kind, score, repeats, reason, accepted, model, prompt_version, judged_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
	_, err := conn.Exec(t.Context(), query,
		itemID, j.Kind, j.Score, j.Repeats, j.Reason, j.Accepted, j.Model, j.PromptVersion, j.JudgedAt)
	if err != nil {
		t.Fatalf("seed the filter result of item %d: %v", itemID, err)
	}
}

// itemState is all that the filter may change of an item. Reason is empty when the item has none.
type itemState struct {
	Status    string
	Reason    string
	Judgments []judgment
}

func readState(t *testing.T, pool *pgxpool.Pool, itemID int64) itemState {
	t.Helper()
	var state itemState
	const item = "SELECT status, coalesce(status_reason, '') FROM content_items WHERE id = $1"
	if err := pool.QueryRow(t.Context(), item, itemID).Scan(&state.Status, &state.Reason); err != nil {
		t.Fatalf("read item %d: %v", itemID, err)
	}
	rows, err := pool.Query(t.Context(), `
SELECT kind, score, repeats, reason, accepted, model, prompt_version, judged_at
FROM filter_results WHERE content_item_id = $1`, itemID)
	if err != nil {
		t.Fatalf("query the filter results of item %d: %v", itemID, err)
	}
	state.Judgments, err = pgx.AppendRows([]judgment(nil), rows, pgx.RowToStructByPos[judgment])
	if err != nil {
		t.Fatalf("read the filter results of item %d: %v", itemID, err)
	}
	return state
}

func assertState(t *testing.T, pool *pgxpool.Pool, itemID int64, want itemState) {
	t.Helper()
	if diff := cmp.Diff(want, readState(t, pool, itemID)); diff != "" {
		t.Errorf("item %d and its filter result mismatch (-want +got):\n%s", itemID, diff)
	}
}

func assertUntouched(t *testing.T, pool *pgxpool.Pool, itemID int64) {
	t.Helper()
	assertState(t, pool, itemID, itemState{Status: "ingested"})
}

func databaseTime(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatalf("read the time of the database: %v", err)
	}
	return now
}

func loadedProfiles() []profiles.Profile {
	return []profiles.Profile{
		{
			Name: astro, Topic: "astronomy of far galaxies", Language: "es",
			Filter: &profiles.Filter{Audience: "families curious about the night sky", MinScore: 4},
		},
		{
			Name: fitness, Topic: "strength training science", Language: "es",
			Filter: &profiles.Filter{Audience: "amateur weightlifters", MinScore: 4},
		},
	}
}

type outcome struct {
	status string
	err    error
}

// String shows the text of the error: fmt prints only its address inside a struct.
func (o outcome) String() string {
	return fmt.Sprintf("%q, error %v", o.status, o.err)
}

func process(ctx context.Context, pool *pgxpool.Pool, itemID int64) outcome {
	status, err := filter.Process(ctx, pool, llm.Client{Timeout: askLimit}, loadedProfiles(), itemID)
	return outcome{status, err}
}

// mustProcess stops the test unless the filter leaves the item in that status.
func mustProcess(t *testing.T, pool *pgxpool.Pool, itemID int64, want string) {
	t.Helper()
	process(t.Context(), pool, itemID).require(t, want)
}

func (o outcome) require(t *testing.T, want string) {
	t.Helper()
	if o.err != nil || o.status != want {
		t.Fatalf("Process() = %q, %v, want %q without an error", o.status, o.err, want)
	}
}

func (o outcome) requireError(t *testing.T, want, never error) {
	t.Helper()
	if !errors.Is(o.err, want) || errors.Is(o.err, never) {
		t.Fatalf("Process() error = %v, want one that is %q and not %q", o.err, want, never)
	}
	o.assertNoStatus(t)
}

func (o outcome) requireErrorText(t *testing.T, want string) {
	t.Helper()
	if o.err == nil || !strings.Contains(o.err.Error(), want) {
		t.Fatalf("Process() error = %v, want one with the cause %q", o.err, want)
	}
	if errors.Is(o.err, llm.ErrNoAnswer) || errors.Is(o.err, llm.ErrUnavailable) {
		t.Errorf("Process() error = %v, want it not to blame claude", o.err)
	}
	o.assertNoStatus(t)
}

func (o outcome) assertNoStatus(t *testing.T) {
	t.Helper()
	if o.status != "" {
		t.Errorf("Process() status = %q along with an error, want none", o.status)
	}
}

const rejectedByTheTest = "write rejected by the test"

const createRejection = `
CREATE FUNCTION reject_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	RAISE EXCEPTION 'write rejected by the test';
END $$`

const dropRejection = "DROP FUNCTION IF EXISTS reject_write CASCADE"

type rejection struct{ name, trigger string }

// rejections are the writes of the filter that can fail once claude has answered.
func rejections() []rejection {
	return []rejection{
		{"the change of status", `CREATE TRIGGER reject_write BEFORE UPDATE ON content_items
FOR EACH ROW EXECUTE FUNCTION reject_write()`},
		{"the commit", `CREATE CONSTRAINT TRIGGER reject_write AFTER UPDATE ON content_items
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_write()`},
		{"the filter result", `CREATE TRIGGER reject_write BEFORE INSERT OR UPDATE ON filter_results
FOR EACH ROW EXECUTE FUNCTION reject_write()`},
	}
}

// rejectWrites makes Postgres reject what the trigger watches until the test ends.
func rejectWrites(t *testing.T, pool *pgxpool.Pool, trigger string) {
	t.Helper()
	execSQL(t, pool, createRejection)
	t.Cleanup(func() {
		if _, err := pool.Exec(context.WithoutCancel(t.Context()), dropRejection); err != nil {
			t.Errorf("stop rejecting writes: %v", err)
		}
	})
	execSQL(t, pool, trigger)
}

// acceptWrites undoes rejectWrites before the test ends.
func acceptWrites(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	execSQL(t, pool, dropRejection)
}
