//go:build integration

package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/JuantoC/LuGen/internal/core/llm"
)

// decode keeps numbers as they were written, so that a rounded one is a difference.
func decode(t *testing.T, document string) any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(document))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("answer %q is not JSON: %v", document, err)
	}
	return value
}

func TestCA1_ReturnsStructuredOutput(t *testing.T) {
	const want = `{"kind":"exploración","score":4,"id":12345678901234567890,"nested":{"result":null,"list":[1,"a\n\"b\""]}}`
	cases := []struct{ name, out string }{
		{"measured envelope", envelope(`"is_error":false,"api_error_status":null,"result":"prose","structured_output":` + want)},
		{"subtype does not decide", `{"subtype":"error_during_execution","is_error":false,"structured_output":` + want + `}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installClaude(t, tc.out, readText, printOut)
			got := askWithoutError(t, question())
			if diff := cmp.Diff(decode(t, want), decode(t, string(got))); diff != "" {
				t.Errorf("Ask answer differs from structured_output (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCA2_RunsClaudeWithExactArguments(t *testing.T) {
	fake := installClaude(t, answered(), readText, printOut)
	q := llm.Question{
		Model:        "claude-test-model",
		Instructions: "--judge \"this\" and 'that'\n\n$(touch pwned) `id` $HOME \\ *\n",
		Text:         "an article",
		Schema:       json.RawMessage("{\n  \"type\": \"object\",\n  \"description\": \"it's $(id) \\\"quoted\\\"\"\n}\n"),
	}
	askWithoutError(t, q)
	want := []string{
		"-p", "--safe-mode", "--setting-sources=", "--strict-mcp-config", "--tools", "", "--no-session-persistence",
		"--effort", "low", "--model", q.Model, "--system-prompt", q.Instructions,
		"--json-schema", string(q.Schema), "--output-format", "json",
	}
	if diff := cmp.Diff(want, fake.args(t)); diff != "" {
		t.Errorf("claude arguments (-want +got):\n%s", diff)
	}
}

func TestCA3_SendsTextThroughStdin(t *testing.T) {
	const line = "--model línea ajena $(id) \"x\"\r\n"
	fake := installClaude(t, answered(), readText, printOut)
	q := question()
	// The bytes at the end are neither text nor a line: nothing may clean them up.
	q.Text = strings.Repeat(line, 220*1024/len(line)) + "\x00\xff end without newline"
	askWithoutError(t, q)
	if got := fake.saw(t, "text"); got != q.Text {
		t.Errorf("claude read %d bytes that differ from the text of %d bytes", len(got), len(q.Text))
	}
	for i, arg := range fake.args(t) {
		if strings.Contains(arg, "línea ajena") {
			t.Errorf("claude argument %d contains the text, want it only in stdin", i)
		}
	}
}

func assertCleanWorkFolder(t *testing.T, fake fakeClaude) {
	t.Helper()
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := strings.TrimSpace(fake.saw(t, "dir"))
	if dir == here {
		t.Errorf("claude ran in %s, the folder of the caller, want another one", dir)
	}
	if entries := fake.saw(t, "entries"); entries != "" {
		t.Errorf("claude started in a folder with %q, want it empty", entries)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat of the claude folder after Ask = %v, want it not to exist", err)
	}
	assertNothingLeft(t)
}

func assertNothingLeft(t *testing.T) {
	t.Helper()
	left, err := os.ReadDir(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("Ask left %v in the temporary folder, want nothing", left)
	}
}

const leaveFiles = `mkdir -p a/b && echo x > a/b/c && echo x > .hidden`

func TestCA4_RunsInEmptyFolderAndRemovesIt(t *testing.T) {
	cases := []struct {
		name    string
		timeout time.Duration
		want    error
		steps   []string
	}{
		{"answer", longTimeout, nil, []string{readText, printOut}},
		{"answer with files left", longTimeout, nil, []string{readText, leaveFiles, printOut}},
		{"claude fails", longTimeout, llm.ErrUnavailable, []string{readText, leaveFiles, exit37}},
		{"timeout", shortTimeout, llm.ErrUnavailable, []string{readText, leaveFiles, hang}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := installClaude(t, answered(), tc.steps...)
			if got := ask(t.Context(), tc.timeout, question()); !errors.Is(got.err, tc.want) {
				t.Errorf("Ask error = %v, want %v", got.err, tc.want)
			}
			assertCleanWorkFolder(t, fake)
		})
	}
	t.Run("canceled", func(t *testing.T) {
		fake := installClaude(t, "", readText, leaveFiles, hang)
		ctx, _ := cancelWhenReady(t, fake)
		ask(ctx, longTimeout, question()).assertCanceled(t)
		assertCleanWorkFolder(t, fake)
	})
}

// leaveWriter leaves a child that keeps creating the folder of claude again, and waits for its first write.
const leaveWriter = `dir=$(pwd -P)
(while :; do mkdir -p "$dir"; echo x > "$dir/late"; : > "$rec/ready"; done) > /dev/null 2>&1 &
echo $! > "$rec/child.pid"
until [ -e "$rec/ready" ]; do :; done`

func TestCA4_ChildStillWritingInFolder(t *testing.T) {
	fake := installClaude(t, answered(), readText, leaveWriter, printOut)
	if got := askWithoutError(t, question()); strings.TrimSpace(string(got)) != `{"score":4}` {
		t.Errorf("Ask answer = %s, want {\"score\":4}", got)
	}
	fake.waitForLateWrite(t)
	assertCleanWorkFolder(t, fake)
}

// waitForLateWrite gives a child that is still alive the time to create the folder again.
func (f fakeClaude) waitForLateWrite(t *testing.T) {
	t.Helper()
	dir, child := strings.TrimSpace(f.saw(t, "dir")), strings.TrimSpace(f.saw(t, "child.pid"))
	ctx, cancel := context.WithTimeout(t.Context(), grace)
	defer cancel()
	settled := waitUntil(ctx, func() bool {
		_, err := os.Stat(filepath.Join(dir, "late"))
		return err == nil || !isRunning(child)
	})
	if !settled {
		t.Errorf("child %s neither ended nor wrote in %s, so the test proves nothing", child, dir)
	}
}

func setCallerEnv(t *testing.T) (passed map[string]string) {
	t.Helper()
	passed = map[string]string{
		"HOME":              "/home/fake user",
		"CLAUDE_CONFIG_DIR": "/home/fake user/.claude-lugen",
		"HTTPS_PROXY":       "http://user:pass@secure.invalid:3128",
		"HTTP_PROXY":        "http://plain.invalid:3128",
		"NO_PROXY":          "localhost,127.0.0.1",
	}
	for name, value := range passed {
		t.Setenv(name, value)
	}
	passed["PATH"] = os.Getenv("PATH")
	for _, name := range []string{"LUGEN_DATABASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "LUGEN_TEST_ANYTHING"} {
		t.Setenv(name, "never-"+name)
	}
	return passed
}

// unsetEnv removes a variable that the test had set with t.Setenv, which restores it at the end.
func unsetEnv(t *testing.T, name string) {
	t.Helper()
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}

// assertEnv checks that claude got those variables and no other one of the caller. The shell of the fake adds
// a few of its own, which say nothing about the client.
func assertEnv(t *testing.T, got, want map[string]string) {
	t.Helper()
	for _, name := range []string{"PWD", "OLDPWD", "SHLVL", "_"} {
		delete(got, name)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("claude environment (-want +got):\n%s", diff)
	}
}

func TestCA5_PassesOnlyAllowedEnvironment(t *testing.T) {
	t.Run("all defined", func(t *testing.T) {
		fake := installClaude(t, answered(), readText, printOut)
		want := setCallerEnv(t)
		askWithoutError(t, question())
		assertEnv(t, fake.env(t), want)
	})
	for _, missing := range []string{"CLAUDE_CONFIG_DIR", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		t.Run("without "+missing, func(t *testing.T) {
			fake := installClaude(t, answered(), readText, printOut)
			want := setCallerEnv(t)
			delete(want, missing)
			unsetEnv(t, missing)
			askWithoutError(t, question())
			assertEnv(t, fake.env(t), want)
		})
	}
}

func TestCA19_AsksOnlyOnce(t *testing.T) {
	cases := []struct {
		name, out string
		steps     []string
		timeout   time.Duration
		want      error
	}{
		{"no answer", envelope(`"is_error":false,"result":"no"`), []string{printOut}, longTimeout, llm.ErrNoAnswer},
		{"reported error", envelope(`"is_error":true,"result":"overloaded"`), []string{printOut, "exit 1"}, longTimeout, llm.ErrUnavailable},
		{"exit code", "", []string{exit37}, longTimeout, llm.ErrUnavailable},
		{"malformed output", "{", []string{printOut}, longTimeout, llm.ErrUnavailable},
		{"timeout", "", []string{hang}, shortTimeout, llm.ErrUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := installClaude(t, tc.out, append([]string{readText}, tc.steps...)...)
			if got := ask(t.Context(), tc.timeout, question()); !errors.Is(got.err, tc.want) {
				t.Errorf("Ask error = %v, want %v", got.err, tc.want)
			}
			fake.assertRuns(t, 1)
		})
	}
}

func TestCA20_NoTemporaryFolder(t *testing.T) {
	fake := installClaude(t, answered(), readText, printOut)
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", missing)
	got := ask(t.Context(), longTimeout, question())
	got.assertUnavailable(t)
	got.assertHides(t, missing)
	fake.assertRuns(t, 0)
}

// unlockLeftovers lets the test remove what claude left without write permission.
func unlockLeftovers(t *testing.T) {
	t.Helper()
	locked, err := filepath.Glob(filepath.Join(os.TempDir(), "*", "locked"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range locked {
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a folder needs the execute bit to be emptied
			t.Error(err)
		}
	}
}

const saysNotRemoved = `(?i)\b(remov|delet|clean)`

// installLockingClaude is installClaude with a claude that leaves a folder that cannot be removed.
func installLockingClaude(t *testing.T, out string, steps ...string) fakeClaude {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("this test cannot run as root: permissions would not stop it")
	}
	const lock = "mkdir locked && echo x > locked/file && chmod 500 locked"
	fake := installClaude(t, out, append([]string{readText, lock}, steps...)...)
	t.Cleanup(func() { unlockLeftovers(t) })
	return fake
}

// The name of the test ends up in the path of the folder, so it does not say what the message has to say.
func TestCA23_LockedLeftovers(t *testing.T) {
	cases := []struct{ name, out string }{
		{"with answer", answered()},
		{"without answer", envelope(`"is_error":false,"result":"no"`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installLockingClaude(t, tc.out, printOut)
			got := ask(t.Context(), longTimeout, question())
			got.assertUnavailable(t)
			got.assertSays(t, saysNotRemoved)
			got.assertHides(t, os.TempDir())
		})
	}
}

func TestCA23_LockedLeftoversAfterFailure(t *testing.T) {
	cases := []struct {
		name, step string
		timeout    time.Duration
		says       string
	}{
		{"exit code", exit37, longTimeout, `\b37\b`},
		{"never ends", hang, shortTimeout, saysTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installLockingClaude(t, "", tc.step)
			got := ask(t.Context(), tc.timeout, question())
			got.assertUnavailable(t)
			got.assertSays(t, tc.says)
			got.assertSays(t, saysNotRemoved)
		})
	}
}

func TestCA13_Canceled(t *testing.T) {
	t.Run("while claude runs", func(t *testing.T) {
		fake := installClaude(t, "", readText, hang)
		ctx, canceledAt := cancelWhenReady(t, fake)
		got := ask(ctx, longTimeout, question())
		got.assertCanceled(t)
		got.assertSoonAfterCancel(t, canceledAt)
	})
	t.Run("with locked leftovers", func(t *testing.T) {
		fake := installLockingClaude(t, "", hang)
		ctx, canceledAt := cancelWhenReady(t, fake)
		got := ask(ctx, longTimeout, question())
		got.assertCanceled(t)
		got.assertSays(t, saysNotRemoved)
		got.assertSoonAfterCancel(t, canceledAt)
	})
	t.Run("before asking", func(t *testing.T) {
		fake := installClaude(t, answered(), readText, printOut)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		ask(ctx, longTimeout, question()).assertCanceled(t)
		fake.assertRuns(t, 0)
	})
}
