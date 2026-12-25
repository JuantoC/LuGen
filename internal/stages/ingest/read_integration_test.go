//go:build integration

package ingest_test

import (
	"compress/gzip"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/stages/ingest"
)

const maxPageBytes = 10 * 1024 * 1024

func assertErrorIs(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("ingest error = %v, want %v", err, want)
	}
}

func assertErrorSays(t *testing.T, err error, pattern string) {
	t.Helper()
	if err == nil || !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Errorf("ingest error = %v, want one that matches %q", err, pattern)
	}
}

// assertRequests compares how many times pages 1, 2 and so on were requested.
func assertRequests(t *testing.T, feed *fakeSource, want ...int) {
	t.Helper()
	numbers, total := make([]int, len(want)), 0
	for i := range want {
		numbers[i] = i + 1
		total += want[i]
	}
	if diff := cmp.Diff(want, feed.requestsOf(numbers...)); diff != "" {
		t.Errorf("requests per page mismatch (-want +got):\n%s", diff)
	}
	if got := len(feed.requests); got != total {
		t.Errorf("requests = %d, want %d", got, total)
	}
}

// failedRun runs a feed that has to fail and asserts that it stored nothing.
func failedRun(t *testing.T, respond answer) (*fakeSource, error) {
	t.Helper()
	pool := emptyDatabase(t)
	feed := &fakeSource{respond: respond}
	_, err := run(t, pool, testProfile("astro"), feed, runTime())
	if err == nil {
		t.Errorf("ingest error = nil, want one")
	}
	assertNothingStored(t, pool)
	return feed, err
}

func TestCA11_NewNotesBehindAPageOfKnownOnesAreStored(t *testing.T) {
	pool := emptyDatabase(t)
	known := rss(validNote("known-1"), validNote("known-2"))
	mustIngest(t, pool, ingest.Result{New: 2}, known)
	profile := testProfile("astro")
	profile.Source.FeedURL = feedURL + "?lang=es&cat=a%20b"
	feed := &fakeSource{respond: pages(known, rss(validNote("new-1")), rss(validNote("new-2")))}

	got, err := run(t, pool, profile, feed, runTime())
	if err != nil {
		t.Fatalf("ingest error = %v, want nil", err)
	}

	if diff := cmp.Diff(ingest.Result{New: 2, Known: 2}, got); diff != "" {
		t.Errorf("Save() result mismatch (-want +got):\n%s", diff)
	}
	assertOutcomes(t, pool,
		ingested(noteURL("known-1")), ingested(noteURL("known-2")), ingested(noteURL("new-1")), ingested(noteURL("new-2")),
	)
	assertPageQueries(t, feed, 4)
}

// assertPageQueries expects the feed URL as it is and then the same parameters plus paged, in any order.
func assertPageQueries(t *testing.T, feed *fakeSource, count int) {
	t.Helper()
	if len(feed.requests) != count {
		t.Fatalf("requests = %+v, want %d", feed.requests, count)
	}
	if got, want := feed.requests[0].query, "lang=es&cat=a%20b"; got != want {
		t.Errorf("query of the first page = %q, want %q", got, want)
	}
	for i, r := range feed.requests[1:] {
		want := url.Values{"lang": {"es"}, "cat": {"a b"}, "paged": {strconv.Itoa(i + 2)}}
		if diff := cmp.Diff(want, parameters(t, r)); diff != "" {
			t.Errorf("parameters of request %d mismatch (-want +got):\n%s", i+2, diff)
		}
	}
}

func parameters(t *testing.T, r request) url.Values {
	t.Helper()
	values, err := url.ParseQuery(r.query)
	if err != nil {
		t.Fatalf("query %q of page %d: %v", r.query, r.page, err)
	}
	return values
}

func TestCA12_ReadingStopsWithoutAnError(t *testing.T) {
	first := rss(validNote("first"))
	old := rss(validNote("old-1").dated(publishedAgo(8*day)), validNote("old-2").dated(publishedAgo(9*day)))
	cases := []struct {
		name     string
		respond  answer
		result   ingest.Result
		requests []int
	}{
		{"a later page is not found", pages(first), ingest.Result{New: 1}, []int{1, 1}},
		{"a later page repeats what was read", body(first), ingest.Result{New: 1}, []int{1, 1, 0}},
		{"a later page has no notes", pages(first, rss(), rss(validNote("behind"))), ingest.Result{New: 1}, []int{1, 1, 0}},
		{
			"a whole page is older than 7 days", pages(first, old, rss(validNote("behind"))),
			ingest.Result{New: 1, Ignored: 2},
			[]int{1, 1, 0},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyDatabase(t)
			feed := &fakeSource{respond: tc.respond}

			mustRun(t, pool, feed, runTime(), tc.result)

			assertOutcomes(t, pool, ingested(noteURL("first")))
			assertRequests(t, feed, tc.requests...)
		})
	}
}

