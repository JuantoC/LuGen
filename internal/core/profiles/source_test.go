package profiles_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/JuantoC/LuGen/internal/core/profiles"
)

const (
	// absent, as the value of a key in withSource, leaves the key out of the YAML.
	absent = "<absent>"

	invalidFeedURLLine  = "p: source.feed_url: must be an http or https URL with a host"
	blankPrefixesLine   = "p: source.excluded_title_prefixes: must not contain blank prefixes"
	excludedPrefixesKey = "excluded_title_prefixes"
)

// withSource returns the profile p, valid and with a complete source, after replacing the raw YAML of some source keys.
func withSource(overrides map[string]string) fstest.MapFS {
	var content strings.Builder
	content.WriteString(validProfile + "source:\n")
	for _, field := range []struct{ key, value string }{
		{"name", "NASA"},
		{"feed_url", "https://example.com/feed/"},
		{"credit", "NASA"},
		{excludedPrefixesKey, absent},
		{"min_text_length", "1200"},
	} {
		value, replaced := overrides[field.key]
		if !replaced {
			value = field.value
		}
		if value != absent {
			fmt.Fprintf(&content, "  %s: %s\n", field.key, value)
		}
	}
	return fsWith(map[string]string{"p.yaml": content.String()})
}

func assertErrorLines(t *testing.T, fsys fstest.MapFS, want ...string) {
	t.Helper()
	if diff := cmp.Diff(want, loadErrorLines(t, fsys)); diff != "" {
		t.Errorf("Load() error lines mismatch (-want +got):\n%s", diff)
	}
}

func TestCA12_LoadsACompleteSourceAsWritten(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		want      profiles.Source
	}{
		{
			name: "https with prefixes in order",
			overrides: map[string]string{
				"name":              "ESA/Hubble",
				"feed_url":          "https://example.com/feed/?type=news&lang=es",
				"credit":            `"ESA/Hubble, CC BY 4.0"`,
				excludedPrefixesKey: "\n    - \"Zeta:\"\n    - \"APOD:\"\n    - \" Media \"",
				"min_text_length":   "500",
			},
			want: profiles.Source{
				Name:                  "ESA/Hubble",
				FeedURL:               "https://example.com/feed/?type=news&lang=es",
				Credit:                "ESA/Hubble, CC BY 4.0",
				ExcludedTitlePrefixes: []string{"Zeta:", "APOD:", " Media "},
				MinTextLength:         500,
			},
		},
		{
			name:      "http without prefixes",
			overrides: map[string]string{"feed_url": "http://example.com:8080/feed/"},
			want:      profiles.Source{Name: "NASA", FeedURL: "http://example.com:8080/feed/", Credit: "NASA", MinTextLength: 1200},
		},
		{
			name:      "empty list of prefixes",
			overrides: map[string]string{excludedPrefixesKey: "[]"},
			want:      profiles.Source{Name: "NASA", FeedURL: "https://example.com/feed/", Credit: "NASA", MinTextLength: 1200},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := mustLoadOne(t, withSource(tc.overrides))
			if diff := cmp.Diff(&tc.want, got.Source, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("Load() Source mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCA13_SourceNameFeedURLAndCreditAreRequired(t *testing.T) {
	for _, key := range []string{"name", "feed_url", "credit"} {
		for _, tc := range []struct{ name, value string }{
			{"absent", absent},
			{"empty", `""`},
			{"only spaces", `"   "`},
		} {
			t.Run(key+" "+tc.name, func(t *testing.T) {
				assertErrorLines(t, withSource(map[string]string{key: tc.value}), "p: source."+key+": required")
			})
		}
	}
	t.Run("the three at once", func(t *testing.T) {
		assertErrorLines(t, withSource(map[string]string{"name": absent, "feed_url": `""`, "credit": `" "`}),
			"p: source.name: required",
			"p: source.feed_url: required",
			"p: source.credit: required",
		)
	})
	t.Run("empty source", func(t *testing.T) {
		assertErrorLines(t, fsWith(map[string]string{"p.yaml": validProfile + "source: {}\n"}),
			"p: source.name: required",
			"p: source.feed_url: required",
			"p: source.credit: required",
			"p: source.min_text_length: must be at least 1, got 0",
		)
	})
}

// The whole line is compared, so an error that repeats the URL, or the password in it, fails.
func TestCA14_FeedURLMustBeHTTPWithAHost(t *testing.T) {
	tests := []struct{ name, feedURL string }{
		{"does not parse", "http://[::1/feed/"},
		{"does not parse and has a password", "https://user:hunter2@example.com:port/feed/"},
		{"relative path", "/news-release/feed/"},
		{"without scheme", "www.example.com/feed/"},
		{"scheme-relative", "//example.com/feed/"},
		{"without host", "https:///feed/"},
		{"port without host", "https://:443/feed/"},
		{"without slashes", "https:example.com/feed/"},
		{"ftp with a password", "ftp://user:hunter2@example.com/feed/"},
		{"file", "file:///feed.xml"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertErrorLines(t, withSource(map[string]string{"feed_url": fmt.Sprintf("%q", tc.feedURL)}), invalidFeedURLLine)
		})
	}
}

func TestCA15_MinTextLengthMustBeAtLeastOne(t *testing.T) {
	for _, tc := range []struct{ name, value, got string }{
		{"absent", absent, "0"},
		{"zero", "0", "0"},
		{"negative", "-1", "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertErrorLines(t, withSource(map[string]string{"min_text_length": tc.value}),
				"p: source.min_text_length: must be at least 1, got "+tc.got)
		})
	}
	t.Run("one is accepted", func(t *testing.T) {
		got := mustLoadOne(t, withSource(map[string]string{"min_text_length": "1"}))
		if got.Source == nil || got.Source.MinTextLength != 1 {
			t.Errorf("Load() Source = %+v, want MinTextLength 1", got.Source)
		}
	})
}

