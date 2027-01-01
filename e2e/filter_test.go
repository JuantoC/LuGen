//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rogpeppe/go-internal/testscript"
)

// claudeDir is, inside a script, the folder of the fake claude and of what it records.
const claudeDir = "fakeclaude"

// noReason is how itemreason names an item without a status_reason.
const noReason = "none"

type seededNote struct{ Title, Text string }

func defaultNote() seededNote {
	return seededNote{Title: "Webb looks at a star", Text: "The telescope looked at a star."}
}

// cmdSeedNote inserts an item with its article and leaves its id in a variable; the optional JSON file gives the
// title and the text: seednote <profile> <status> <variable> [file].
func cmdSeedNote(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 3 || len(args) > 4 {
		ts.Fatalf("usage: seednote <profile> <status> <variable> [file]")
	}
	note := defaultNote()
	for _, file := range args[3:] {
		ts.Check(json.Unmarshal([]byte(ts.ReadFile(file)), &note))
	}
	const query = `
WITH item AS (INSERT INTO content_items (status) VALUES ($1) RETURNING id)
INSERT INTO articles (content_item_id, profile, source, url, title, body, published_at, ingested_at)
SELECT id, $2, 'Test News', 'https://news.test/' || id, $3, $4, now() - interval '1 day', now() FROM item
RETURNING content_item_id`
	var id int64
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, query, args[1], args[0], note.Title, note.Text).Scan(&id)
	})
	ts.Setenv(args[2], strconv.FormatInt(id, 10))
}

// cmdSeedArticle gives an article to an item that has none: seedarticle <profile> <id>.
func cmdSeedArticle(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: seedarticle <profile> <id>")
	}
	const query = `
INSERT INTO articles (content_item_id, profile, source, url, title, body, published_at, ingested_at)
VALUES ($2::text::bigint, $1, 'Test News', 'https://news.test/' || $2::text, $3, $4, now() - interval '1 day', now())`
	note := defaultNote()
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, query, args[0], args[1], note.Title, note.Text)
		return err
	})
}

// cmdSetStatus moves an item by hand, as a later stage or a person would: setstatus <id> <status> [reason].
func cmdSetStatus(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 || len(args) > 3 {
		ts.Fatalf("usage: setstatus <id> <status> [reason]")
	}
	const query = "UPDATE content_items SET status = $2, status_reason = nullif($3, '') WHERE id = $1::text::bigint"
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, query, args[0], args[1], strings.Join(args[2:], ""))
		return err
	})
}

// cmdItemReason asserts the status_reason of an item, none if it has none: itemreason <id> <reason>.
func cmdItemReason(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: itemreason <id> <reason>")
	}
	var got string
	const query = "SELECT coalesce(status_reason, $2) FROM content_items WHERE id = $1::text::bigint"
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, query, args[0], noReason).Scan(&got)
	})
	if got != args[1] {
		ts.Fatalf("reason of item %s = %q, want %q", args[0], got, args[1])
	}
}

type filterResult struct {
	ItemID        int64
	Kind          string
	Score         int
	Repeats       bool
	Accepted      bool
	Reason, Model string
	PromptVersion int
	JudgedAt      time.Time
}

// cmdDumpResults prints every row of filter_results in the order of its item: dumpresults.
func cmdDumpResults(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: dumpresults")
	}
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		results, err := storedResults(ctx, conn)
		for _, r := range results {
			fmt.Fprintf(ts.Stdout(), "%d | %s | %d | %t | %t | %q | %s | %d | %s\n", r.ItemID, r.Kind, r.Score, r.Repeats,
				r.Accepted, r.Reason, r.Model, r.PromptVersion, r.JudgedAt.UTC().Format(time.RFC3339Nano))
		}
		return err
	})
}

func storedResults(ctx context.Context, conn *pgx.Conn) ([]filterResult, error) {
	const query = `
SELECT content_item_id, kind, score, repeats, accepted, reason, model, prompt_version, judged_at
FROM filter_results ORDER BY content_item_id`
	rows, err := conn.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[filterResult])
}

