// Package ingest reads the feed of a profile and stores its new articles.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/JuantoC/LuGen/internal/core/profiles"
)

const maxPages = 20

var (
	ErrNotRSS        = errors.New("response is not a complete RSS feed")
	ErrEmptyFeed     = errors.New("feed has no articles")
	ErrPageTooLarge  = errors.New("feed page is larger than 10 MB")
	ErrNoLongArticle = errors.New("no article of the last 7 days reaches the minimum text length")
)

type Reading struct {
	PageLimitReached bool

	ingestedAt   time.Time
	articles     []decidedArticle
	unidentified int
}

type decidedArticle struct {
	article
	outcome outcome
}

type Result struct {
	New, Rejected, Known, Ignored int
}

// Read does not touch the database. now ends the window of 7 days and is the ingestion time of what Save stores.
func Read(ctx context.Context, client *http.Client, source profiles.Source, now time.Time) (Reading, error) {
	feed, err := url.Parse(source.FeedURL)
	if err != nil {
		return Reading{}, errInvalidFeedURL
	}
	r := &reader{
		client: client, feed: feed, rules: newRules(source, now),
		seen: map[string]bool{}, reading: Reading{ingestedAt: now},
	}
	if err := r.readPages(ctx); err != nil {
		return Reading{}, err
	}
	return r.finish()
}

type reader struct {
	client  *http.Client
	feed    *url.URL
	rules   rules
	seen    map[string]bool
	reading Reading
}

func (r *reader) readPages(ctx context.Context) error {
	for number := 1; number <= maxPages; number++ {
		articles, err := r.fetchPage(ctx, number)
		if err != nil {
			return fmt.Errorf("page %d: %w", number, err)
		}
		if isLast := r.addPage(number, articles); isLast {
			return nil
		}
	}
	r.reading.PageLimitReached = true
	return nil
}

// addPage tells whether the pages behind this one have nothing of the window.
func (r *reader) addPage(number int, articles []article) bool {
	hasNewURL := r.add(articles)
	return number > 1 && !hasNewURL || r.rules.allOld(articles)
}

// fetchPage takes a page that does not exist after the first one as a page without articles.
func (r *reader) fetchPage(ctx context.Context, number int) ([]article, error) {
	body, err := fetch(ctx, r.client, pageURL(r.feed, number))
	if number > 1 && errors.Is(err, statusError(http.StatusNotFound)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRSS(body)
}

// add tells whether any URL was not in the pages before.
func (r *reader) add(articles []article) bool {
	seenBefore := len(r.seen)
	for _, a := range articles {
		if !r.seen[a.url] {
			r.addUnseen(a)
		}
	}
	return len(r.seen) > seenBefore
}

func (r *reader) addUnseen(a article) {
	if a.url != "" {
		r.seen[a.url] = true
	}
	if a.url == "" || a.title == "" {
		r.reading.unidentified++
		return
	}
	r.reading.articles = append(r.reading.articles, decidedArticle{a, r.rules.decide(a)})
}

func (r *reader) finish() (Reading, error) {
	if len(r.reading.articles)+r.reading.unidentified == 0 {
		return Reading{}, ErrEmptyFeed
	}
	for _, a := range r.reading.articles {
		if a.outcome.status == statusIngested {
			return r.reading, nil
		}
	}
	return Reading{}, ErrNoLongArticle
}

// Save requires profile.Source, and also returns the ids of the new ingested items, in ascending order. The caller owns
// tx: it commits or rolls back.
func Save(ctx context.Context, tx pgx.Tx, profile profiles.Profile, reading Reading) (Result, []int64, error) {
	if err := lockProfile(ctx, tx, profile.Name); err != nil {
		return Result{}, nil, err
	}
	known, err := knownURLs(ctx, tx, profile.Name, reading.articles)
	if err != nil {
		return Result{}, nil, err
	}
	result, unsaved := reading.withoutKnown(known)
	ingestedIDs, err := insertArticles(ctx, tx, profile, reading.ingestedAt, unsaved)
	if err != nil {
		return Result{}, nil, err
	}
	return result, ingestedIDs, nil
}

// withoutKnown counts every article and returns those to store.
func (r Reading) withoutKnown(known map[string]bool) (Result, []decidedArticle) {
	result := Result{Ignored: r.unidentified}
	var unsaved []decidedArticle
	for _, a := range r.articles {
		switch {
		case known[a.url]:
			result.Known++
		case a.outcome.status == "":
			result.Ignored++
		default:
			result.countStored(a.outcome)
			unsaved = append(unsaved, a)
		}
	}
	return result, unsaved
}

func (r *Result) countStored(o outcome) {
	if o.status == statusRejected {
		r.Rejected++
		return
	}
	r.New++
}