func TestCA16_ExcludedPrefixesMustNotBeBlank(t *testing.T) {
	for _, tc := range []struct{ name, prefixes string }{
		{"empty", `[""]`},
		{"only spaces", `["   "]`},
		{"after a valid one", `["APOD:", ""]`},
		{"several", `["", "APOD:", "  ", ""]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertErrorLines(t, withSource(map[string]string{excludedPrefixesKey: tc.prefixes}), blankPrefixesLine)
		})
	}
}

func TestCA17_ReportsProfileAndSourceProblemsInSchemaOrder(t *testing.T) {
	const content = `source:
  min_text_length: -5
  excluded_title_prefixes: [""]
  credit: ""
  feed_url: ftp://example.com/feed/
  name: ""
publish:
  mode: draft
  network: tiktok
language: fr
`
	assertErrorLines(t, fsWith(map[string]string{"p.yaml": content}),
		"p: topic: required",
		`p: language: must be es or en, got "fr"`,
		`p: publish.network: must be youtube, got "tiktok"`,
		`p: publish.mode: must be private, unlisted or public, got "draft"`,
		"p: source.name: required",
		invalidFeedURLLine,
		"p: source.credit: required",
		blankPrefixesLine,
		"p: source.min_text_length: must be at least 1, got -5",
	)
}

func TestCA18_MalformedSourceGivesOneWholeFileLine(t *testing.T) {
	const completeSource = "source:\n  name: NASA\n  feed_url: https://example.com/feed/\n  credit: NASA\n  min_text_length: 1200\n"
	tests := []struct{ name, content string }{
		{"unknown key", validProfile + completeSource + "  language: en\n"},
		{"unknown key and an invalid field", validProfile + "source:\n  name: \"\"\n  language: en\n"},
		{"text as the minimum length", validProfile + "source:\n  min_text_length: mucho\n"},
		{"thousands separator read as a decimal", validProfile + strings.Replace(completeSource, "1200", "1.000", 1)},
		{"two values of another type", validProfile + "source:\n  name: [NASA]\n  min_text_length: mucho\n"},
		{"unquoted prefix read as a map", validProfile + completeSource + "  excluded_title_prefixes:\n    - APOD: x\n"},
		{"text as the source", validProfile + "source: NASA\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lines := loadErrorLines(t, fsWith(map[string]string{"p.yaml": tc.content}))
			if len(lines) != 1 {
				t.Fatalf("Load() error lines = %q, want exactly one line", lines)
			}
			assertWholeFileLine(t, lines[0], "p")
		})
	}
}

func TestCA20_ExcludedPrefixesMustNotBeNull(t *testing.T) {
	for _, tc := range []struct{ name, prefixes string }{
		{"dash alone", "\n    - \"APOD:\"\n    -"},
		{"null", "\n    - null\n    - \"APOD:\""},
		{"tilde", "\n    - \"APOD:\"\n    - ~"},
		{"unquoted prefix read as a comment", "\n    - \"APOD:\"\n    - #NASA:"},
		{"flow list", `["APOD:", null]`},
		{"only element", "\n    -"},
		{"several, with a blank one", "\n    -\n    - \"\"\n    - ~"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertErrorLines(t, withSource(map[string]string{excludedPrefixesKey: tc.prefixes}), blankPrefixesLine)
		})
	}
}
