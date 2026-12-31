package cli

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/profiles"
	"github.com/JuantoC/LuGen/internal/stages/dummy"
	"github.com/JuantoC/LuGen/internal/stages/filter"
)

const (
	runTimeout = 5 * time.Minute

	stageDummy  = "dummy"
	stageFilter = "filter"
)

type stageRun struct {
	Deps
	itemID int64
}

func newRunCmd(deps Deps) *cobra.Command {
	run := &stageRun{Deps: deps}
	cmd := &cobra.Command{
		Use:       "run <stage> --item <id>",
		Short:     "Run a single stage on one content item",
		ValidArgs: []string{stageDummy, stageFilter},
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE:      run.execute,
	}
	// Not Int64: pflag guesses the base from the prefix, so 010 would be item 8.
	cmd.Flags().Func("item", "`id` of the content item", func(value string) error {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return fmt.Errorf("read id: %w", err)
		}
		run.itemID = id
		return nil
	})
	if err := cmd.MarkFlagRequired("item"); err != nil {
		panic(err)
	}
	return cmd
}

func (r *stageRun) execute(cmd *cobra.Command, args []string) error {
	cmd.SilenceErrors = true
	if r.ConfigErr != nil {
		reportConfigErrors(cmd.ErrOrStderr(), r.ConfigErr)
		return r.ConfigErr
	}
	if args[0] == stageFilter {
		return r.executeFilter(cmd)
	}
	status, err := runDummy(cmd.Context(), r.Config.DatabaseURL, r.itemID)
	return r.report(cmd, stageDummy, status, err)
}

func (r *stageRun) executeFilter(cmd *cobra.Command) error {
	loaded, err := r.loadProfiles(cmd)
	if err != nil {
		return err
	}
	status, err := runFilter(cmd.Context(), r.Config.DatabaseURL, loaded, r.itemID)
	return r.report(cmd, stageFilter, status, err)
}

// loadProfiles also writes in stderr what is wrong with them.
func (d Deps) loadProfiles(cmd *cobra.Command) ([]profiles.Profile, error) {
	loaded, err := profiles.Load(d.Profiles)
	if err != nil {
		reportProfileErrors(cmd.ErrOrStderr(), err)
		return nil, fmt.Errorf("load profiles: %w", err)
	}
	return loaded, nil
}

func (r *stageRun) report(cmd *cobra.Command, stage, status string, err error) error {
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "run error: %s\n", singleLine(err))
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "run: %s: item %d: %s\n", stage, r.itemID, status)
	return nil
}

func runFilter(ctx context.Context, url string, loaded []profiles.Profile, itemID int64) (string, error) {
	pool, err := openDatabase(ctx, url)
	if err != nil {
		return "", err
	}
	defer closeOrAbandon(pool)
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	status, err := filter.Process(ctx, pool, llm.Client{}, loaded, itemID)
	if err != nil {
		// No context added: the text of the stage is the whole message the user sees.
		return "", fmt.Errorf("%w", err)
	}
	return status, nil
}

func runDummy(ctx context.Context, url string, itemID int64) (string, error) {
	pool, err := openDatabase(ctx, url)
	if err != nil {
		return "", err
	}
	defer closeOrAbandon(pool)
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	return processInTransaction(ctx, pool, itemID)
}

func processInTransaction(ctx context.Context, pool *pgxpool.Pool, itemID int64) (string, error) {
	var status string
	var stageErr error
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		if status, err = dummy.Process(ctx, tx, itemID); err != nil {
			// No context added: the text of the stage is the whole message the user sees.
			stageErr = err
		}
		return stageErr
	})
	if stageErr != nil {
		return "", stageErr
	}
	if err != nil {
		return "", fmt.Errorf("run dummy in a transaction: %w", err)
	}
	return status, nil
}
