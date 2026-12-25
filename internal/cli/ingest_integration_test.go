//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/cli"
	"github.com/JuantoC/LuGen/internal/core/config"
	"github.com/JuantoC/LuGen/internal/core/db"
)

const (
	defaultTestDatabaseURL = "postgresql://lugen:lugen@localhost:5432/lugen_test"

	rejectedByTheTest = "write rejected by the test"
)

// emptyTables protects whatever LUGEN_TEST_DATABASE_URL points at: these tests delete every article.
const emptyTables = `
DO $$ BEGIN
	IF current_database() NOT LIKE 'lugen\_test%' THEN
		RAISE EXCEPTION 'refusing to run on %: its name does not start with lugen_test', current_database();
	END IF;
	TRUNCATE articles, content_items;
END $$`

const createRejection = `
CREATE FUNCTION reject_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	RAISE EXCEPTION 'write rejected by the test';
END $$`

func testDatabaseURL() string {
	if u := os.Getenv("LUGEN_TEST_DATABASE_URL"); u != "" {
		return u
	}
	return defaultTestDatabaseURL
}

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
	execSQL(t, pool, emptyTables)
	return pool
}

func execSQL(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql); err != nil {
		t.Fatalf("exec %q error = %v", sql, err)
	}
}

// rejectWrites makes Postgres reject what the trigger watches until the test ends.
func rejectWrites(t *testing.T, pool *pgxpool.Pool, trigger string) {
	t.Helper()
	execSQL(t, pool, createRejection)
	t.Cleanup(func() {
		if _, err := pool.Exec(context.WithoutCancel(t.Context()), "DROP FUNCTION reject_write CASCADE"); err != nil {
			t.Errorf("stop rejecting writes: %v", err)
		}
	})
	execSQL(t, pool, trigger)
}

