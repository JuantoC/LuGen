//go:build integration

package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/JuantoC/LuGen/internal/core/llm"
)

const (
	// foreign stands for content that no error may repeat.
	foreign = "FOREIGN-CONTENT"
	// maxOutput is the limit of the output of claude: 1 MB.
	maxOutput = 1024 * 1024

	saysTimeout = `(?i)deadline|time[d ]*out|time limit`
	saysTooBig  = `(?i)too (large|long|big)|exceed|limit|larger|more than|1 ?Mi?B|1048576`
)

func TestCA6_NoStructuredOutput(t *testing.T) {
	cases := []struct{ name, out string }{
		{"absent", envelope(`"is_error":false,"result":"` + foreign + `"`)},
		{"null", envelope(`"is_error":false,"result":"` + foreign + `","structured_output":null`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installClaude(t, tc.out, readText, printOut)
			got := ask(t.Context(), longTimeout, question())
			got.assertNoAnswer(t)
			got.assertHides(t, foreign)
		})
	}
}

func TestCA7_ReportedError(t *testing.T) {
	cases := []struct{ name, fields, exit, says string }{
		{"no session", `"is_error":true,"api_error_status":null,"result":"Not logged in"`, "exit 1", "Not logged in"},
		{"unknown model", `"is_error":true,"api_error_status":404,"result":"no such model"`, "exit 1", "no such model"},
		{"exit code 0", `"is_error":true,"result":"Not logged in"`, "exit 0", "Not logged in"},
		{"with structured output", `"is_error":true,"result":"cut short","structured_output":{"score":4}`, "exit 0", "cut short"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installClaude(t, envelope(tc.fields), readText, printOut, tc.exit)
			got := ask(t.Context(), longTimeout, question())
			got.assertUnavailable(t)
			got.assertSays(t, tc.says)
		})
	}
}

func TestCA8_NotInstalled(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	got := ask(t.Context(), longTimeout, question())
	got.assertUnavailable(t)
	got.assertSays(t, "claude")
}

func TestCA9_AbnormalExit(t *testing.T) {
	const (
		complain   = "echo " + foreign + " >&2"
		saysSignal = `(?i)killed|signal:? 9`
	)
	cases := []struct {
		name, out string
		steps     []string
		says      string
	}{
		{"only stderr", "", []string{complain, exit37}, `\b37\b`},
		{"signal", "", []string{complain, killSelf}, saysSignal},
		{"is_error false", envelope(`"is_error":false,"result":"` + foreign + `"`), []string{printOut, exit37}, `\b37\b`},
		{
			"is_error false with structured output",
			envelope(`"is_error":false,"result":"` + foreign + `","structured_output":{"score":4}`),
			[]string{printOut, exit37}, `\b37\b`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installClaude(t, tc.out, append([]string{readText}, tc.steps...)...)
			got := ask(t.Context(), longTimeout, question())
			got.assertUnavailable(t)
			got.assertSays(t, tc.says)
			got.assertHides(t, foreign)
		})
	}
}

