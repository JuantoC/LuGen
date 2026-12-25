// Package cli builds the lugen command line.
package cli

import (
	"context"
	"io"
	"io/fs"

	"github.com/spf13/cobra"

	"github.com/JuantoC/LuGen/internal/core/config"
)

const version = "0.1.0"

// Deps is what main hands to the commands: the loaded configuration, its validation error, the channel
// profiles and the writers.
type Deps struct {
	Config    config.Config
	ConfigErr error
	Profiles  fs.FS
	Stdout    io.Writer
	Stderr    io.Writer
}

// Run executes lugen with args and returns the process exit code.
func Run(ctx context.Context, args []string, deps Deps) int {
	root := newRoot(deps)
	root.SetArgs(args)
	root.SetOut(deps.Stdout)
	root.SetErr(deps.Stderr)
	if err := root.ExecuteContext(ctx); err != nil {
		return 1
	}
	return 0
}

func newRoot(deps Deps) *cobra.Command {
	root := &cobra.Command{
		Use:          "lugen",
		Short:        "Automated pipeline that turns recent scientific papers into short videos",
		Version:      version,
		SilenceUsage: true,
	}
	root.AddCommand(
		newConfigCmd(deps), newDrainCmd(deps), newIngestCmd(deps), newMigrateCmd(deps), newProfilesCmd(deps),
		newRunCmd(deps),
	)
	return root
}