func TestCA12_AnOldNoteAloneDoesNotStopTheReading(t *testing.T) {
	old := validNote("old").dated(publishedAgo(30 * day))
	for name, other := range map[string]note{
		"next to a recent one":   validNote("recent").withBody(shortBody),
		"next to an undated one": validNote("undated").dated(""),
	} {
		t.Run(name, func(t *testing.T) {
			pool := emptyDatabase(t)
			feed := &fakeSource{respond: pages(rss(old, other), rss(validNote("behind")))}

			if _, err := run(t, pool, testProfile("astro"), feed, runTime()); err != nil {
				t.Fatalf("ingest error = %v, want nil", err)
			}

			assertStoredURL(t, pool, noteURL("behind"))
		})
	}
}

func assertStoredURL(t *testing.T, pool *pgxpool.Pool, want string) {
	t.Helper()
	items := storedItems(t, pool)
	if !slices.ContainsFunc(items, func(item stored) bool { return item.URL == want }) {
		t.Errorf("stored items = %+v, want one with URL %s", items, want)
	}
}

func transientFailures() map[string]answer {
	return map[string]answer{
		"a server error":         status(http.StatusInternalServerError),
		"a closed connection":    dropped,
		"a response cut in half": cutShort(rss(validNote("cut"))),
	}
}

func TestCA17_APageThatRecoversLeavesNoTrace(t *testing.T) {
	healthy := pages(rss(validNote("one")), rss(validNote("two")))
	for name, failure := range transientFailures() {
		for _, tc := range []struct{ page, failures int }{{1, 1}, {1, 2}, {2, 1}, {2, 2}} {
			t.Run(fmt.Sprintf("%s, page %d, %d times", name, tc.page, tc.failures), func(t *testing.T) {
				pool := emptyDatabase(t)
				feed := &fakeSource{respond: failing(tc.page, tc.failures, failure, healthy)}

				mustRun(t, pool, feed, runTime(), ingest.Result{New: 2})

				assertOutcomes(t, pool, ingested(noteURL("one")), ingested(noteURL("two")))
			})
		}
	}
}

func TestCA17_ThreeFailedAttemptsEndTheRun(t *testing.T) {
	healthy := pages(rss(validNote("one")), rss(validNote("two")))
	const everyAttempt = 100
	for name, failure := range transientFailures() {
		t.Run(name, func(t *testing.T) {
			feed, _ := failedRun(t, failing(1, everyAttempt, failure, healthy))
			assertRequests(t, feed, 3)

			feed, _ = failedRun(t, failing(2, everyAttempt, failure, healthy))
			assertRequests(t, feed, 1, 3)
		})
	}
}

func TestCA17_TheErrorSaysTheStatus(t *testing.T) {
	_, err := failedRun(t, status(http.StatusServiceUnavailable))

	assertErrorSays(t, err, "503")
}

func TestCA18_AnUnreadablePageEndsTheRunWithoutARetry(t *testing.T) {
	whole := rss(validNote("cut"))
	for name, text := range map[string]string{
		"cut inside a note":      whole[:strings.Index(whole, "</item>")],
		"cut after a note":       strings.TrimSuffix(whole, rssEnd),
		"cut before closing rss": strings.TrimSuffix(whole, "</rss>"),
		"a web page":             "<!DOCTYPE html><html><head><title>Down</title></head><body><p>Sorry</p></body></html>",
		"another XML":            `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom"><title>Atom</title></feed>`,
		"plain text":             "temporarily unavailable",
		"nothing":                "",
	} {
		t.Run(name, func(t *testing.T) {
			feed, err := failedRun(t, body(text))
			assertErrorIs(t, err, ingest.ErrNotRSS)
			assertRequests(t, feed, 1)

			feed, err = failedRun(t, pages(rss(validNote("one")), text))
			assertErrorIs(t, err, ingest.ErrNotRSS)
			assertRequests(t, feed, 1, 1)
		})
	}
}

