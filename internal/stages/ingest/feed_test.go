package ingest_test

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JuantoC/LuGen/internal/core/profiles"
	"github.com/JuantoC/LuGen/internal/stages/ingest"
)

const (
	feedURL = "http://feed.test/news/feed/"
	// downHost is the only host of these tests that refuses connections.
	downHost = "down.test"

	minTextLength = 20
	longBody      = "<p>Long enough to be an article.</p>"
	longText      = "Long enough to be an article."
	shortBody     = "<p>Short.</p>"

	day = 24 * time.Hour
)

var errHostDown = errors.New("host is down")

// refusedConnection has the type that a real dialer gives.
func refusedConnection() error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: errHostDown}
}

func runTime() time.Time {
	return time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
}

func testSource() profiles.Source {
	return profiles.Source{
		Name:                  "Test News",
		FeedURL:               feedURL,
		Credit:                "Test News",
		ExcludedTitlePrefixes: []string{"APOD:"},
		MinTextLength:         minTextLength,
	}
}

// note is one <item>; an empty field leaves its element out.
type note struct {
	link, title, date, body string
	// extra goes as it is after the other elements.
	extra string
}

func noteURL(id string) string {
	return "https://news.test/" + id + "/"
}

// validNote passes every rule at runTime.
func validNote(id string) note {
	return note{link: noteURL(id), title: "News " + id, date: publishedAgo(day), body: longBody}
}

func publishedAgo(age time.Duration) string {
	return runTime().Add(-age).Format(time.RFC1123Z)
}

func (n note) titled(title string) note {
	n.title = title
	return n
}

func (n note) linked(link string) note {
	n.link = link
	return n
}

func (n note) dated(date string) note {
	n.date = date
	return n
}

func (n note) withBody(html string) note {
	n.body = html
	return n
}

func (n note) with(extra string) note {
	n.extra = extra
	return n
}

func (n note) item() string {
	var item strings.Builder
	item.WriteString("<item>")
	for _, element := range []struct{ name, value string }{{"title", n.title}, {"link", n.link}, {"pubDate", n.date}} {
		if element.value != "" {
			fmt.Fprintf(&item, "<%[1]s>%[2]s</%[1]s>", element.name, escaped(element.value))
		}
	}
	if n.body != "" {
		fmt.Fprintf(&item, "<content:encoded><![CDATA[%s]]></content:encoded>", n.body)
	}
	return item.String() + n.extra + "</item>\n"
}

func escaped(text string) string {
	var out strings.Builder
	// A strings.Builder never fails to write.
	_ = xml.EscapeText(&out, []byte(text))
	return out.String()
}

const (
	rssStart = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:content="http://purl.org/rss/1.0/modules/content/"
	xmlns:atom="http://www.w3.org/2005/Atom" xmlns:media="http://search.yahoo.com/mrss/" xmlns:other="urn:other">
<channel><title>Test News</title><link>https://news.test/</link>
`
	rssEnd = "</channel></rss>"
)

func rss(notes ...note) string {
	var items strings.Builder
	for _, n := range notes {
		items.WriteString(n.item())
	}
	return rssStart + items.String() + rssEnd
}

// request is what the source received; attempt counts from 1 the requests of the same page.
type request struct {
	page, attempt int
	query         string
	userAgent     string
	acceptsGzip   bool
}

type answer func(w http.ResponseWriter, r request)

// fakeSource is an HTTP server in memory: the client goes through a real http.Transport, without network.
type fakeSource struct {
	respond  answer
	mu       sync.Mutex
	requests []request
}

func (s *fakeSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.respond(w, s.record(r))
}

func (s *fakeSource) record(r *http.Request) request {
	s.mu.Lock()
	defer s.mu.Unlock()
	page, err := strconv.Atoi(r.URL.Query().Get("paged"))
	if err != nil {
		page = 1
	}
	received := request{
		page:        page,
		attempt:     s.countLocked(page) + 1,
		query:       r.URL.RawQuery,
		userAgent:   r.UserAgent(),
		acceptsGzip: strings.Contains(r.Header.Get("Accept-Encoding"), "gzip"),
	}
	s.requests = append(s.requests, received)
	return received
}

func (s *fakeSource) countLocked(page int) int {
	count := 0
	for _, r := range s.requests {
		if r.page == page {
			count++
		}
	}
	return count
}

// requestsOf tells how many times the source was asked for each page: requestsOf(1, 2) is {1, 3} after two retries.
func (s *fakeSource) requestsOf(pages ...int) []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := make([]int, len(pages))
	for i, page := range pages {
		counts[i] = s.countLocked(page)
	}
	return counts
}

// read runs ingest.Read against the source with a simulated clock, so that no test waits for the retries.
func (s *fakeSource) read(t *testing.T, source profiles.Source, now time.Time) (ingest.Reading, error) {
	t.Helper()
	var reading ingest.Reading
	var err error
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), readLimit)
		defer cancel()
		reading, err = ingest.Read(ctx, s.start(t), source, now)
	})
	return reading, err
}

func (s *fakeSource) start(t *testing.T) *http.Client {
	t.Helper()
	listener := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	server := &http.Server{Handler: s, ReadHeaderTimeout: time.Hour}
	go func() { _ = server.Serve(listener) }()
	transport := &http.Transport{DialContext: listener.dial}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		if err := server.Close(); err != nil {
			t.Errorf("close the fake source: %v", err)
		}
	})
	return &http.Client{Transport: transport}
}

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) dial(ctx context.Context, _, address string) (net.Conn, error) {
	if strings.HasPrefix(address, downHost) {
		return nil, refusedConnection()
	}
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "fake source", Net: "pipe"} }

func body(text string) answer {
	return func(w http.ResponseWriter, _ request) {
		// The client may stop reading a page that is too large.
		_, _ = w.Write([]byte(text))
	}
}

func status(code int) answer {
	return func(w http.ResponseWriter, _ request) { w.WriteHeader(code) }
}

// dropped closes the connection without answering.
func dropped(http.ResponseWriter, request) {
	panic(http.ErrAbortHandler)
}

// cutShort announces the whole text and closes the connection halfway through it.
func cutShort(text string) answer {
	return func(w http.ResponseWriter, _ request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(text)))
		_, _ = w.Write([]byte(text[:len(text)/2]))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
}

// pages answers each page with its text, and 404 after the last one as WordPress does.
func pages(texts ...string) answer {
	return func(w http.ResponseWriter, r request) {
		if r.page > len(texts) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body(texts[r.page-1])(w, r)
	}
}

// failing answers a page with failure during its first attempts, and everything else with rest.
func failing(page, attempts int, failure, rest answer) answer {
	return func(w http.ResponseWriter, r request) {
		if r.page == page && r.attempt <= attempts {
			failure(w, r)
			return
		}
		rest(w, r)
	}
}
