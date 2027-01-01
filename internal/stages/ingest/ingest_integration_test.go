//go:build integration

package ingest_test

import (
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/db"
	"github.com/JuantoC/LuGen/internal/core/profiles"
	"github.com/JuantoC/LuGen/internal/stages/ingest"
)

const (
	defaultTestDatabaseURL = "postgresql://lugen:lugen@localhost:5432/lugen_test"

	reasonExcluded = "excluded title prefix"
	reasonShort    = "text too short"

	maxURLLength = 2000
)

// emptyTables protects whatever LUGEN_TEST_DATABASE_URL points at: these tests delete every article.
const emptyTables = `
DO $$ BEGIN
	IF current_database() NOT LIKE 'lugen\_test%' THEN
		RAISE EXCEPTION 'refusing to run on %: its name does not start with lugen_test', current_database();
	END IF;
	TRUNCATE articles, content_items CASCADE;
END $$`

func testDatabaseURL() string {
	if u := os.Getenv("LUGEN_TEST_DATABASE_URL"); u != "" {
		return u
	}
	return defaultTestDatabaseURL
}

// emptyDatabase connects to lugen_test with every migration applied and no items or articles.
func emptyDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := db.Connect(t.Context(), testDatabaseURL())
	if err != nil {
		t.Fatalf("Connect(test database) error = %v", err)
	}
	t.Cleanup(pool.Close)
	if err := db.Check(t.Context(), pool); err != nil {
		t.Fatalf("Check(test database) error = %v, want nil: is lugen_test up?", err)
	}
	if err := db.Migrate(t.Context(), pool, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("Migrate(test database) error = %v", err)
	}
	if _, err := pool.Exec(t.Context(), emptyTables); err != nil {
		t.Fatal(err)
	}
	return pool
}

func testProfile(name string) profiles.Profile {
	source := testSource()
	return profiles.Profile{Name: name, Topic: "astronomy", Language: "es", Source: &source}
}

// run is a whole ingestion: it reads the source and saves in a transaction that commits only without an error.
func run(t *testing.T, pool *pgxpool.Pool, p profiles.Profile, feed *fakeSource, now time.Time) (ingest.Result, error) {
	t.Helper()
	reading, err := feed.read(t, *p.Source, now)
	if err != nil {
		return ingest.Result{}, err
	}
	var result ingest.Result
	err = pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		result, _, err = ingest.Save(t.Context(), tx, p, reading)
		return err
	})
	return result, err
}

// mustIngest runs profile astro at runTime over those pages and asserts what it counted.
func mustIngest(t *testing.T, pool *pgxpool.Pool, want ingest.Result, texts ...string) {
	t.Helper()
	mustRun(t, pool, &fakeSource{respond: pages(texts...)}, runTime(), want)
}

