//go:build e2e

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"text/template"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rogpeppe/go-internal/testscript"
)

const (
	profilesEnv = "LUGEN_TEST_PROFILES"
	hoursPerDay = 24
)

// feedServer serves the templates of the feed directory of a script: page<N>.xml or, without it, every.xml.
// They are read on each request, so a script can change the feed between two runs.
type feedServer struct {
	dir      string
	started  time.Time
	status   atomic.Int64
	requests atomic.Int64
}

func (f *feedServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests.Add(1)
	if status := int(f.status.Load()); status != http.StatusOK {
		w.WriteHeader(status)
		return
	}
	page := r.URL.Query().Get("paged")
	if page == "" {
		page = "1"
	}
	f.servePage(w, page)
}

func (f *feedServer) servePage(w http.ResponseWriter, page string) {
	text, err := f.pageTemplate(page)
	if errors.Is(err, fs.ErrNotExist) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err == nil {
		err = text.Execute(w, map[string]string{"Page": page})
	}
	if err != nil {
		// lugen reports the status, and the script fails on it.
		http.Error(w, err.Error(), http.StatusNotImplemented)
	}
}

func (f *feedServer) pageTemplate(page string) (*template.Template, error) {
	content, err := os.ReadFile(filepath.Join(f.dir, "page"+filepath.Base(page)+".xml"))
	if errors.Is(err, fs.ErrNotExist) {
		content, err = os.ReadFile(filepath.Join(f.dir, "every.xml"))
	}
	if err != nil {
		return nil, fmt.Errorf("read page %s: %w", page, err)
	}
	//nolint:gosec // G708: the templates are the files of the script under testdata.
	return template.New(page).Funcs(template.FuncMap{"daysAgo": f.daysAgo}).Parse(string(content))
}

func (f *feedServer) daysAgo(days int) string {
	return f.started.Add(-time.Duration(days) * hoursPerDay * time.Hour).Format(time.RFC1123Z)
}

func feedOf(ts *testscript.TestScript) *feedServer {
	feed := stateOf(ts).feed
	if feed == nil {
		ts.Fatalf("the script has no feed: servefeed comes first")
	}
	return feed
}

// cmdServeFeed serves $WORK/feed until the script ends and leaves its URL in a variable: servefeed <variable>.
func cmdServeFeed(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: servefeed <variable>")
	}
	feed := &feedServer{dir: ts.MkAbs("feed"), started: time.Now().Truncate(time.Second)}
	feed.status.Store(http.StatusOK)
	server := httptest.NewServer(feed)
	ts.Defer(server.Close)
	stateOf(ts).feed = feed
	ts.Setenv(args[0], server.URL+"/feed/")
}

// cmdFeedStatus makes the feed answer every request with that status: feedstatus <code>.
func cmdFeedStatus(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: feedstatus <code>")
	}
	code, err := strconv.ParseInt(args[0], 10, 64)
	ts.Check(err)
	feedOf(ts).status.Store(code)
}

// cmdFeedRequests asserts how many requests reached the feed since servefeed: feedrequests <n>.
func cmdFeedRequests(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: feedrequests <n>")
	}
	want, err := strconv.ParseInt(args[0], 10, 64)
	ts.Check(err)
	if got := feedOf(ts).requests.Load(); got != want {
		ts.Fatalf("requests to the feed = %d, want %d", got, want)
	}
}

const profileWithSource = `topic: astronomy
language: es
publish:
  network: youtube
source:
  name: Test News
  feed_url: %s
  credit: Test News
  excluded_title_prefixes:
    - "APOD:"
  min_text_length: 20
`

// cmdFeedProfile gives lugentest a profile whose source is that feed, and the sections of the optional file:
// feedprofile <name> <url> [file].
func cmdFeedProfile(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 || len(args) > 3 {
		ts.Fatalf("usage: feedprofile <name> <url> [file]")
	}
	profile := fmt.Sprintf(profileWithSource, args[1])
	for _, file := range args[2:] {
		profile += ts.ReadFile(file)
	}
	dir := ts.Getenv(profilesEnv)
	ts.Check(os.MkdirAll(dir, 0o750))
	ts.Check(os.WriteFile(filepath.Join(dir, args[0]+".yaml"), []byte(profile), 0o600))
}

// cmdDumpItems prints every content item with its article, in the order of their URL. An item without an article
// has no columns after its reason: dumpitems.
func cmdDumpItems(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: dumpitems, after servefeed")
	}
	feed := feedOf(ts)
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		items, err := storedItems(ctx, conn, feed.started)
		for _, item := range items {
			fmt.Fprintln(ts.Stdout(), item.line(feed.started))
		}
		return err
	})
}

func storedItems(ctx context.Context, conn *pgx.Conn, started time.Time) ([]dumpedItem, error) {
	const query = `
SELECT i.status, coalesce(i.status_reason, 'no reason'), a.profile, a.source, a.url, a.title, a.body, a.published_at,
	a.ingested_at BETWEEN $1 AND clock_timestamp()
FROM content_items i LEFT JOIN articles a ON a.content_item_id = i.id
ORDER BY a.url COLLATE "C", a.profile, i.id`
	rows, err := conn.Query(ctx, query, started)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[dumpedItem])
}

type dumpedItem struct {
	Status, Reason                    string
	Profile, Source, URL, Title, Body *string
	PublishedAt                       *time.Time
	IngestedInThisScript              *bool
}

func (d dumpedItem) line(started time.Time) string {
	columns := []string{d.Status, d.Reason}
	if d.URL == nil {
		return strings.Join(columns, " | ")
	}
	columns = append(columns, *d.Profile, *d.Source, *d.URL, strconv.Quote(*d.Title), strconv.Quote(*d.Body))
	columns = append(columns, publishedDaysAgo(*d.PublishedAt, started), ingestedWhen(*d.IngestedInThisScript))
	return strings.Join(columns, " | ")
}

func publishedDaysAgo(published, started time.Time) string {
	age := started.Sub(published)
	if age%(hoursPerDay*time.Hour) != 0 {
		return "published " + age.String() + " ago"
	}
	return fmt.Sprintf("published %d days ago", age/(hoursPerDay*time.Hour))
}

func ingestedWhen(inThisScript bool) string {
	if inThisScript {
		return "ingested now"
	}
	return "ingested at another time"
}

// cmdWaitBlocked waits until the command with that PGAPPNAME is waiting for a lock of any kind: waitblocked <name>.
func cmdWaitBlocked(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: waitblocked <name>")
	}
	withTestDatabase(ts, func(ctx context.Context, conn *pgx.Conn) error {
		return waitForBlockedSession(ctx, conn, args[0])
	})
}

func waitForBlockedSession(ctx context.Context, conn *pgx.Conn, name string) error {
	const query = `
SELECT EXISTS (SELECT FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock')
FROM pg_sleep(0.02)`
	ctx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	for blocked := false; !blocked; {
		if err := conn.QueryRow(ctx, query, name).Scan(&blocked); err != nil {
			return fmt.Errorf("wait for %s to be blocked by a lock: %w", name, err)
		}
	}
	return nil
}
