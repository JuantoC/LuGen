//go:build e2e

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
)

// binDirEnv carries the directory of the compiled lugen binary from TestMain to each script.
const binDirEnv = "LUGEN_E2E_BIN_DIR"

const (
	defaultTestDatabaseURL = "postgresql://lugen:lugen@localhost:5432/lugen_test" //nolint:gosec // G101: public local-dev default, same as compose.yaml
	defaultPostgresPort    = "5432"
	wrongPassword          = "contrasena-incorrecta" //nolint:gosec // G101: deliberately wrong password for CA10
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "lugen-e2e")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := buildLugen(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.Setenv(binDirEnv, dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

// buildLugen compiles the real binary; with GOCOVERDIR set it is instrumented so the scripts add
// to the coverage (https://go.dev/doc/build-cover).
func buildLugen(dir string) error {
	args := []string{"build", "-o", filepath.Join(dir, "lugen")}
	if os.Getenv("GOCOVERDIR") != "" {
		args = append(args, "-cover", "-covermode=atomic", "-coverpkg=github.com/JuantoC/LuGen/...")
	}
	//nolint:gosec // G204: builds this module's own binary; the arguments are fixed above.
	out, err := exec.CommandContext(context.Background(), "go", append(args, "github.com/JuantoC/LuGen/cmd/lugen")...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("build lugen: %w\n%s", err, out)
	}
	return nil
}

func TestScripts(t *testing.T) {
	testscript.Run(t, testscript.Params{
		Dir: "testdata/script",
		Setup: func(env *testscript.Env) error {
			env.Setenv("PATH", os.Getenv(binDirEnv)+string(os.PathListSeparator)+env.Getenv("PATH"))
			return setTestDatabase(env)
		},
		Cmds: map[string]func(ts *testscript.TestScript, neg bool, args []string){
			"exitcode": cmdExitCode,
		},
	})
}

// setTestDatabase points lugen at the test database and exposes to the scripts what they assert
// against: the address without credentials, the user:password pair and a URL with a wrong password.
func setTestDatabase(env *testscript.Env) error {
	raw := os.Getenv("LUGEN_TEST_DATABASE_URL")
	if raw == "" {
		raw = defaultTestDatabaseURL
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("LUGEN_TEST_DATABASE_URL is not a valid url")
	}
	password, _ := u.User.Password()
	port := u.Port()
	if port == "" {
		port = defaultPostgresPort
	}
	wrong := *u
	wrong.User = url.UserPassword(u.User.Username(), wrongPassword)

	env.Setenv("LUGEN_DATABASE_URL", raw)
	env.Setenv("TEST_DB_ADDRESS", net.JoinHostPort(u.Hostname(), port)+u.Path)
	env.Setenv("TEST_DB_USERINFO", u.User.Username()+":"+password)
	env.Setenv("TEST_DB_WRONG_PASSWORD_URL", wrong.String())
	return nil
}

// cmdExitCode runs a program like exec and asserts its exact exit code: exitcode <n> <prog> [args...].
func cmdExitCode(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("usage: exitcode <n> <prog> [args...]")
	}
	want, err := strconv.Atoi(args[0])
	if err != nil {
		ts.Fatalf("exitcode: invalid code %q", args[0])
	}
	got := exitCode(ts, args[1], ts.Exec(args[1], args[2:]...))
	if got != want {
		ts.Fatalf("%s exit code = %d, want %d", args[1], got, want)
	}
}

// exitCode turns the result of ts.Exec into the process exit code; any other failure stops the script.
func exitCode(ts *testscript.TestScript, prog string, err error) int {
	if err == nil {
		return 0
	}
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		ts.Fatalf("exitcode: run %s: %v", prog, err)
	}
	return exitErr.ExitCode()
}
