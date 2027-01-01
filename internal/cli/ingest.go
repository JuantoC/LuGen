package cli

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/JuantoC/LuGen/internal/core/profiles"
	"github.com/JuantoC/LuGen/internal/stages/filter"
	"github.com/JuantoC/LuGen/internal/stages/ingest"
)

const (
	ingestTimeout = 5 * time.Minute

	pageLimitWarning = "stopped at the limit of 20 pages, older articles of the last 7 days may be missing"
)

func newIngestCmd(deps Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "ingest <profile>",
		Short: "Read the feed of a profile and store its new articles",
		Args:  cobra.ExactArgs(1),
		RunE:  deps.runIngest,
	}
}

func (d Deps) runIngest(cmd *cobra.Command, args []string) error {
	cmd.SilenceErrors = true
	if d.ConfigErr != nil {
		reportConfigErrors(cmd.ErrOrStderr(), d.ConfigErr)
		return d.ConfigErr
	}
	loaded, err := d.loadProfiles(cmd)
	if err != nil {
		return err
	}
	done, err := ingestProfile(cmd.Context(), d.Config.DatabaseURL, loaded, args[0])
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "ingest error: %s\n", singleLine(err))
		return err
	}
	reportIngest(cmd, args[0], done)
	return nil
}

type ingestion struct {
	ingest.Result
	pageLimitReached bool
}

func reportIngest(cmd *cobra.Command, profile string, done ingestion) {
	fmt.Fprintf(cmd.OutOrStdout(), "ingest: %s: %d new, %d rejected, %d already known, %d ignored\n",
		profile, done.New, done.Rejected, done.Known, done.Ignored)
	if done.pageLimitReached {
		fmt.Fprintf(cmd.ErrOrStderr(), "ingest warning: %s\n", pageLimitWarning)
	}
}

func ingestProfile(ctx context.Context, databaseURL string, loaded []profiles.Profile, name string) (ingestion, error) {
	profile, err := profileWithSource(loaded, name)
	if err != nil {
		return ingestion{}, err
	}
	pool, err := openDatabase(ctx, databaseURL)
	if err != nil {
		return ingestion{}, err
	}
	defer closeOrAbandon(pool)
	ctx, cancel := context.WithTimeout(ctx, ingestTimeout)
	defer cancel()
	reading, err := ingest.Read(ctx, &http.Client{}, *profile.Source, time.Now())
	if err != nil {
		return ingestion{}, fmt.Errorf("read the source: %w", err)
	}
	result, err := saveInTransaction(ctx, pool, profile, reading)
	return ingestion{result, reading.PageLimitReached}, err
}

func profileWithSource(loaded []profiles.Profile, name string) (profiles.Profile, error) {
	i := slices.IndexFunc(loaded, func(p profiles.Profile) bool { return p.Name == name })
	if i < 0 {
		return profiles.Profile{}, fmt.Errorf("unknown profile %q", name)
	}
	if loaded[i].Source == nil {
		return profiles.Profile{}, fmt.Errorf("profile %q has no source", name)
	}
	return loaded[i], nil
}

func saveInTransaction(
	ctx context.Context, pool *pgxpool.Pool, profile profiles.Profile, reading ingest.Reading,
) (ingest.Result, error) {
	var result ingest.Result
	// A stricter level, set in the database or its URL, would hide what the run that held the profile lock committed.
	options := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	err := pgx.BeginTxFunc(ctx, pool, options, func(tx pgx.Tx) error {
		saved, ingestedIDs, err := ingest.Save(ctx, tx, profile, reading)
		if err != nil {
			return fmt.Errorf("save the articles: %w", err)
		}
		result = saved
		if err := filter.Enqueue(ctx, tx, ingestedIDs); err != nil {
			return fmt.Errorf("queue the articles: %w", err)
		}
		return nil
	})
	if err != nil {
		return ingest.Result{}, fmt.Errorf("ingest in a transaction: %w", err)
	}
	return result, nil
}
