package ingest_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"

	"github.com/JuantoC/LuGen/internal/stages/ingest"
)

type htmlCase struct {
	name, html, text string
}

func htmlCases() []htmlCase {
	return []htmlCase{
		{"paragraphs", "<p>First one.</p>\n<p>Second one.</p>", "First one.\n\nSecond one."},
		{
			"every block element",
			"<h2>Title</h2><div>Lead</div><ul><li>One</li><li>Two</li></ul><blockquote>Quote</blockquote>End",
			"Title\n\nLead\n\nOne\n\nTwo\n\nQuote\n\nEnd",
		},
		{"div", "Before<div>Inside</div>After", "Before\n\nInside\n\nAfter"},
		{
			"every heading", "A<h1>B</h1>C<h2>D</h2>E<h3>F</h3>G<h4>H</h4>I<h5>J</h5>K<h6>L</h6>M",
			strings.Join(strings.Split("ABCDEFGHIJKLM", ""), "\n\n"),
		},
		{"nested and empty blocks", "<div><p></p><div><p>Inner</p></div><p> \n </p></div><p>Outer</p>", "Inner\n\nOuter"},
		{"line break", "<p>First line<br>second line<br/>third line</p>", "First line\n\nsecond line\n\nthird line"},
		{"inline tag inside a word", "<p>The tele<b>scope</b>s of <em>N</em>ASA</p>", "The telescopes of NASA"},
		{"inline tag between words", `<p>Read <a href="https://news.test/">the news</a> today</p>`, "Read the news today"},
		{"spaces in a row", "<p>  Two \n\t words  </p>", "Two words"},
		{"entities", "<p>Q&amp;A: 3 &lt; 5 &#8212; caf&eacute;</p>", "Q&A: 3 < 5 — café"},
		{
			"script and style",
			`<p>Before</p><script>var hidden = "<p>no</p></nav></nav>no";</script><style>p { color: red }</style><p>After</p>`,
			"Before\n\nAfter",
		},
		{
			"menu of the site",
			"Before<button>Explore <b>Hubble</b></button><nav><ol><li>Science</li></ol><nav>News</nav>Team</nav>After",
			"Before\n\nAfter",
		},
		{"end of a menu that never started", "<p>Before</p></nav><p>After</p>", "Before\n\nAfter"},
		{
			"table with a header",
			"<table><tr><th>Mission</th><th>Year</th></tr><tr><td>Launch</td><td>2026</td></tr></table>",
			"Mission\n\nYear\n\nLaunch\n\n2026",
		},
		{"header cell next to text", "<table>Before<th>Mission</th>After</table>", "Before\n\nMission\n\nAfter"},
		{"table rows without cells", "<table>Before<tr>Launch</tr>After</table>", "Before\n\nLaunch\n\nAfter"},
		{"definition term", "<dl>Before<dt>Orbit</dt>After</dl>", "Before\n\nOrbit\n\nAfter"},
		{"definition", "<dl>Before<dd>A path</dd>After</dl>", "Before\n\nA path\n\nAfter"},
		{
			"figure caption", `<figure><a href="https://news.test/">Photo</a><figcaption>A star</figcaption>Credit</figure>`,
			"Photo\n\nA star\n\nCredit",
		},
		{"section", "Before<section>Inside</section>After", "Before\n\nInside\n\nAfter"},
		{"preformatted text", "Before<pre>Inside</pre>After", "Before\n\nInside\n\nAfter"},
		{
			"noscript with a lazy image",
			`<p>Before</p><noscript><img src="https://news.test/a.jpg"></noscript><p>After</p>`,
			"Before\n\nAfter",
		},
		{
			"iframe with markup",
			`<p>Before</p><iframe src="https://news.test/v"><img src="https://news.test/a.jpg"></iframe><p>After</p>`,
			"Before\n\nAfter",
		},
		{"characters of several bytes", "<p>Ñandú, 火星 y 🪐</p>", "Ñandú, 火星 y 🪐"},
	}
}

func TestCA10_MinimumLengthCountsTheCharactersOfTheConvertedText(t *testing.T) {
	for _, tc := range htmlCases() {
		t.Run(tc.name, func(t *testing.T) {
			length := utf8.RuneCountInString(tc.text)

			assertReadWithMinimum(t, tc.html, length, nil)
			assertReadWithMinimum(t, tc.html, length+1, ingest.ErrNoLongArticle)
		})
	}
}