func TestCA18_AClientErrorEndsTheRunWithoutARetry(t *testing.T) {
	first := rss(validNote("one"))
	cases := []struct {
		name     string
		respond  answer
		status   string
		requests []int
	}{
		{"first page not found", status(http.StatusNotFound), "404", []int{1}},
		{"first page forbidden", status(http.StatusForbidden), "403", []int{1}},
		{"later page forbidden", failing(2, 1, status(http.StatusForbidden), pages(first, first)), "403", []int{1, 1}},
		{"later page gone", failing(2, 1, status(http.StatusGone), pages(first, first)), "410", []int{1, 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feed, err := failedRun(t, tc.respond)

			assertErrorSays(t, err, tc.status)
			assertRequests(t, feed, tc.requests...)
		})
	}
}

// padded makes a complete RSS of exactly that many bytes, with the padding before or after its end.
func padded(size int, afterTheEnd bool, notes ...note) string {
	text := rss(notes...)
	padding := strings.Repeat(" ", size-len(text))
	if afterTheEnd {
		return text + padding
	}
	return strings.TrimSuffix(text, rssEnd) + padding + rssEnd
}

func gzipped(text string) answer {
	return func(w http.ResponseWriter, r request) {
		if !r.acceptsGzip {
			body(text)(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		compressor := gzip.NewWriter(w)
		// The client may stop reading a page that is too large.
		_, _ = compressor.Write([]byte(text))
		_ = compressor.Close()
	}
}

func TestCA19_APageOver10MBEndsTheRun(t *testing.T) {
	note := validNote("huge")
	for name, respond := range map[string]answer{
		"one byte over":             body(padded(maxPageBytes+1, false, note)),
		"one byte over, compressed": gzipped(padded(maxPageBytes+1, false, note)),
		"over after the end of rss": body(padded(maxPageBytes+1, true, note)),
	} {
		t.Run(name, func(t *testing.T) {
			feed, err := failedRun(t, respond)
			assertErrorIs(t, err, ingest.ErrPageTooLarge)
			assertRequests(t, feed, 1)

			feed, err = failedRun(t, failing(2, 1, respond, pages(rss(validNote("one")))))
			assertErrorIs(t, err, ingest.ErrPageTooLarge)
			assertRequests(t, feed, 1, 1)
		})
	}
}

func TestCA19_APageOfExactly10MBIsStored(t *testing.T) {
	page := padded(maxPageBytes, false, validNote("huge"))
	for name, respond := range map[string]answer{"plain": body(page), "compressed": gzipped(page)} {
		t.Run(name, func(t *testing.T) {
			pool := emptyDatabase(t)

			mustRun(t, pool, &fakeSource{respond: respond}, runTime(), ingest.Result{New: 1})

			assertOutcomes(t, pool, ingested(noteURL("huge")))
		})
	}
}

// assertNoSecrets checks the three parts of a URL that an error must not show.
func assertNoSecrets(t *testing.T, err error) {
	t.Helper()
	for _, secret := range []string{"s3cr3tuser", "s3cr3tpass", "s3cr3ttoken", "apikey"} {
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("ingest error = %v, want one without %q", err, secret)
		}
	}
}

func TestCA27_AFailedRequestDoesNotShowTheSecretsOfTheURL(t *testing.T) {
	const secretURL = "http://s3cr3tuser:s3cr3tpass@feed.test/feed/?apikey=s3cr3ttoken"
	first := pages(rss(validNote("one")))
	cases := []struct {
		name, url string
		respond   answer
		cause     string
	}{
		{"unreachable", strings.Replace(secretURL, "feed.test", downHost, 1), first, errHostDown.Error()},
		{"client error", secretURL, status(http.StatusForbidden), "403"},
		{"server error", secretURL, status(http.StatusBadGateway), "502"},
		{"too many requests", secretURL, status(http.StatusTooManyRequests), "429"},
		{"client error on a later page", secretURL, failing(2, 1, status(http.StatusForbidden), first), "403"},
		{"closed connection", secretURL, dropped, "EOF"},
		{"not RSS", secretURL, body("no"), regexp.QuoteMeta(ingest.ErrNotRSS.Error())},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := testSource()
			source.FeedURL = tc.url

			_, err := (&fakeSource{respond: tc.respond}).read(t, source, runTime())

			assertErrorSays(t, err, tc.cause)
			assertNoSecrets(t, err)
		})
	}
}

