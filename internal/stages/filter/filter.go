// Package filter judges an ingested article with Claude and accepts or rejects it.
package filter

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/profiles"
)

const (
	statusIngested = "ingested"
	statusFiltered = "filtered"
	statusRejected = "rejected"
	statusFailed   = "failed"

	reasonRepeatedStory = "repeated story"
	reasonScoreTooLow   = "score too low"

	reasonNoAnswer       = "no structured answer"
	reasonNoArticle      = "no article"
	reasonUnknownProfile = "unknown profile"
	reasonNoFilter       = "no filter in the profile"
)

var (
	ErrItemNotFound       = errors.New("not found")
	ErrNoArticle          = errors.New("has no article")
	ErrStatusNotProcessed = errors.New("filter processes ingested")
	ErrUnknownProfile     = errors.New("unknown profile")
	ErrNoFilter           = errors.New("has no filter")
)

// Process returns the status the item ends in. It takes the pool because no transaction may be open while Claude answers.
func Process(
	ctx context.Context, pool *pgxpool.Pool, client llm.Client, loaded []profiles.Profile, itemID int64,
) (string, error) {
	item, err := readItem(ctx, pool, itemID)
	if err != nil {
		return "", err
	}
	if item.isDecided() {
		return item.status, nil
	}
	if item.status != statusIngested {
		return "", fmt.Errorf("content item %d is %s, %w", itemID, item.status, ErrStatusNotProcessed)
	}
	judged, err := judge(ctx, pool, client, loaded, itemID)
	if err != nil {
		return "", err
	}
	return save(ctx, pool, itemID, judged)
}

type contentItem struct {
	status    string
	hasResult bool
}

// isDecided needs the result: the ingestion also rejects, and other stages also move items.
func (i contentItem) isDecided() bool {
	return i.hasResult && i.status != statusIngested
}

type decision struct {
	judgment
	status       string
	statusReason string
}

func (d decision) isAccepted() bool {
	return d.status == statusFiltered
}

func judge(
	ctx context.Context, pool *pgxpool.Pool, client llm.Client, loaded []profiles.Profile, itemID int64,
) (decision, error) {
	note, err := readArticle(ctx, pool, itemID)
	if err != nil {
		return decision{}, err
	}
	profile, err := profileWithFilter(loaded, note.profile)
	if err != nil {
		return decision{}, err
	}
	covered, err := acceptedTitles(ctx, pool, note.profile, itemID)
	if err != nil {
		return decision{}, err
	}
	answer, err := ask(ctx, client, profile, note, covered)
	if err != nil {
		return decision{}, fmt.Errorf("judge content item %d: %w", itemID, err)
	}
	return decide(answer, profile.Filter.MinScore), nil
}

func profileWithFilter(loaded []profiles.Profile, name string) (profiles.Profile, error) {
	i := slices.IndexFunc(loaded, func(p profiles.Profile) bool { return p.Name == name })
	if i < 0 {
		return profiles.Profile{}, fmt.Errorf("%w %q", ErrUnknownProfile, name)
	}
	if loaded[i].Filter == nil {
		return profiles.Profile{}, fmt.Errorf("profile %q %w", name, ErrNoFilter)
	}
	return loaded[i], nil
}

func ask(
	ctx context.Context, client llm.Client, profile profiles.Profile, note article, covered []string,
) (judgment, error) {
	question, err := newQuestion(profile, note, covered)
	if err != nil {
		return judgment{}, err
	}
	answer, err := client.Ask(ctx, question)
	if err != nil {
		return judgment{}, fmt.Errorf("ask about the article: %w", err)
	}
	return parseJudgment(answer)
}

func decide(judged judgment, minScore int) decision {
	if judged.repeats {
		return decision{judged, statusRejected, reasonRepeatedStory}
	}
	if judged.score < minScore {
		return decision{judged, statusRejected, reasonScoreTooLow}
	}
	return decision{judged, statusFiltered, ""}
}
