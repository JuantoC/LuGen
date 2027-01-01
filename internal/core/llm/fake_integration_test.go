//go:build integration

package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/JuantoC/LuGen/internal/core/llm"
)

const (
	// grace is how long Ask may take to return once its question is over.
	grace = 2 * time.Second
	// shortTimeout still leaves room for the fake to start and record its call.
	shortTimeout = time.Second
	// longTimeout is never reached by a correct client.
	longTimeout = 30 * time.Second
	pollEvery   = 5 * time.Millisecond
)

// Steps of the fake claude, in shell; $rec is the folder where it leaves what it saw.
const (
	recordCall = `echo run >> "$rec/runs"
echo $$ > "$rec/claude.pid"
pwd -P > "$rec/dir"
ls -A > "$rec/entries"
printf '%s\0' "$@" > "$rec/args"
/usr/bin/env -0 > "$rec/env"`
	readText = `cat > "$rec/text"`
	printOut = `cat "$rec/out"`
	// leaveChild starts a child that ignores SIGTERM and keeps stdout open.
	leaveChild = `(trap '' TERM; exec sleep 60) &
echo $! > "$rec/child.pid"`
	markReady = `: > "$rec/ready"`
	hang      = markReady + "\nexec sleep 60"
	exit37    = "exit 37"
	killSelf  = "kill -KILL $$"
)

// fakeClaude is the folder where a fake claude records its calls.
type fakeClaude struct{ rec string }

// installClaude puts first in the PATH a claude that records its call and follows the steps; out is what
// printOut writes. TMPDIR becomes an empty folder of the test.
func installClaude(t *testing.T, out string, steps ...string) fakeClaude {
	t.Helper()
	fake := fakeClaude{rec: t.TempDir()}
	writeFile(t, filepath.Join(fake.rec, "out"), out)
	script := append([]string{"#!/bin/sh", "rec='" + fake.rec + "'", recordCall}, steps...)
	installProgram(t, strings.Join(script, "\n")+"\n")
	t.Setenv("TMPDIR", t.TempDir())
	t.Cleanup(fake.killLeftovers)
	return fake
}

// installProgram returns the folder that it puts first in the PATH.
func installProgram(t *testing.T, content string) (bin string) {
	t.Helper()
	bin = t.TempDir()
	program := filepath.Join(bin, "claude")
	writeFile(t, program, content)
	if err := os.Chmod(program, 0o700); err != nil { //nolint:gosec // a program has to be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return bin
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// saw returns what the fake recorded under that name.
func (f fakeClaude) saw(t *testing.T, name string) string {
	t.Helper()
	content, err := fs.ReadFile(os.DirFS(f.rec), name)
	if err != nil {
		t.Fatalf("claude left no record of %q, want it to have run that far: %v", name, err)
	}
	return string(content)
}

func (f fakeClaude) args(t *testing.T) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(f.saw(t, "args"), "\x00"), "\x00")
}