// installFakeClaude puts first in the PATH a claude that records each run, adds its question as a line of the file
// questions and then follows the steps.
func installFakeClaude(ts *testscript.TestScript, steps string) {
	dir := ts.MkAbs(claudeDir)
	ts.Check(os.MkdirAll(dir, 0o750))
	script := fmt.Sprintf("#!/bin/sh\ndir='%s'\necho run >> \"$dir/runs\"\ncat > \"$dir/question\"\n"+
		"{ cat \"$dir/question\"; echo; } >> \"$dir/questions\"\n%s\n", dir, steps)
	//nolint:gosec // G306: a program has to be executable.
	ts.Check(os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o700))
	ts.Setenv("PATH", strings.Join([]string{dir, os.Getenv(binDirEnv), os.Getenv("PATH")}, string(os.PathListSeparator)))
}

// cmdFakeClaude installs a claude that prints a file and ends, with code 0 unless given: fakeclaude <file> [code].
func cmdFakeClaude(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 1 || len(args) > 2 {
		ts.Fatalf("usage: fakeclaude <file> [code]")
	}
	code := "0"
	for _, given := range args[1:] {
		code = given
	}
	installFakeClaude(ts, fmt.Sprintf("cat '%s'\nexit %s", ts.MkAbs(args[0]), code))
}

// cmdFakeClaudeAbout installs a claude that prints the first file if the question has that text, and the second one if
// not, ending then with code 0 unless given: fakeclaudeabout <text> <file> <other file> [other code].
func cmdFakeClaudeAbout(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 3 || len(args) > 4 {
		ts.Fatalf("usage: fakeclaudeabout <text> <file> <other file> [other code]")
	}
	code := "0"
	for _, given := range args[3:] {
		code = given
	}
	installFakeClaude(ts, fmt.Sprintf("if grep -qF '%s' \"$dir/question\"; then cat '%s'; else cat '%s'; exit %s; fi",
		args[0], ts.MkAbs(args[1]), ts.MkAbs(args[2]), code))
}

// cmdHangClaude installs a claude that never answers: hangclaude.
func cmdHangClaude(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: hangclaude")
	}
	installFakeClaude(ts, ": > \"$dir/ready\"\nexec sleep 60")
}

// cmdNoClaude leaves in the PATH only lugen, so no claude can be found: noclaude.
func cmdNoClaude(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: noclaude")
	}
	ts.Setenv("PATH", os.Getenv(binDirEnv))
}

// cmdWaitClaude waits until the claude of hangclaude or heldclaude has been asked: waitclaude.
func cmdWaitClaude(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: waitclaude, after hangclaude or heldclaude")
	}
	if !waitForFile(filepath.Join(ts.MkAbs(claudeDir), "ready")) {
		ts.Fatalf("waitclaude: claude was never asked")
	}
}

func waitForFile(path string) bool {
	limit := time.After(waitLimit)
	ticker := time.NewTicker(resendEvery)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		select {
		case <-limit:
			return false
		case <-ticker.C:
		}
	}
}

// cmdClaudeRuns asserts how many times the fake claude ran since the script began: clauderuns <n>.
func cmdClaudeRuns(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: clauderuns <n>")
	}
	if got := strconv.Itoa(claudeRuns(ts)); got != args[0] {
		ts.Fatalf("claude ran %s times, want %s", got, args[0])
	}
}

// cmdMaxClaudeRuns asserts that the fake claude ran at least once and no more than that since the script began:
// maxclauderuns <n>.
func cmdMaxClaudeRuns(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: maxclauderuns <n>")
	}
	limit, err := strconv.Atoi(args[0])
	ts.Check(err)
	if got := claudeRuns(ts); got < 1 || got > limit {
		ts.Fatalf("claude ran %d times, want from 1 to %d", got, limit)
	}
}

func claudeRuns(ts *testscript.TestScript) int {
	runs, err := os.ReadFile(filepath.Join(ts.MkAbs(claudeDir), "runs"))
	if !errors.Is(err, fs.ErrNotExist) {
		ts.Check(err)
	}
	return strings.Count(string(runs), "run")
}