// newsFeed serves two valid notes in one page.
func newsFeed(t *testing.T) string {
	t.Helper()
	published := time.Now().Add(-24 * time.Hour).Format(time.RFC1123Z)
	var feed strings.Builder
	feed.WriteString(`<rss version="2.0" xmlns:content="http://purl.org/rss/1.0/modules/content/"><channel>`)
	for _, id := range []string{"one", "two"} {
		fmt.Fprintf(&feed, `<item><title>%[1]s</title><link>https://news.test/%[1]s/</link><pubDate>%[2]s</pubDate>
<content:encoded>&lt;p&gt;Long enough to be an article.&lt;/p&gt;</content:encoded></item>`, id, published)
	}
	feed.WriteString("</channel></rss>")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("paged") {
			http.NotFound(w, r)
			return
		}
		if _, err := io.WriteString(w, feed.String()); err != nil {
			t.Errorf("serve the feed: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func runIngest(ctx context.Context, databaseURL, feedURL string) (code int, stdout, stderr string) {
	profile := fmt.Sprintf(`topic: astronomy
language: es
publish:
  network: youtube
source:
  name: Test News
  feed_url: %s
  credit: Test News
  min_text_length: 20
`, feedURL)
	var out, errOut bytes.Buffer
	code = cli.Run(ctx, []string{"ingest", "astro"}, cli.Deps{
		Config:   config.Config{Env: "dev", DatabaseURL: databaseURL},
		Profiles: fstest.MapFS{"astro.yaml": {Data: []byte(profile)}},
		Stdout:   &out,
		Stderr:   &errOut,
	})
	return code, out.String(), errOut.String()
}

func countRows(t *testing.T, pool *pgxpool.Pool) (items, articles int) {
	t.Helper()
	const query = "SELECT (SELECT count(*) FROM content_items), (SELECT count(*) FROM articles)"
	if err := pool.QueryRow(t.Context(), query).Scan(&items, &articles); err != nil {
		t.Fatalf("count the stored rows: %v", err)
	}
	return items, articles
}

func TestCA23_ARejectedWriteLeavesNothingOfTheRun(t *testing.T) {
	for name, trigger := range map[string]string{
		"an item":    "CREATE TRIGGER reject_write BEFORE INSERT ON content_items FOR EACH ROW EXECUTE FUNCTION reject_write()",
		"an article": "CREATE TRIGGER reject_write AFTER INSERT ON articles FOR EACH ROW EXECUTE FUNCTION reject_write()",
		// Deferred: every INSERT succeeds and Postgres rejects only the COMMIT.
		"the commit": `CREATE CONSTRAINT TRIGGER reject_write AFTER INSERT ON articles
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_write()`,
	} {
		t.Run(name, func(t *testing.T) {
			pool := emptyDatabase(t)
			rejectWrites(t, pool, trigger)

			assertRejected(t, newsFeed(t))

			if items, articles := countRows(t, pool); items+articles != 0 {
				t.Errorf("stored items = %d and articles = %d, want none", items, articles)
			}
		})
	}
}

func assertRejected(t *testing.T, feedURL string) {
	t.Helper()
	code, stdout, stderr := runIngest(t.Context(), testDatabaseURL(), feedURL)
	if code != 1 || stdout != "" {
		t.Errorf("lugen ingest exit code = %d and stdout = %q, want 1 and nothing", code, stdout)
	}
	if !strings.HasPrefix(stderr, "ingest error: ") || !strings.Contains(stderr, rejectedByTheTest) {
		t.Errorf("lugen ingest stderr = %q, want an ingest error with %q", stderr, rejectedByTheTest)
	}
}

// databaseProxy goes between lugen and Postgres. From the query that saves on, it takes what lugen sends and nothing
// answers.
type databaseProxy struct {
	postgres string
	frozen   atomic.Bool
	// waiting is closed when lugen waits for the frozen database.
	waiting chan struct{}
}

func startDatabaseProxy(t *testing.T) (proxy *databaseProxy, databaseURL string) {
	t.Helper()
	target, err := url.Parse(testDatabaseURL())
	if err != nil {
		t.Fatalf("parse the URL of the test database: %v", err)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the database proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	proxy = &databaseProxy{waiting: make(chan struct{}), postgres: target.Host}
	go proxy.serve(t.Context(), listener)
	target.Host = listener.Addr().String()
	return proxy, target.String()
}

func (p *databaseProxy) serve(ctx context.Context, listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		server, err := (&net.Dialer{}).DialContext(ctx, "tcp", p.postgres)
		if err != nil {
			_ = client.Close()
			return
		}
		context.AfterFunc(ctx, func() { _, _ = client.Close(), server.Close() })
		go func() { _, _ = io.Copy(client, server) }()
		go func() { _, _ = io.Copy(freezingWriter{p, server}, client) }()
	}
}

type freezingWriter struct {
	proxy  *databaseProxy
	server io.Writer
}

func (w freezingWriter) Write(sent []byte) (int, error) {
	if bytes.Contains(sent, []byte("pg_advisory_xact_lock")) && w.proxy.frozen.CompareAndSwap(false, true) {
		close(w.proxy.waiting)
	}
	if w.proxy.frozen.Load() {
		return len(sent), nil
	}
	return w.server.Write(sent)
}

func TestCA21_ADatabaseThatStopsAnsweringDoesNotDelayTheEnd(t *testing.T) {
	// docker stop kills the process after 10 seconds.
	const limit = 5 * time.Second
	emptyDatabase(t)
	proxy, databaseURL := startDatabaseProxy(t)
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	var interrupted time.Time
	go func() {
		<-proxy.waiting
		interrupted = time.Now()
		interrupt()
	}()

	code, stdout, stderr := runIngest(ctx, databaseURL, newsFeed(t))

	<-ctx.Done()
	if elapsed := time.Since(interrupted); elapsed > limit {
		t.Errorf("lugen ingest took %v to end after the interruption, want less than %v", elapsed, limit)
	}
	if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "ingest error: ") {
		t.Errorf("lugen ingest = %d, stdout %q, stderr %q, want 1 and an ingest error", code, stdout, stderr)
	}
}
