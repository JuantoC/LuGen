package ingest

import (
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JuantoC/LuGen/internal/core/profiles"
)

const (
	windowLength = 7 * 24 * time.Hour
	maxURLBytes  = 2000

	trackingPrefix = "utm_"

	statusIngested = "ingested"
	statusRejected = "rejected"

	reasonExcludedTitle = "excluded title prefix"
	reasonShortText     = "text too short"
)

// article has an empty url if the feed gave no usable one, and a zero publishedAt if it gave no readable date.
type article struct {
	url, title, body string
	publishedAt      time.Time
}

// outcome is the content item that an article becomes; without a status, the article is ignored.
type outcome struct {
	status, reason string
}

type rules struct {
	windowStart, windowEnd time.Time
	excludedPrefixes       []string
	minTextLength          int
}

func newRules(source profiles.Source, now time.Time) rules {
	return rules{
		windowStart: now.Add(-windowLength), windowEnd: now,
		excludedPrefixes: source.ExcludedTitlePrefixes, minTextLength: source.MinTextLength,
	}
}

func (r rules) decide(a article) outcome {
	isPrefixOfTitle := func(prefix string) bool { return strings.HasPrefix(a.title, prefix) }
	switch {
	case a.publishedAt.Before(r.windowStart) || a.publishedAt.After(r.windowEnd):
		return outcome{}
	case slices.ContainsFunc(r.excludedPrefixes, isPrefixOfTitle):
		return outcome{statusRejected, reasonExcludedTitle}
	case utf8.RuneCountInString(a.body) < r.minTextLength:
		return outcome{statusRejected, reasonShortText}
	}
	return outcome{status: statusIngested}
}

func (r rules) allOld(articles []article) bool {
	return !slices.ContainsFunc(articles, func(a article) bool {
		return a.publishedAt.IsZero() || !a.publishedAt.Before(r.windowStart)
	})
}

// normalizeURL returns the identity of an article, or nothing if the link cannot be one.
func normalizeURL(link string) string {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Hostname() == "" || !slices.Contains([]string{"http", "https"}, u.Scheme) {
		return ""
	}
	isTracking := func(name string) bool { return strings.HasPrefix(name, trackingPrefix) }
	u.RawQuery = strings.Join(parametersWithout(u.RawQuery, isTracking), "&")
	u.ForceQuery = false
	u.Fragment, u.RawFragment = "", ""
	if normalized := u.String(); len(normalized) <= maxURLBytes {
		return normalized
	}
	return ""
}

// parametersWithout keeps the order and the escaping of the rest, which url.Values does not.
func parametersWithout(rawQuery string, unwanted func(name string) bool) []string {
	parameters := strings.FieldsFunc(rawQuery, func(r rune) bool { return r == '&' })
	return slices.DeleteFunc(parameters, func(parameter string) bool {
		name, _, _ := strings.Cut(parameter, "=")
		return unwanted(name)
	})
}
