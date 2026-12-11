// Package cli builds the lugen command line.
package cli

import (
	"io"

	"github.com/spf13/cobra"
)

const version = "0.1.0"

// Run executes lugen with args and returns the process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	root := newRoot()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if err := root.Execute(); err != nil {
		return 1
	}
	return 0
}

func newRoot() *cobra.Command {
	return &cobra.Command{
		Use:          "lugen",
		Short:        "Automated pipeline that turns recent scientific papers into short videos",
		Version:      version,
		SilenceUsage: true,
	}
}