func (f fakeClaude) env(t *testing.T) map[string]string {
	t.Helper()
	env := map[string]string{}
	for entry := range strings.SplitSeq(strings.TrimSuffix(f.saw(t, "env"), "\x00"), "\x00") {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

func (f fakeClaude) readyAt(t *testing.T) time.Time {
	t.Helper()
	info, err := os.Stat(filepath.Join(f.rec, "ready"))
	if err != nil {
		t.Fatalf("claude did not get to the point the test needs: %v", err)
	}
	return info.ModTime()
}

func (f fakeClaude) isReady() bool {
	_, err := os.Stat(filepath.Join(f.rec, "ready"))
	return err == nil
}

func (f fakeClaude) assertRuns(t *testing.T, want int) {
	t.Helper()
	runs, err := fs.ReadFile(os.DirFS(f.rec), "runs")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if got := strings.Count(string(runs), "run"); got != want {
		t.Errorf("claude ran %d times, want %d", got, want)
	}
}

// assertGone checks that a recorded process ("claude" or "child") is no longer running.
func (f fakeClaude) assertGone(t *testing.T, process string) {
	t.Helper()
	pid := strings.TrimSpace(f.saw(t, process+".pid"))
	ctx, cancel := context.WithTimeout(t.Context(), grace)
	defer cancel()
	if !waitUntil(ctx, func() bool { return !isRunning(pid) }) {
		t.Errorf("process %q (pid %s) is still running after Ask returned, want it terminated", process, pid)
	}
}

func (f fakeClaude) killLeftovers() {
	for _, process := range []string{"claude.pid", "child.pid"} {
		// Without a record there is no process to kill.
		content, _ := fs.ReadFile(os.DirFS(f.rec), process)
		killIfRunning(strings.TrimSpace(string(content)))
	}
}

func killIfRunning(pid string) {
	if number, err := strconv.Atoi(pid); err == nil && isRunning(pid) {
		// The only possible error is that it has just ended.
		_ = syscall.Kill(number, syscall.SIGKILL)
	}
}

// isRunning does not count a zombie: it already ended and only waits for its parent.
func isRunning(pid string) bool {
	stat, err := fs.ReadFile(os.DirFS("/proc"), pid+"/stat")
	if err != nil {
		return false
	}
	_, state, _ := strings.Cut(string(stat), ") ")
	return !strings.HasPrefix(state, "Z")
}

func waitUntil(ctx context.Context, done func() bool) bool {
	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()
	for !done() {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return true
}

// cancelWhenReady returns a context that is canceled once claude is ready, and the moment it was.
func cancelWhenReady(t *testing.T, fake fakeClaude) (context.Context, <-chan time.Time) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	canceledAt := make(chan time.Time, 1)
	go func() {
		if waitUntil(ctx, fake.isReady) {
			canceledAt <- time.Now()
			cancel()
		}
	}()
	return ctx, canceledAt
}

// outcome is everything a caller of Ask can observe.
type outcome struct {
	answer       json.RawMessage
	err          error
	began, ended time.Time
}

func ask(ctx context.Context, timeout time.Duration, q llm.Question) outcome {
	began := time.Now()
	answer, err := llm.Client{Timeout: timeout}.Ask(ctx, q)
	return outcome{answer: answer, err: err, began: began, ended: time.Now()}
}

func askWithoutError(t *testing.T, q llm.Question) json.RawMessage {
	t.Helper()
	got := ask(t.Context(), longTimeout, q)
	if got.err != nil {
		t.Errorf("Ask error = %v, want nil", got.err)
	}
	return got.answer
}

func question() llm.Question {
	return llm.Question{
		Model:        "claude-test-model",
		Instructions: "judge the article",
		Data:         json.RawMessage(`{"title":"an article"}`),
		Schema:       json.RawMessage(`{"type":"object"}`),
	}
}

// envelope is the JSON that claude -p prints, with the fields that matter to the test. subtype says success
// even when claude reports an error (docs/fase-3-filtro.md §4, measured on 2026-12-26 with 2.1.358).
func envelope(fields string) string {
	return `{"type":"result","subtype":"success","num_turns":1,"session_id":"fake",` + fields + "}\n"
}

func answered() string {
	return envelope(`"is_error":false,"result":"done","structured_output":{"score":4}`)
}

// assertUnavailable checks a failure of the system, assertNoAnswer one of the question.
func (o outcome) assertUnavailable(t *testing.T) {
	t.Helper()
	o.assertFailure(t, llm.ErrUnavailable, llm.ErrNoAnswer)
}

func (o outcome) assertNoAnswer(t *testing.T) {
	t.Helper()
	o.assertFailure(t, llm.ErrNoAnswer, llm.ErrUnavailable)
}

func (o outcome) assertCanceled(t *testing.T) {
	t.Helper()
	o.assertFailure(t, context.Canceled, llm.ErrNoAnswer)
}

func (o outcome) assertFailure(t *testing.T, want, never error) {
	t.Helper()
	if !errors.Is(o.err, want) {
		t.Errorf("Ask error = %v, want one that is %q", o.err, want)
	}
	if errors.Is(o.err, never) {
		t.Errorf("Ask error = %v, want one that is not %q", o.err, never)
	}
	if o.answer != nil {
		t.Errorf("Ask answer = %s along with an error, want nil", o.answer)
	}
}

func (o outcome) message() string {
	if o.err == nil {
		return ""
	}
	return o.err.Error()
}

func (o outcome) assertSays(t *testing.T, pattern string) {
	t.Helper()
	if !regexp.MustCompile(pattern).MatchString(o.message()) {
		t.Errorf("Ask error = %q, want it to match %q", o.message(), pattern)
	}
}

func (o outcome) assertHides(t *testing.T, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(o.message(), secret) {
			t.Errorf("Ask error = %q, want it not to contain %q", o.message(), secret)
		}
	}
}

// assertSoonAfter checks that Ask returned within the grace period that starts at that moment.
func (o outcome) assertSoonAfter(t *testing.T, moment time.Time) {
	t.Helper()
	if late := o.ended.Sub(moment); late > grace {
		t.Errorf("Ask returned %v after its question was over, want at most %v", late, grace)
	}
}

func (o outcome) assertSoonAfterCancel(t *testing.T, canceledAt <-chan time.Time) {
	t.Helper()
	select {
	case moment := <-canceledAt:
		o.assertSoonAfter(t, moment)
	default:
		t.Errorf("Ask returned before its context was canceled, with error %v", o.err)
	}
}
