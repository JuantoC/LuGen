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
	want := config.Config{Env: "dev", DatabaseURL: "postgresql://lugen:lugen@localhost:5432/lugen"} //nolint:gosec // G101: public local-dev default, same as compose.yaml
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
	raw := "mysql://lugen:s3cr3t0@localhost:5432/lugen" //nolint:gosec // G101: fake password, the test checks it never leaks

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
		{name: "no port uses 5432", url: "postgresql://lugen:lugen@db/lugen", want: "db:5432/lugen"},                  //nolint:gosec // G101: public local-dev credentials, not a secret
		{name: "drops user, password and query", url: "postgres://u:p4ss@h:6543/x?sslmode=disable", want: "h:6543/x"}, //nolint:gosec // G101: fake password, the test checks it is dropped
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