func mustRun(t *testing.T, pool *pgxpool.Pool, feed *fakeSource, now time.Time, want ingest.Result) {
	t.Helper()
	got, err := run(t, pool, testProfile("astro"), feed, now)
	if err != nil {
		t.Fatalf("ingest error = %v, want nil", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Save() result mismatch (-want +got):\n%s", diff)
	}
}

type stored struct {
	Status, Reason, Profile, Source, URL, Title, Body string
	PublishedAt, IngestedAt                           time.Time
}

// storedItems includes the items without an article, with "none" as their profile.
func storedItems(t *testing.T, pool *pgxpool.Pool) []stored {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT i.status, coalesce(i.status_reason, 'none'), coalesce(a.profile, 'none'), coalesce(a.source, ''),
			coalesce(a.url, ''), coalesce(a.title, ''), coalesce(a.body, ''),
			coalesce(a.published_at, 'epoch'), coalesce(a.ingested_at, 'epoch')
		FROM content_items i LEFT JOIN articles a ON a.content_item_id = i.id
		ORDER BY a.url COLLATE "C", a.profile, i.id`)
	if err != nil {
		t.Fatalf("query the stored items: %v", err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[stored])
	if err != nil {
		t.Fatalf("read the stored items: %v", err)
	}
	return items
}

func ingested(url string) string { return url + " ingested none" }

func rejected(url, reason string) string { return url + " rejected " + reason }

// assertOutcomes compares every stored item, in any order, with lines of ingested and rejected.
func assertOutcomes(t *testing.T, pool *pgxpool.Pool, want ...string) {
	t.Helper()
	got := []string{}
	for _, item := range storedItems(t, pool) {
		got = append(got, strings.Join([]string{item.URL, item.Status, item.Reason}, " "))
	}
	slices.Sort(got)
	slices.Sort(want)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("stored items mismatch (-want +got):\n%s", diff)
	}
}

func assertNothingStored(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if items := storedItems(t, pool); len(items) != 0 {
		t.Errorf("stored items = %+v, want none", items)
	}
}

func TestCA3_EachDiscardIsStoredWithItsReason(t *testing.T) {
	pool := emptyDatabase(t)
	summaryOnly := validNote("summary").withBody("").with("<description>A summary that is long enough.</description>")

	mustIngest(t, pool, ingest.Result{New: 3, Rejected: 3}, rss(
		validNote("good"),
		validNote("excluded").titled("APOD: a nebula"),
		validNote("lowercase").titled("apod: a nebula"),
		validNote("middle").titled("Today in APOD: a nebula"),
		validNote("short").withBody(shortBody),
		summaryOnly,
	))

	assertOutcomes(t, pool,
		ingested(noteURL("good")),
		ingested(noteURL("lowercase")),
		ingested(noteURL("middle")),
		rejected(noteURL("excluded"), reasonExcluded),
		rejected(noteURL("short"), reasonShort),
		rejected(noteURL("summary"), reasonShort),
	)
}

func TestCA4_OnlyTheFirstRuleThatMatchesCounts(t *testing.T) {
	pool := emptyDatabase(t)
	old := publishedAgo(8 * day)
	mustIngest(t, pool, ingest.Result{New: 4}, rss(
		validNote("known-old"), validNote("known-undated"), validNote("known-excluded"), validNote("known-short"),
	))

	mustIngest(t, pool, ingest.Result{New: 1, Rejected: 1, Known: 4, Ignored: 2}, rss(
		validNote("known-old").dated(old),
		validNote("known-undated").dated(""),
		validNote("known-excluded").titled("APOD: a nebula"),
		validNote("known-short").withBody(shortBody),
		validNote("old-excluded").dated(old).titled("APOD: a nebula"),
		validNote("old-short").dated(old).withBody(shortBody),
		validNote("excluded-short").titled("APOD: a nebula").withBody(shortBody),
		validNote("good"),
	))

	assertOutcomes(t, pool,
		ingested(noteURL("known-old")),
		ingested(noteURL("known-undated")),
		ingested(noteURL("known-excluded")),
		ingested(noteURL("known-short")),
		rejected(noteURL("excluded-short"), reasonExcluded),
		ingested(noteURL("good")),
	)
}

func TestCA5_OnlyTheLast7DaysAreStored(t *testing.T) {
	pool := emptyDatabase(t)

	mustIngest(t, pool, ingest.Result{New: 2, Ignored: 3}, rss(
		validNote("exactly-7-days").dated(publishedAgo(7*day)),
		validNote("one-second-more").dated(publishedAgo(7*day+time.Second)),
		validNote("undated").dated(""),
		validNote("unreadable").dated("last Tuesday"),
		validNote("now").dated(publishedAgo(0)),
	))

	assertOutcomes(t, pool, ingested(noteURL("exactly-7-days")), ingested(noteURL("now")))
}

func TestCA5_ADateWithAZoneNameThatIsNotUTCIsUnreadable(t *testing.T) {
	pool := emptyDatabase(t)
	utc := strings.TrimSuffix(publishedAgo(day), "+0000")

	mustIngest(t, pool, ingest.Result{New: 4, Ignored: 3}, rss(
		validNote("gmt").dated(utc+"GMT"), validNote("ut").dated(utc+"UT"), validNote("offset").dated(utc+"-0500"),
		validNote("est").dated(utc+"EST"), validNote("pdt").dated(utc+"PDT"),
		validNote("commented-offset").dated(utc+"-0500 (Eastern Standard Time)"),
		validNote("commented-est").dated(utc+"EST (EST)"),
	))

	assertOutcomes(t, pool, ingested(noteURL("gmt")), ingested(noteURL("ut")), ingested(noteURL("offset")),
		ingested(noteURL("commented-offset")))
}

func TestCA6_AFutureNoteWaitsForItsDate(t *testing.T) {
	pool := emptyDatabase(t)
	feed := pages(
		rss(validNote("future").dated(publishedAgo(-time.Second)), validNote("old").dated(publishedAgo(8*day))),
		rss(validNote("good")),
	)

	mustRun(t, pool, &fakeSource{respond: feed}, runTime(), ingest.Result{New: 1, Ignored: 2})
	assertOutcomes(t, pool, ingested(noteURL("good")))

	mustRun(t, pool, &fakeSource{respond: feed}, runTime().Add(time.Second), ingest.Result{New: 1, Known: 1, Ignored: 1})
	assertOutcomes(t, pool, ingested(noteURL("good")), ingested(noteURL("future")))
}

func TestCA6_AFutureNoteDoesNotProveTheFormat(t *testing.T) {
	pool := emptyDatabase(t)
	feed := &fakeSource{respond: pages(rss(
		validNote("future").dated(publishedAgo(-day)), validNote("short").withBody(shortBody),
	))}

	_, err := run(t, pool, testProfile("astro"), feed, runTime())

	assertErrorIs(t, err, ingest.ErrNoLongArticle)
	assertNothingStored(t, pool)
}

func TestCA7_TrackingParametersAndFragmentAreNotPartOfTheURL(t *testing.T) {
	pool := emptyDatabase(t)
	first := rss(
		validNote("first").linked(" https://news.test/a/?utm_source=rss&utm_medium=feed#top "),
		validNote("repeated").linked("https://news.test/a/"),
		validNote("123").linked("https://news.test/?p=123&utm_campaign=x"),
		validNote("124").linked("https://news.test/?p=124"),
		validNote("order").linked("https://news.test/?z=1&utm_source=rss&a=%7ex&flag&b=c+d#end"),
	)
	want := []string{
		ingested("https://news.test/a/"),
		ingested("https://news.test/?p=123"),
		ingested("https://news.test/?p=124"),
		ingested("https://news.test/?z=1&a=%7ex&flag&b=c+d"),
	}

	mustIngest(t, pool, ingest.Result{New: 4}, first)
	assertOutcomes(t, pool, want...)

	mustIngest(t, pool, ingest.Result{Known: 2}, rss(
		validNote("later").linked("https://news.test/a/?utm_source=mail#comments"),
		validNote("later-123").linked("https://news.test/?utm_source=mail&p=123"),
	))
	assertOutcomes(t, pool, want...)
}

func TestCA8_ANoteWithoutIdentityIsIgnoredAndTheRestIsStored(t *testing.T) {
	pool := emptyDatabase(t)
	base := noteURL("long")
	longest := base + strings.Repeat("x", maxURLLength-len(base))

	mustIngest(t, pool, ingest.Result{New: 3, Ignored: 9}, rss(
		validNote("no-link").linked(""),
		validNote("relative").linked("/news/a/"),
		validNote("other-scheme").linked("ftp://news.test/a/"),
		validNote("mail").linked("mailto:news@news.test"),
		validNote("no-host").linked("https:///news/a/"),
		validNote("malformed").linked("http://[::1/news/a/"),
		validNote("no-title").titled(""),
		validNote("blank-title").titled(" \n "),
		validNote("too-long").linked(longest+"y"),
		validNote("longest").linked(longest),
		validNote("long-only-with-tracking").linked("https://news.test/tracked/?utm_source="+longest),
		validNote("good"),
	))

	assertOutcomes(t, pool,
		ingested(longest), ingested("https://news.test/tracked/"), ingested(noteURL("good")),
	)
}

func TestCA9_TheFirstVersionOfANoteStays(t *testing.T) {
	pool := emptyDatabase(t)
	mustIngest(t, pool, ingest.Result{New: 1, Rejected: 1}, rss(
		validNote("good"), validNote("short").withBody(shortBody),
	))
	if _, err := pool.Exec(t.Context(), "UPDATE content_items SET status = 'filtered' WHERE status = 'ingested'"); err != nil {
		t.Fatalf("move the item to the next stage: %v", err)
	}
	want := storedItems(t, pool)

	corrected := "<p>The corrected text, which is longer than before.</p>"
	mustRun(t, pool, &fakeSource{respond: pages(rss(
		validNote("good").titled("Corrected").withBody(corrected).dated(publishedAgo(time.Hour)),
		validNote("short").titled("Corrected").withBody(corrected).dated(publishedAgo(time.Hour)),
	))}, runTime().Add(time.Hour), ingest.Result{Known: 2})

	if diff := cmp.Diff(want, storedItems(t, pool)); diff != "" {
		t.Errorf("stored items changed (-before +after):\n%s", diff)
	}
}

func TestCA10_TheStoredTextHasNoMarkup(t *testing.T) {
	pool := emptyDatabase(t)
	notes, want := []note{}, map[string]string{}
	for _, tc := range htmlCases() {
		id := strings.ReplaceAll(tc.name, " ", "-")
		notes = append(notes, validNote(id).withBody(tc.html))
		want[noteURL(id)] = tc.text
	}
	// Some of the texts are shorter than the minimum, and they are stored all the same.
	notes = append(notes, validNote("long"))
	want[noteURL("long")] = longText

	if _, err := run(t, pool, testProfile("astro"), &fakeSource{respond: pages(rss(notes...))}, runTime()); err != nil {
		t.Fatalf("ingest error = %v, want nil", err)
	}

	got := map[string]string{}
	for _, item := range storedItems(t, pool) {
		got[item.URL] = item.Body
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("stored texts mismatch (-want +got):\n%s", diff)
	}
}

func TestCA16_AShortNoteIsNormalIfAKnownOneReachesTheMinimum(t *testing.T) {
	pool := emptyDatabase(t)
	mustIngest(t, pool, ingest.Result{New: 1}, rss(validNote("known")))

	mustIngest(t, pool, ingest.Result{Rejected: 1, Known: 1}, rss(
		validNote("short").withBody(shortBody), validNote("known"),
	))

	assertOutcomes(t, pool, ingested(noteURL("known")), rejected(noteURL("short"), reasonShort))
}

func TestCA24_EachProfileStoresTheSameNote(t *testing.T) {
	pool := emptyDatabase(t)
	feed := pages(rss(validNote("shared")))
	for _, name := range []string{"astro", "astro-en"} {
		got, err := run(t, pool, testProfile(name), &fakeSource{respond: feed}, runTime())
		if err != nil {
			t.Fatalf("ingest %s error = %v, want nil", name, err)
		}
		if diff := cmp.Diff(ingest.Result{New: 1}, got); diff != "" {
			t.Errorf("Save(%s) result mismatch (-want +got):\n%s", name, diff)
		}
	}

	shared := stored{
		Status: "ingested", Reason: "none", Source: "Test News", URL: noteURL("shared"), Title: "News shared",
		Body: longText, PublishedAt: runTime().Add(-day), IngestedAt: runTime(),
	}
	spanish, english := shared, shared
	spanish.Profile, english.Profile = "astro", "astro-en"
	assertStored(t, pool, spanish, english)
}

func assertStored(t *testing.T, pool *pgxpool.Pool, want ...stored) {
	t.Helper()
	if diff := cmp.Diff(want, storedItems(t, pool)); diff != "" {
		t.Errorf("stored items mismatch (-want +got):\n%s", diff)
	}
}

func TestCA33_ElementsOfOtherNamespacesDoNotReplaceTheOnesOfRSS(t *testing.T) {
	pool := emptyDatabase(t)
	foreign := `<atom:link href="https://other.test/" rel="self"/><media:title>Other title</media:title>` +
		"<other:pubDate>" + publishedAgo(30*day) + "</other:pubDate>"

	mustIngest(t, pool, ingest.Result{New: 1}, rss(validNote("own").with(foreign)))

	assertStored(t, pool, stored{
		Status: "ingested", Reason: "none", Profile: "astro", Source: "Test News", URL: noteURL("own"),
		Title: "News own", Body: longText, PublishedAt: runTime().Add(-day), IngestedAt: runTime(),
	})
}

func TestCA36_ADeeplyNestedNoteDoesNotStopTheOthers(t *testing.T) {
	pool := emptyDatabase(t)
	feed := &fakeSource{respond: pages(rss(
		validNote("before"),
		validNote("nested").withBody(strings.Repeat("<div>", 600)+longText),
		validNote("after"),
	))}

	if _, err := run(t, pool, testProfile("astro"), feed, runTime()); err != nil {
		t.Fatalf("ingest error = %v, want nil", err)
	}

	// The card does not decide what happens to the nested one.
	others := []string{}
	for _, item := range storedItems(t, pool) {
		if item.URL != noteURL("nested") {
			others = append(others, strings.Join([]string{item.URL, item.Status, item.Reason}, " "))
		}
	}
	if diff := cmp.Diff([]string{ingested(noteURL("after")), ingested(noteURL("before"))}, others); diff != "" {
		t.Errorf("the other notes mismatch (-want +got):\n%s", diff)
	}
}
