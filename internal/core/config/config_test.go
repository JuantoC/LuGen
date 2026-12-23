package config_test

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/JuantoC/LuGen/internal/core/config"
)

func getenvFrom(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

func mustLoad(t *testing.T, vars map[string]string) config.Config {
	t.Helper()
	got, err := config.Load(getenvFrom(vars))
	if err != nil {
		t.Fatalf("Load(%v) error = %v, want nil", vars, err)
	}
	return got
}

func TestCA3_MissingOrEmptyVariablesTakeTheDefaults(t *testing.T) {
	want := config.Config{Env: "dev", DatabaseURL: "postgresql://lugen:lugen@localhost:5432/lugen"}
	tests := []struct {
		name string
		vars map[string]string
	}{
		{name: "absent", vars: map[string]string{}},
		{name: "empty", vars: map[string]string{"LUGEN_ENV": "", "LUGEN_DATABASE_URL": ""}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := mustLoad(t, tc.vars)
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("Load(%v) mismatch (-want +got):\n%s", tc.vars, diff)
			}
		})
	}
}

func TestCA4_AcceptsPostgresSchemes(t *testing.T) {
	urls := []string{
		"postgres://u:p@db:5432/x",
		"postgresql://u:p@db:5432/x",
	}
	for _, raw := range urls {
		t.Run(raw, func(t *testing.T) {
			got := mustLoad(t, map[string]string{"LUGEN_DATABASE_URL": raw})
			if got.DatabaseURL != raw {
				t.Errorf("Load(LUGEN_DATABASE_URL=%q).DatabaseURL = %q, want it unchanged", raw, got.DatabaseURL)
			}
		})
	}
}

func TestCA4_RejectsOtherSchemesWithoutThePassword(t *testing.T) {
	raw := "mysql://lugen:s3cr3t0@localhost:5432/lugen"

	got, err := config.Load(getenvFrom(map[string]string{"LUGEN_DATABASE_URL": raw}))

	if err == nil {
		t.Fatalf("Load(LUGEN_DATABASE_URL=%q) error = nil, want an error", raw)
	}
	if !strings.HasPrefix(err.Error(), "LUGEN_DATABASE_URL: ") {
		t.Errorf("Load(LUGEN_DATABASE_URL=%q) error = %q, want prefix %q", raw, err, "LUGEN_DATABASE_URL: ")
	}
	if strings.Contains(err.Error(), "s3cr3t0") {
		t.Errorf("Load(LUGEN_DATABASE_URL=%q) error = %q, must not contain the password", raw, err)
	}
	if diff := cmp.Diff(config.Config{}, got); diff != "" {
		t.Errorf("Load(LUGEN_DATABASE_URL=%q) config mismatch (-want +got):\n%s", raw, diff)
	}
}

func TestCA20_DatabaseAddressHasNoCredentials(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{name: "no port uses 5432", url: "postgresql://lugen:lugen@db/lugen", want: "db:5432/lugen"},
		{name: "drops user, password and query", url: "postgres://u:p4ss@h:6543/x?sslmode=disable", want: "h:6543/x"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := config.Config{Env: "dev", DatabaseURL: tc.url}
			if got := c.DatabaseAddress(); got != tc.want {
				t.Errorf("DatabaseAddress() for %q = %q, want %q", tc.url, got, tc.want)
			}
		})
	}
}

// rejectedURL asserts that Load turns raw into the one-line error that asks for percent-encoding, without
// any of the leaks, and returns its text.
func rejectedURL(t *testing.T, raw string, leaks ...string) string {
	t.Helper()
	got, err := config.Load(getenvFrom(map[string]string{"LUGEN_DATABASE_URL": raw}))
	if err == nil {
		t.Fatalf("Load(LUGEN_DATABASE_URL=%q) error = nil, want an error", raw)
	}
	if diff := cmp.Diff(config.Config{}, got); diff != "" {
		t.Errorf("Load(LUGEN_DATABASE_URL=%q) config mismatch (-want +got):\n%s", raw, diff)
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "LUGEN_DATABASE_URL: ") || !strings.Contains(msg, "percent-encoded") {
		t.Errorf("Load(LUGEN_DATABASE_URL=%q) error = %q, want prefix %q and %q in it", raw, msg, "LUGEN_DATABASE_URL: ", "percent-encoded")
	}
	assertContainsNone(t, msg, append([]string{raw, "\n"}, leaks...))
	return msg
}

func assertContainsNone(t *testing.T, msg string, forbidden []string) {
	t.Helper()
	for _, text := range forbidden {
		if strings.Contains(msg, text) {
			t.Errorf("Load error = %q, must not contain %q", msg, text)
		}
	}
}

