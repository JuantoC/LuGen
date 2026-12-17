package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JuantoC/LuGen/internal/core/db"
)

func newMigrateCmd(deps Deps) *cobra.Command {
	return &cobra.Command{
		Use:           "migrate",
		Short:         "Apply the pending database migrations (content tables and the River queue)",
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		RunE:          deps.runMigrate,
	}
}

func (d Deps) runMigrate(cmd *cobra.Command, _ []string) error {
	if d.ConfigErr != nil {
		reportConfigErrors(cmd.ErrOrStderr(), d.ConfigErr)
		return d.ConfigErr
	}
	if err := migrateDatabase(cmd.Context(), d.Config.DatabaseURL, cmd.ErrOrStderr()); err != nil {
		firstLine, _, _ := strings.Cut(err.Error(), "\n")
		fmt.Fprintf(cmd.ErrOrStderr(), "migrate error: %s\n", firstLine)
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), "migrations: ok")
	return nil
}

// migrateDatabase logs from warn up: River reports every migration at info, and a successful run keeps stderr empty.
func migrateDatabase(ctx context.Context, url string, stderr io.Writer) error {
	pool, err := db.Connect(ctx, url)
	if err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	defer pool.Close()
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if err := db.Migrate(ctx, pool, logger); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	return nil
}