func TestCA10_UnexpectedOutput(t *testing.T) {
	document := envelope(`"is_error":false,"result":"` + foreign + `","structured_output":{"score":4}`)
	cases := []struct{ name, out string }{
		{"empty", ""},
		{"plain text", foreign},
		{"cut JSON", strings.TrimSuffix(document, "}\n")},
		{"two documents", document + document},
		{"array", "[" + document + "]"},
		{"object without is_error", envelope(`"result":"` + foreign + `","structured_output":{"score":4}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installClaude(t, tc.out, readText, printOut)
			got := ask(t.Context(), longTimeout, question())
			got.assertUnavailable(t)
			got.assertHides(t, foreign)
		})
	}
}

func TestCA11_OwnTimeout(t *testing.T) {
	cases := []struct {
		name  string
		steps []string
	}{
		{"after reading the text", []string{readText, hang}},
		{"without reading the text", []string{hang}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installClaude(t, "", tc.steps...)
			q := question()
			q.Data = json.RawMessage(`"` + strings.Repeat("more than a pipe holds ", 10_000) + `"`)
			got := ask(t.Context(), shortTimeout, q)
			got.assertUnavailable(t)
			got.assertSays(t, saysTimeout)
			got.assertSoonAfter(t, got.began.Add(shortTimeout))
		})
	}
}

func TestCA12_ZeroClientAnswers(t *testing.T) {
	installClaude(t, answered(), readText, printOut)
	answer, err := llm.Client{}.Ask(t.Context(), question())
	if err != nil || strings.TrimSpace(string(answer)) != `{"score":4}` {
		t.Errorf("Client{}.Ask = %s, %v, want {\"score\":4} and no error", answer, err)
	}
}

func TestCA14_TerminatesChildren(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		fake := installClaude(t, "", readText, leaveChild, hang)
		got := ask(t.Context(), shortTimeout, question())
		got.assertUnavailable(t)
		got.assertSoonAfter(t, got.began.Add(shortTimeout))
		fake.assertGone(t, "claude")
		fake.assertGone(t, "child")
	})
	t.Run("canceled", func(t *testing.T) {
		fake := installClaude(t, "", readText, leaveChild, hang)
		ctx, canceledAt := cancelWhenReady(t, fake)
		got := ask(ctx, longTimeout, question())
		got.assertCanceled(t)
		got.assertSoonAfterCancel(t, canceledAt)
		fake.assertGone(t, "claude")
		fake.assertGone(t, "child")
	})
}

func TestCA15_AnswerWithChildHoldingStdout(t *testing.T) {
	fake := installClaude(t, answered(), readText, leaveChild, printOut, markReady)
	got := ask(t.Context(), longTimeout, question())
	if got.err != nil || strings.TrimSpace(string(got.answer)) != `{"score":4}` {
		t.Errorf("Ask = %s, %v, want {\"score\":4} and no error", got.answer, got.err)
	}
	got.assertSoonAfter(t, fake.readyAt(t))
}

// answerOfSize is a valid answer of exactly that many bytes.
func answerOfSize(size int) string {
	const head, tail = `{"is_error":false,"structured_output":{"score":4},"result":"`, `"}`
	return head + strings.Repeat("x", size-len(head)-len(tail)) + tail
}

func TestCA16_OutputOfExactlyTheLimit(t *testing.T) {
	installClaude(t, answerOfSize(maxOutput), readText, printOut)
	if got := askWithoutError(t, question()); strings.TrimSpace(string(got)) != `{"score":4}` {
		t.Errorf("Ask answer = %s, want {\"score\":4}", got)
	}
}

func TestCA16_OutputOverTheLimit(t *testing.T) {
	cases := []struct {
		name, out string
		steps     []string
	}{
		{"one byte over", answerOfSize(maxOutput + 1), []string{printOut}},
		{"valid answer and one byte more", answerOfSize(maxOutput) + "\n", []string{printOut}},
		{"never stops writing", answered(), []string{"while :; do " + printOut + "; done"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := installClaude(t, tc.out, append([]string{readText}, tc.steps...)...)
			got := ask(t.Context(), longTimeout, question())
			got.assertUnavailable(t)
			got.assertSays(t, saysTooBig)
			if took := got.ended.Sub(got.began); took >= longTimeout {
				t.Errorf("Ask took %v, want it not to wait for the timeout of %v", took, longTimeout)
			}
			fake.assertGone(t, "claude")
		})
	}
}

func TestCA22_StaysAliveOverOutputLimit(t *testing.T) {
	// The child starts first: claude may be terminated as soon as it passes the limit.
	fake := installClaude(t, answerOfSize(maxOutput+1), readText, leaveChild, markReady, printOut, "exec sleep 60")
	got := ask(t.Context(), longTimeout, question())
	got.assertUnavailable(t)
	got.assertSays(t, saysTooBig)
	got.assertSoonAfter(t, fake.readyAt(t))
	fake.assertGone(t, "claude")
	fake.assertGone(t, "child")
}

func assertOneLine(t *testing.T, message string) {
	t.Helper()
	if strings.ContainsAny(message, "\r\n") {
		t.Errorf("Ask error = %q, want a single line", message)
	}
	if !utf8.ValidString(message) {
		t.Errorf("Ask error = %q, want valid UTF-8", message)
	}
}

func TestCA17_ReportedCause(t *testing.T) {
	askWithCause := func(t *testing.T, cause string) outcome {
		t.Helper()
		installClaude(t, envelope(`"is_error":true,"result":"`+cause+`"`), readText, printOut, "exit 1")
		got := ask(t.Context(), longTimeout, question())
		got.assertUnavailable(t)
		assertOneLine(t, got.message())
		return got
	}
	t.Run("long and with several lines", func(t *testing.T) {
		const start = "línea uno\nlínea dos\n"
		got := askWithCause(t, strings.ReplaceAll(start, "\n", `\n`)+strings.Repeat("ñ", 300))
		got.assertSays(t, "línea uno.*línea dos")
		// The margin admits an ellipsis or escaped line breaks inside the 200 characters; a cut by bytes
		// keeps about half.
		most := 200 - utf8.RuneCountInString(start)
		if kept := strings.Count(got.message(), "ñ"); kept > most || kept < most-10 {
			t.Errorf("Ask error keeps %d letters of the cause, want about %d and no more", kept, most)
		}
	})
	t.Run("exactly 200 characters", func(t *testing.T) {
		cause := strings.Repeat("ñ", 199) + "é"
		askWithCause(t, cause).assertSays(t, cause)
	})
	t.Run("carriage returns", func(t *testing.T) {
		askWithCause(t, `first\r\nsecond\rthird`).assertSays(t, "first.*second.*third")
	})
}

func TestCA17_WithoutCause(t *testing.T) {
	cases := []struct{ name, fields, exit, says string }{
		{"empty", `"is_error":true,"result":""`, exit37, `\b37\b`},
		{"absent", `"is_error":true`, exit37, `\b37\b`},
		{"empty with exit code 0", `"is_error":true,"result":""`, "exit 0", `\b0\b`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installClaude(t, envelope(tc.fields), readText, printOut, tc.exit)
			got := ask(t.Context(), longTimeout, question())
			got.assertUnavailable(t)
			got.assertSays(t, `(?i)claude.*error`)
			got.assertSays(t, tc.says)
			assertOneLine(t, got.message())
		})
	}
}

// leakAll copies to stderr everything that claude received.
const leakAll = `cat "$rec/args" "$rec/env" "$rec/text" >&2`

func confidentialQuestion() llm.Question {
	q := question()
	q.Instructions = "CONFIDENTIAL-INSTRUCTIONS"
	q.Data = json.RawMessage(`{"title":"CONFIDENTIAL-TEXT"}`)
	return q
}

// assertConfidential checks the error against everything that setCallerEnv and confidentialQuestion set.
func assertConfidential(t *testing.T, got outcome, passed map[string]string) {
	t.Helper()
	got.assertHides(t, "CONFIDENTIAL-", "never-")
	for _, value := range passed {
		got.assertHides(t, value)
	}
}

func TestCA18_ErrorsHideWhatClaudeReceived(t *testing.T) {
	cases := []struct {
		name, out string
		steps     []string
		timeout   time.Duration
		want      error
	}{
		{"no answer", envelope(`"is_error":false,"result":"CONFIDENTIAL-TEXT"`), []string{printOut}, longTimeout, llm.ErrNoAnswer},
		{"reported error", envelope(`"is_error":true,"result":"Not logged in"`), []string{printOut, "exit 1"}, longTimeout, llm.ErrUnavailable},
		{"exit code", "", []string{exit37}, longTimeout, llm.ErrUnavailable},
		{"signal", "", []string{killSelf}, longTimeout, llm.ErrUnavailable},
		{"unexpected output", "CONFIDENTIAL-TEXT", []string{printOut}, longTimeout, llm.ErrUnavailable},
		{"timeout", "", []string{hang}, shortTimeout, llm.ErrUnavailable},
		{"over the limit", strings.Repeat("CONFIDENTIAL-TEXT", maxOutput/10), []string{printOut}, longTimeout, llm.ErrUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installClaude(t, tc.out, append([]string{readText, leakAll}, tc.steps...)...)
			passed := setCallerEnv(t)
			got := ask(t.Context(), tc.timeout, confidentialQuestion())
			if !errors.Is(got.err, tc.want) {
				t.Errorf("Ask error = %v, want %v", got.err, tc.want)
			}
			assertConfidential(t, got, passed)
		})
	}
	t.Run("not installed", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		passed := setCallerEnv(t)
		got := ask(t.Context(), longTimeout, confidentialQuestion())
		got.assertUnavailable(t)
		assertConfidential(t, got, passed)
	})
	t.Run("canceled", func(t *testing.T) {
		fake := installClaude(t, "", readText, leakAll, hang)
		passed := setCallerEnv(t)
		ctx, _ := cancelWhenReady(t, fake)
		got := ask(ctx, longTimeout, confidentialQuestion())
		got.assertCanceled(t)
		assertConfidential(t, got, passed)
	})
}

func assertExpired(t *testing.T, got outcome) {
	t.Helper()
	got.assertUnavailable(t)
	got.assertSays(t, saysTimeout)
	if errors.Is(got.err, context.Canceled) {
		t.Errorf("Ask error = %v, want one that is not %q", got.err, context.Canceled)
	}
}

func TestCA21_CallerDeadline(t *testing.T) {
	cases := []struct {
		name    string
		timeout time.Duration
	}{
		{"shorter than Timeout", longTimeout},
		{"with the default Timeout", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := installClaude(t, "", readText, hang)
			deadline := time.Now().Add(shortTimeout)
			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			defer cancel()
			got := ask(ctx, tc.timeout, question())
			assertExpired(t, got)
			got.assertSoonAfter(t, deadline)
			fake.assertRuns(t, 1)
		})
	}
	t.Run("already expired", func(t *testing.T) {
		fake := installClaude(t, answered(), readText, printOut)
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		got := ask(ctx, longTimeout, question())
		assertExpired(t, got)
		got.assertSoonAfter(t, got.began)
		fake.assertRuns(t, 0)
	})
}

func TestCA24_CannotStart(t *testing.T) {
	bin := installProgram(t, "#!/nonexistent/interpreter\n")
	t.Setenv("TMPDIR", t.TempDir())
	got := ask(t.Context(), longTimeout, question())
	got.assertUnavailable(t)
	got.assertSays(t, "claude")
	got.assertSays(t, os.ErrNotExist.Error()+"|no such file")
	got.assertHides(t, bin)
	assertNothingLeft(t)
}
