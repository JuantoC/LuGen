//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
)

// binDirEnv carries the directory of the compiled lugen binary from TestMain to each script.
const binDirEnv = "LUGEN_E2E_BIN_DIR"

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
			return nil
		},
	})
}