func TestCA3_RejectsAnUnescapedSeparatorInThePassword(t *testing.T) {
	urls := []string{
		"postgresql://lugen:123/s3cr3t@127.0.0.1:1/lugen",
		"postgresql://lugen:123?s3cr3t@127.0.0.1:1/lugen",
		"postgresql://lugen:123#s3cr3t@127.0.0.1:1/lugen",
	}
	for _, raw := range urls {
		t.Run(raw, func(t *testing.T) {
			rejectedURL(t, raw, "123", "s3cr3t", "127.0.0.1")
		})
	}
}

func TestCA4_RejectsAPasswordThatStartsWithTheSeparator(t *testing.T) {
	urls := []string{
		"postgresql://lugen:/s3cr3t@127.0.0.1:1/lugen",
		"postgresql://lugen:?s3cr3t@127.0.0.1:1/lugen",
		"postgresql://lugen:#s3cr3t@127.0.0.1:1/lugen",
	}
	for _, raw := range urls {
		t.Run(raw, func(t *testing.T) {
			got := rejectedURL(t, raw, "s3cr3t", "127.0.0.1")
			want := rejectedURL(t, "postgresql://lugen:123/s3cr3t@127.0.0.1:1/lugen")
			if got != want {
				t.Errorf("Load(LUGEN_DATABASE_URL=%q) error = %q, want the one of CA3 %q", raw, got, want)
			}
		})
	}
}

func TestCA5_AcceptsAnEscapedPassword(t *testing.T) {
	raw := "postgresql://lugen:123%2Fa%3Fb%23c%40d@127.0.0.1:1/lugen"

	got := mustLoad(t, map[string]string{"LUGEN_DATABASE_URL": raw})

	if got.DatabaseURL != raw {
		t.Errorf("Load(LUGEN_DATABASE_URL=%q).DatabaseURL = %q, want it unchanged", raw, got.DatabaseURL)
	}
	if address, want := got.DatabaseAddress(), "127.0.0.1:1/lugen"; address != want {
		t.Errorf("DatabaseAddress() for %q = %q, want %q", raw, address, want)
	}
}

func TestCA6_AcceptsURLsWithoutALiteralAtAfterTheAuthority(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{name: "query", url: "postgres://u:p@h:6543/x?sslmode=disable"},
		{name: "no user", url: "postgresql://localhost:5432/lugen"},
		{name: "escaped at in the database name", url: "postgresql://u:p@h/a%40b"},
		{name: "escaped at in the query", url: "postgresql://u:p@h/x?application_name=a%40b"},
		{name: "escaped at next to a non-ASCII letter in the database name", url: "postgresql://u:p@h/año%40b"},
		{name: "escaped at next to a space in the database name", url: "postgresql://u:p@h/a b%40c"},
		{name: "escaped at next to a non-ASCII letter in the fragment", url: "postgresql://u:p@h/x#ñ%40b"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := mustLoad(t, map[string]string{"LUGEN_DATABASE_URL": tc.url})
			if got.DatabaseURL != tc.url {
				t.Errorf("Load(LUGEN_DATABASE_URL=%q).DatabaseURL = %q, want it unchanged", tc.url, got.DatabaseURL)
			}
		})
	}
}

func TestCA7_RejectsALiteralAtAfterTheAuthority(t *testing.T) {
	legal := []string{"a@b", "application_name"}
	password := []string{"12@3", "s3cr3t", "127.0.0.1"}
	tests := []struct {
		name  string
		url   string
		leaks []string
	}{
		{name: "path", url: "postgresql://u:p@h/a@b", leaks: legal},
		{name: "query", url: "postgresql://u:p@h/db?application_name=a@b", leaks: legal},
		{name: "fragment", url: "postgresql://u:p@h/db#a@b", leaks: legal},
		{name: "password with at and slash", url: "postgresql://lugen:12@3/s3cr3t@127.0.0.1:1/lugen", leaks: password},
		{name: "password with at and question mark", url: "postgresql://lugen:12@3?s3cr3t@127.0.0.1:1/lugen", leaks: password},
		{name: "password with at and hash", url: "postgresql://lugen:12@3#s3cr3t@127.0.0.1:1/lugen", leaks: password},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if msg := rejectedURL(t, tc.url, tc.leaks...); !strings.Contains(msg, "%40") {
				t.Errorf("Load(LUGEN_DATABASE_URL=%q) error = %q, want it to contain %q", tc.url, msg, "%40")
			}
		})
	}
}
