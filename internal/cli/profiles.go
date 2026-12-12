package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JuantoC/LuGen/internal/core/profiles"
)

func newProfilesCmd(deps Deps) *cobra.Command {
	return &cobra.Command{
		Use:           "profiles",
		Short:         "List the channel profiles built into the binary",
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		RunE:          deps.runProfiles,
	}
}

func (d Deps) runProfiles(cmd *cobra.Command, _ []string) error {
	loaded, err := profiles.Load(d.Profiles)
	if err != nil {
		reportProfileErrors(cmd.ErrOrStderr(), err)
		return fmt.Errorf("load profiles: %w", err)
	}
	for _, p := range loaded {
		fmt.Fprintf(cmd.OutOrStdout(), "%s: %s: %s\n", p.Name, p.Language, p.Topic)
	}
	return nil
}

// reportProfileErrors relies on profiles.Load giving one line per problem.
func reportProfileErrors(w io.Writer, err error) {
	for line := range strings.SplitSeq(err.Error(), "\n") {
		fmt.Fprintf(w, "profile error: %s\n", line)
	}
}
