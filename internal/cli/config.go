package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JuantoC/LuGen/internal/core/config"
	"github.com/JuantoC/LuGen/internal/core/db"
)

func newConfigCmd(deps Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "config",
		Short: "Show the configuration in use and whether the database answers",
		Args:  cobra.NoArgs,
		RunE:  deps.runConfig,
	}
}

func (d Deps) runConfig(cmd *cobra.Command, _ []string) error {
	cmd.SilenceErrors = true
	if d.ConfigErr != nil {
		reportConfigErrors(cmd.ErrOrStderr(), d.ConfigErr)
		return d.ConfigErr
	}
	return showConfig(cmd.Context(), cmd.OutOrStdout(), d.Config)
}

// reportConfigErrors relies on config.Load giving one line per invalid variable.
func reportConfigErrors(w io.Writer, err error) {
	for line := range strings.SplitSeq(err.Error(), "\n") {
		fmt.Fprintf(w, "config error: %s\n", line)
	}
}

func showConfig(ctx context.Context, w io.Writer, cfg config.Config) error {
	fmt.Fprintf(w, "env: %s\n", cfg.Env)
	fmt.Fprintf(w, "database: %s\n", cfg.DatabaseAddress())
	if err := checkDatabase(ctx, cfg.DatabaseURL); err != nil {
		fmt.Fprintf(w, "database status: error: %s\n", singleLine(err))
		return err
	}
	fmt.Fprintln(w, "database status: ok")
	return nil
}

// singleLine keeps every cause: pgx puts each address it tried on its own line, under a header ending in a colon.
func singleLine(err error) string {
	lines := strings.FieldsFunc(err.Error(), func(r rune) bool { return strings.ContainsRune("\r\n\t", r) })
	return strings.ReplaceAll(strings.Join(lines, "; "), ":; ", ": ")
}

func checkDatabase(ctx context.Context, url string) error {
	pool, err := db.Connect(ctx, url)
	if err != nil {
		return fmt.Errorf("check database: %w", err)
	}
	defer closeOrAbandon(pool)
	if err := db.Check(ctx, pool); err != nil {
		return fmt.Errorf("check database: %w", err)
	}
	return nil
}
