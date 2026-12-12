package cli_test

import (
	"bytes"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/JuantoC/LuGen/internal/cli"
)

func runProfiles(t *testing.T, fsys fstest.MapFS) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = cli.Run(t.Context(), []string{"profiles"}, cli.Deps{Profiles: fsys, Stdout: &out, Stderr: &errOut})
	return code, out.String(), errOut.String()
}

func TestCA14_ProfilesReportsEachErrorWithoutTrace(t *testing.T) {
	fsys := fstest.MapFS{
		"ok.yaml": {Data: []byte("topic: t\nlanguage: es\npublish:\n  network: youtube\n")},
		"b.yaml":  {Data: []byte("topic: t\nlanguage: fr\npublish:\n  network: youtube\n")},
		"a.yaml":  {Data: []byte("topic: t\nlanguage: es\nvoice: x\npublish:\n  network: youtube\n")},
	}

	code, stdout, stderr := runProfiles(t, fsys)

	if code != 1 {
		t.Errorf("lugen profiles exit code = %d, want 1", code)
	}
	if stdout != "" {
		t.Errorf("lugen profiles stdout = %q, want empty", stdout)
	}
	lines := splitLines(t, stderr, 2)
	assertLineWithMessage(t, lines[0], "profile error: a: -: ")
	if want := `profile error: b: language: must be es or en, got "fr"`; lines[1] != want {
		t.Errorf("lugen profiles stderr line 1 = %q, want %q", lines[1], want)
	}
	assertNoTraceNorUsage(t, stderr)
}

// splitLines returns the lines of output, failing unless it is exactly n newline-terminated lines.
func splitLines(t *testing.T, output string, n int) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	if !strings.HasSuffix(output, "\n") || len(lines) != n {
		t.Fatalf("lugen profiles output = %q, want exactly %d newline-terminated lines", output, n)
	}
	return lines
}

// assertLineWithMessage checks that line is prefix followed by a non-empty message.
func assertLineWithMessage(t *testing.T, line, prefix string) {
	t.Helper()
	if message, ok := strings.CutPrefix(line, prefix); !ok || strings.TrimSpace(message) == "" {
		t.Errorf("lugen profiles stderr line = %q, want %q followed by a non-empty message", line, prefix)
	}
}

// assertNoTraceNorUsage checks that output carries neither a stack trace nor cobra's usage text.
func assertNoTraceNorUsage(t *testing.T, output string) {
	t.Helper()
	for _, banned := range []string{"Usage:", "goroutine", "panic"} {
		if strings.Contains(output, banned) {
			t.Errorf("lugen profiles stderr = %q, want no %q", output, banned)
		}
	}
}

func TestCA15_ProfilesListsValidProfilesSortedByName(t *testing.T) {
	fsys := fstest.MapFS{
		"b.yaml": {Data: []byte("topic: beta\nlanguage: en\npublish:\n  network: youtube\n")},
		"a.yaml": {Data: []byte("topic: alfa\nlanguage: es\npublish:\n  network: youtube\n")},
	}

	code, stdout, stderr := runProfiles(t, fsys)

	if code != 0 {
		t.Errorf("lugen profiles exit code = %d, want 0", code)
	}
	if want := "a: es: alfa\nb: en: beta\n"; stdout != want {
		t.Errorf("lugen profiles stdout = %q, want %q", stdout, want)
	}
	if stderr != "" {
		t.Errorf("lugen profiles stderr = %q, want empty", stderr)
	}
}
