//go:build integration

package filter_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Steps of the fake claude, in shell; $rec is the folder where it leaves what it saw.
const (
	recordCall = `echo run >> "$rec/runs"
n=$(grep -c run "$rec/runs")
printf '%s\0' "$@" > "$rec/args$n"
cat > "$rec/text$n"`
	printOut  = `cat "$rec/out"`
	markReady = `: > "$rec/ready"`
	hang      = markReady + "\nexec sleep 60"
	// waitRelease holds the answer until the test calls release.
	waitRelease = markReady + `
while [ ! -e "$rec/release" ]; do sleep 0.01; done`
	exit1 = "exit 1"
)

// fakeClaude is the folder where a fake claude records its calls.
type fakeClaude struct{ rec string }

// installClaude puts first in the PATH a claude that records each call and follows the steps; out is what printOut
// writes.
func installClaude(t *testing.T, out string, steps ...string) fakeClaude {
	t.Helper()
	fake := fakeClaude{rec: t.TempDir()}
	fake.write(t, "out", out)
	bin := t.TempDir()
	program := filepath.Join(bin, "claude")
	script := append([]string{"#!/bin/sh", "rec='" + fake.rec + "'", recordCall}, steps...)
	//nolint:gosec // G306: a program has to be executable
	if err := os.WriteFile(program, []byte(strings.Join(script, "\n")+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return fake
}

// answeringClaude always gives that structured output.
func answeringClaude(t *testing.T, structuredOutput string) fakeClaude {
	t.Helper()
	return installClaude(t, envelope(structuredOutput), printOut)
}

// envelope is what claude -p prints when it works (docs/fase-3-filtro.md §4, measured on 2026-12-26 with 2.1.358).
func envelope(structuredOutput string) string {
	return `{"type":"result","subtype":"success","is_error":false,"result":"done","structured_output":` +
		structuredOutput + "}\n"
}

// notLoggedIn is what claude -p prints without a session, along with exit code 1 (same measurement).
const notLoggedIn = `{"type":"result","subtype":"success","is_error":true,"api_error_status":null,"result":"Not logged in"}`

type answer struct {
	Kind    string `json:"kind"`
	Score   int    `json:"score"`
	Repeats bool   `json:"repeats"`
	Reason  string `json:"reason"`
}

func goodAnswer() answer {
	return answer{Kind: "discovery", Score: 4, Reason: "Hay una historia clara."}
}

func (a answer) json(t *testing.T) string {
	t.Helper()
	text, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func (f fakeClaude) write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.rec, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f fakeClaude) release(t *testing.T) {
	t.Helper()
	f.write(t, "release", "")
}

func (f fakeClaude) saw(t *testing.T, name string) string {
	t.Helper()
	content, err := fs.ReadFile(os.DirFS(f.rec), name)
	if err != nil {
		t.Fatalf("claude left no record of %q, want it to have been asked: %v", name, err)
	}
	return string(content)
}

func (f fakeClaude) assertRuns(t *testing.T, want int) {
	t.Helper()
	runs, err := fs.ReadFile(os.DirFS(f.rec), "runs")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if got := strings.Count(string(runs), "run"); got != want {
		t.Errorf("claude ran %d times, want %d", got, want)
	}
}

// waitAsked waits until claude has the question; it fails if the filter ends before that.
func (f fakeClaude) waitAsked(t *testing.T, done <-chan outcome) {
	t.Helper()
	waitQuestion(t, f, done)
}

// waitQuestion waits until claude has a question that it holds; it fails if what asks ends before that.
func waitQuestion[T any](t *testing.T, f fakeClaude, done <-chan T) {
	t.Helper()
	waitRecord(t, f, "ready", done)
}

// waitRecord waits until claude leaves that file, which it does once it has the question.
func waitRecord[T any](t *testing.T, f fakeClaude, name string, done <-chan T) {
	t.Helper()
	limit := time.After(stepLimit)
	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()
	for !f.left(name) {
		select {
		case got := <-done:
			t.Fatalf("ended with %v before claude answered, want it to ask and wait", got)
		case <-limit:
			t.Fatal("claude was never asked")
		case <-ticker.C:
		}
	}
}

func (f fakeClaude) left(name string) bool {
	_, err := os.Stat(filepath.Join(f.rec, name))
	return err == nil
}

// call is what one run of claude received.
type call struct {
	args []string
	text string
}

// call returns the n-th run, from 1.
func (f fakeClaude) call(t *testing.T, n int) call {
	t.Helper()
	args := strings.TrimSuffix(f.saw(t, fmt.Sprintf("args%d", n)), "\x00")
	return call{args: strings.Split(args, "\x00"), text: f.saw(t, fmt.Sprintf("text%d", n))}
}

func (c call) flag(t *testing.T, name string) string {
	t.Helper()
	i := slices.Index(c.args, name)
	if i < 0 || i+1 >= len(c.args) {
		t.Fatalf("arguments of claude = %q, want %s with a value", c.args, name)
	}
	return c.args[i+1]
}
