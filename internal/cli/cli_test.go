package cli_test

import (
	"bytes"
	"io"
	"testing"

	"github.com/JuantoC/LuGen/internal/cli"
)

func TestVersionPrintsTheReleaseNumber(t *testing.T) {
	var out bytes.Buffer

	code := cli.Run([]string{"--version"}, &out, io.Discard)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if got, want := out.String(), "lugen version 0.1.0\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}