func TestCA29_EveryRequestCarriesTheGenericUserAgent(t *testing.T) {
	healthy := pages(rss(validNote("one")), rss(validNote("two")))
	feed := &fakeSource{respond: failing(2, 1, status(http.StatusBadGateway), healthy)}

	if _, err := feed.read(t, testSource(), runTime()); err != nil {
		t.Errorf("Read() error = %v, want nil", err)
	}

	// Page 2 twice, because of its retry, and a page 3 that does not exist.
	assertRequests(t, feed, 1, 2, 1)
	for _, r := range feed.requests {
		if r.userAgent != "LuGen" {
			t.Errorf("User-Agent of page %d, attempt %d = %q, want \"LuGen\"", r.page, r.attempt, r.userAgent)
		}
	}
}

func TestCA32_TooManyRequestsEndsTheRunAtOnce(t *testing.T) {
	first := pages(rss(validNote("one")), rss(validNote("two")))
	for name, retryAfter := range map[string]string{"without Retry-After": "", "with Retry-After": "1"} {
		t.Run(name, func(t *testing.T) {
			limited := func(w http.ResponseWriter, _ request) {
				if retryAfter != "" {
					w.Header().Set("Retry-After", retryAfter)
				}
				w.WriteHeader(http.StatusTooManyRequests)
			}

			feed, err := failedRun(t, failing(1, 1, limited, first))
			assertErrorSays(t, err, "429")
			assertRequests(t, feed, 1)

			feed, err = failedRun(t, failing(2, 1, limited, first))
			assertErrorSays(t, err, "429")
			assertRequests(t, feed, 1, 1)
		})
	}
}

func TestCA34_AReusedConnectionThatClosesCountsAsAnAttempt(t *testing.T) {
	const everyAttempt = 100
	feed, _ := failedRun(t, failing(2, everyAttempt, dropped, pages(rss(validNote("one")))))

	assertRequests(t, feed, 1, 3)
}

// answersRaw writes the bytes as they are: http.ResponseWriter would clean the header.
func answersRaw(t *testing.T, response string) answer {
	t.Helper()
	return func(w http.ResponseWriter, _ request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("take the connection of the fake source: %v", err)
			return
		}
		// The client may stop reading at the malformed line.
		_, _ = conn.Write([]byte(response))
		_ = conn.Close()
	}
}

func TestCA35_AFailedRedirectDoesNotShowTheSecretsOfItsTarget(t *testing.T) {
	const target = "s3cr3tuser:s3cr3tpass@" + downHost + "/feed?apikey=s3cr3ttoken"
	const malformed = "(?i)malformed|invalid|location|redirect"
	for _, tc := range []struct{ name, header, cause string }{
		{"the target is unreachable", "Location: http://" + target, errHostDown.Error()},
		{"the location is malformed", "Location: http://[::1/" + target, malformed},
		{"the location has a control byte", "Location: http://" + target + "\x01", malformed},
		{"the header starts with a space", " Location: http://" + target, malformed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redirect := answersRaw(t, "HTTP/1.1 302 Found\r\n"+tc.header+"\r\nContent-Length: 0\r\n\r\n")

			_, err := failedRun(t, redirect)

			assertErrorSays(t, err, tc.cause)
			assertNoSecrets(t, err)
		})
	}
}

func TestCA27_AnInvalidResponseDoesNotShowWhatItSays(t *testing.T) {
	const invalid = "invalid HTTP or TLS response"
	for name, response := range map[string]string{
		"it repeats the request":     "GET /feed/?apikey=s3cr3ttoken HTTP/1.1\r\n\r\n",
		"it has no status line":      "<rss><title>s3cr3ttoken</title></rss>\r\n\r\n",
		"its length is not a number": "HTTP/1.1 200 OK\r\nContent-Length: s3cr3ttoken\r\n\r\n",
		"its trailer is malformed":   "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nok\r\n0\r\ns3cr3ttoken\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := failedRun(t, answersRaw(t, response))

			assertErrorSays(t, err, invalid)
			assertNoSecrets(t, err)
		})
	}
}