// assertReadWithMinimum reads a feed with a single note, so the error tells whether that note reaches the minimum.
func assertReadWithMinimum(t *testing.T, html string, minimum int, want error) {
	t.Helper()
	source := testSource()
	source.MinTextLength = minimum
	feed := &fakeSource{respond: pages(rss(validNote("only").withBody(html)))}
	if _, err := feed.read(t, source, runTime()); !errors.Is(err, want) {
		t.Errorf("Read() with a minimum of %d for %q error = %v, want %v", minimum, html, err, want)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func neverAnswers(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func refuses(*http.Request) (*http.Response, error) {
	return nil, refusedConnection()
}

// readerFunc is a body whose Read depends on the context of its request, as with a real connection.
type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func answerWith(r *http.Request, content io.Reader) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: io.NopCloser(content), ContentLength: -1, Request: r,
	}
}

func stallsHalfway(r *http.Request) (*http.Response, error) {
	stalled := readerFunc(func([]byte) (int, error) {
		<-r.Context().Done()
		return 0, r.Context().Err()
	})
	return answerWith(r, io.MultiReader(strings.NewReader(rssStart), stalled)), nil
}

// trickles never stops sending: only a deadline for the whole body, and not for each read, ends it.
func trickles(r *http.Request) (*http.Response, error) {
	slow := readerFunc(func(p []byte) (int, error) {
		select {
		case <-r.Context().Done():
			return 0, r.Context().Err()
		case <-time.After(time.Second):
			return copy(p, " "), nil
		}
	})
	return answerWith(r, io.MultiReader(strings.NewReader(rssStart), slow)), nil
}

// timeline is when each request started and when Read returned, from the start of the run.
type timeline struct {
	Requests []time.Duration
	End      time.Duration
}

// readLimit ends, in the time of synctest, a run that never stops retrying.
const readLimit = 10 * time.Minute

// timedRead has to run inside a synctest bubble.
func timedRead(ctx context.Context, transport roundTripper) (timeline, error) {
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	var got timeline
	begin := time.Now()
	client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		got.Requests = append(got.Requests, time.Since(begin))
		return transport(r)
	})}
	_, err := ingest.Read(ctx, client, testSource(), runTime())
	got.End = time.Since(begin)
	return got, err
}

func assertTimeline(t *testing.T, got, want timeline) {
	t.Helper()
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("timeline of Read() mismatch (-want +got):\n%s", diff)
	}
}

func TestCA20_EachAttemptIsCutAt30SecondsAndTheThirdIsTheLast(t *testing.T) {
	for name, transport := range map[string]roundTripper{
		"never answers":                 neverAnswers,
		"leaves the body halfway":       stallsHalfway,
		"sends the body without an end": trickles,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got, err := timedRead(t.Context(), transport)

				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("Read() error = %v, want context.DeadlineExceeded", err)
				}
				assertTimeline(t, got, timeline{
					Requests: []time.Duration{0, 31 * time.Second, 63 * time.Second},
					End:      93 * time.Second,
				})
			})
		})
	}
}

func TestCA20_TheTotalDeadlineEndsTheRunWithoutAnotherRequest(t *testing.T) {
	cases := []struct {
		name      string
		total     time.Duration
		transport roundTripper
		requests  []time.Duration
	}{
		{"during an attempt", 40 * time.Second, neverAnswers, []time.Duration{0, 31 * time.Second}},
		{"during a body", 10 * time.Second, stallsHalfway, []time.Duration{0}},
		{"during the first wait", 500 * time.Millisecond, refuses, []time.Duration{0}},
		{"during the second wait", 2 * time.Second, refuses, []time.Duration{0, time.Second}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tc.total)
				defer cancel()

				got, err := timedRead(ctx, tc.transport)

				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("Read() error = %v, want context.DeadlineExceeded", err)
				}
				assertTimeline(t, got, timeline{Requests: tc.requests, End: tc.total})
			})
		})
	}
}

func TestCA20_CancelingEndsTheRunWithoutAnotherRequest(t *testing.T) {
	for name, transport := range map[string]roundTripper{
		"during an attempt": neverAnswers,
		"during a body":     stallsHalfway,
		"during a wait":     refuses,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				const moment = 700 * time.Millisecond
				time.AfterFunc(moment, cancel)

				got, err := timedRead(ctx, transport)

				if !errors.Is(err, context.Canceled) {
					t.Errorf("Read() error = %v, want context.Canceled", err)
				}
				assertTimeline(t, got, timeline{Requests: []time.Duration{0}, End: moment})
			})
		})
	}
}

func TestCA8_ANoteWithoutATitleDoesNotHideTheOthers(t *testing.T) {
	feed := &fakeSource{respond: pages(rss(validNote("good"), validNote("untitled").titled("")))}

	if _, err := feed.read(t, testSource(), runTime()); err != nil {
		t.Errorf("Read() error = %v, want nil", err)
	}
}
