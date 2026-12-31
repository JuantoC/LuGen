//go:build integration

package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/JuantoC/LuGen/internal/core/llm"
)

const (
	escapedAt = `\u0040`
	// notJSON starts like a mention, which claude would open.
	notJSON = "@/etc/passwd"
)

func questionAbout(data json.RawMessage) llm.Question {
	q := question()
	q.Data = data
	return q
}

func assertSameJSONWithoutAt(t *testing.T, got, want string) {
	t.Helper()
	if strings.Contains(got, "@") {
		t.Errorf("claude read %q, want no literal @", got)
	}
	if diff := cmp.Diff(decode(t, want), decode(t, got)); diff != "" {
		t.Errorf("decoded stdin of claude (-want +got):\n%s", diff)
	}
}

func TestCA1_SendsNoLiteralAt(t *testing.T) {
	cases := []struct{ name, data string }{
		{"absolute path in a value", `{"title":"see @/etc/passwd now"}`},
		{"relative path in a value", `{"title":"see @docs/PLAN.md now"}`},
		{"key", `{"@/etc/passwd":{"@relative":1}}`},
		{"list", `["@/etc/passwd",["@relative","a@b.example"]]`},
		{"JSON inside a string", `{"note":"{\"body\":\"@/etc/passwd\",\"@relative\":\"\\n@\"}"}`},
		{"string as the whole document", `"@/etc/passwd"`},
		{"after an escaped backslash", `{"title":"\\@/etc/passwd \\\\@relative"}`},
		{"next to one already escaped", `{"title":"\u0040/etc/passwd @/etc/passwd \\u0040"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := installClaude(t, answered(), readText, printOut)
			q := questionAbout(json.RawMessage(tc.data))
			askWithoutError(t, q)
			assertSameJSONWithoutAt(t, fake.saw(t, "text"), tc.data)
			if string(q.Data) != tc.data {
				t.Errorf("Data after Ask = %q, want it unchanged: %q", q.Data, tc.data)
			}
		})
	}
}

func TestCA2_SendsDataThroughStdin(t *testing.T) {
	// Decoding and encoding again would change the spaces, the escapes, the numbers and the repeated key.
	const item = "\t{ \"línea ajena\" : \"--model $(id) <b>&amp;</b> \\\"x\\\" \\/ \\u00e1 \\r\\n user@example.invalid\",\r\n" +
		"\t  \"id\" : 12345678901234567890123, \"big\" : 1.50E+400, \"z\" : null, \"a\" : [ ], \"a\" : -0.0 }"
	data := " \n[\n" + strings.Repeat(item+" ,\n\n", 220*1024/len(item)) + item + "\n]\r\n "
	fake := installClaude(t, answered(), readText, printOut)
	askWithoutError(t, questionAbout(json.RawMessage(data)))
	want := strings.ReplaceAll(data, "@", escapedAt)
	if got := fake.saw(t, "text"); got != want {
		t.Errorf("claude read %d bytes that differ from the %d bytes of Data with each @ escaped", len(got), len(want))
	}
	arguments := strings.Join(fake.args(t), "\n")
	for _, part := range []string{"línea ajena", "$(id)", "example.invalid", "12345678901234567890123"} {
		if strings.Contains(arguments, part) {
			t.Errorf("claude arguments contain %q of Data, want it only in stdin", part)
		}
	}
}

// assertInvalidData checks the kind of failure: neither the system nor claude is to blame.
func (o outcome) assertInvalidData(t *testing.T) {
	t.Helper()
	if o.err == nil {
		t.Error("Ask error = nil, want one about invalid data")
	}
	for _, never := range []error{llm.ErrUnavailable, llm.ErrNoAnswer, context.Canceled} {
		if errors.Is(o.err, never) {
			t.Errorf("Ask error = %v, want one that is not %q", o.err, never)
		}
	}
	if o.answer != nil {
		t.Errorf("Ask answer = %s for invalid data, want nil", o.answer)
	}
}

func TestCA3_RejectsDataThatIsNotJSON(t *testing.T) {
	cases := []struct {
		name string
		data json.RawMessage
	}{
		{"nil", nil},
		{"empty", json.RawMessage{}},
		{"only spaces", json.RawMessage(" \t\r\n ")},
		{"plain text", json.RawMessage("an article")},
		{"command", json.RawMessage("/context")},
		{"mention", json.RawMessage(notJSON)},
		{"cut JSON", json.RawMessage(`{"title":"an article"`)},
		{"two documents", json.RawMessage(`{"title":"one"} {"title":"two"}`)},
		{"document and a command", json.RawMessage("{}\n/context")},
		// Escaping the @ before validating would turn this one into valid JSON.
		{"single backslash before @", json.RawMessage(`"\@/etc/passwd"`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := installClaude(t, answered(), readText, printOut)
			ask(t.Context(), longTimeout, questionAbout(tc.data)).assertInvalidData(t)
			fake.assertRuns(t, 0)
			assertNothingLeft(t)
		})
	}
}

func TestCA4_InvalidDataErrorHidesContent(t *testing.T) {
	// The parser of the standard library quotes the byte that it rejects: Î is the first one of Ω.
	cases := []struct {
		name, data string
		hides      []string
	}{
		{"plain text", "Ωmega " + foreign, []string{"Ω", "Î", "mega", "FOREIGN", "CONTENT"}},
		{"cut JSON", `{"` + foreign + `":"Ωmega`, []string{"Ω", "Î", "mega", "FOREIGN", "CONTENT"}},
		{"text after a document", `{"k":"` + foreign + `"} ~mega`, []string{"~", "mega", "FOREIGN", "CONTENT"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installClaude(t, answered(), readText, printOut)
			got := ask(t.Context(), longTimeout, questionAbout(json.RawMessage(tc.data)))
			got.assertSays(t, `(?i)\bdata\b`)
			got.assertSays(t, `(?i)invalid JSON|not (a )?(valid )?JSON|JSON.*(invalid|not valid)`)
			got.assertHides(t, tc.hides...)
		})
	}
}

func TestCA5_InvalidDataComesBeforeOtherFailures(t *testing.T) {
	assertSameError := func(t *testing.T, ctx context.Context, fake fakeClaude, want string) {
		t.Helper()
		got := ask(ctx, longTimeout, questionAbout(json.RawMessage(notJSON)))
		got.assertInvalidData(t)
		if got.message() != want {
			t.Errorf("Ask error = %q, want the one of invalid data alone: %q", got.message(), want)
		}
		fake.assertRuns(t, 0)
	}
	invalidDataAlone := func(t *testing.T) string {
		t.Helper()
		installClaude(t, answered(), readText, printOut)
		return ask(t.Context(), longTimeout, questionAbout(json.RawMessage(notJSON))).message()
	}
	t.Run("no temporary folder", func(t *testing.T) {
		want := invalidDataAlone(t)
		fake := installClaude(t, answered(), readText, printOut)
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		assertSameError(t, t.Context(), fake, want)
	})
	t.Run("already canceled", func(t *testing.T) {
		want := invalidDataAlone(t)
		fake := installClaude(t, answered(), readText, printOut)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assertSameError(t, ctx, fake, want)
	})
}

func TestCA6_DisablesAttachments(t *testing.T) {
	t.Run("not defined", func(t *testing.T) {
		fake := installClaude(t, answered(), readText, printOut)
		want := setCallerEnv(t)
		t.Setenv(disableAttachments, "")
		unsetEnv(t, disableAttachments)
		askWithoutError(t, question())
		assertEnv(t, fake.env(t), want)
	})
	for _, value := range []string{"0", "false", ""} {
		t.Run("defined as "+strconv.Quote(value), func(t *testing.T) {
			fake := installClaude(t, answered(), readText, printOut)
			want := setCallerEnv(t)
			t.Setenv(disableAttachments, value)
			askWithoutError(t, question())
			assertEnv(t, fake.env(t), want)
		})
	}
}
