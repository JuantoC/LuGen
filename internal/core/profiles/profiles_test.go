package profiles_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/JuantoC/LuGen/internal/core/profiles"
)

const validProfile = `topic: t
language: es
publish:
  network: youtube
  mode: private
`

func fsWith(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return fsys
}

func mustLoad(t *testing.T, fsys fstest.MapFS) []profiles.Profile {
	t.Helper()
	got, err := profiles.Load(fsys)
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	return got
}

// loadErrorLines loads fsys expecting a failure and returns the error text split by line.
func loadErrorLines(t *testing.T, fsys fstest.MapFS) []string {
	t.Helper()
	got, err := profiles.Load(fsys)
	if err == nil {
		t.Fatalf("Load() error = nil, want an error; profiles = %v", got)
	}
	if got != nil {
		t.Errorf("Load() profiles = %v, want nil on error", got)
	}
	return strings.Split(err.Error(), "\n")
}

// mustLoadOne loads fsys expecting success and exactly one profile, and returns it.
func mustLoadOne(t *testing.T, fsys fstest.MapFS) profiles.Profile {
	t.Helper()
	got := mustLoad(t, fsys)
	if len(got) != 1 {
		t.Fatalf("Load() returned %d profiles, want 1", len(got))
	}
	return got[0]
}

// assertWholeFileLine checks that line has the form "<name>: -: <message>" with a
// non-empty message without line breaks.
func assertWholeFileLine(t *testing.T, line, name string) {
	t.Helper()
	prefix := name + ": -: "
	message, ok := strings.CutPrefix(line, prefix)
	if !ok || strings.TrimSpace(message) == "" || strings.ContainsAny(message, "\r\n") {
		t.Errorf("Load() error line = %q, want %q followed by a non-empty single-line message", line, prefix)
	}
}

func assertHasLine(t *testing.T, lines []string, want string) {
	t.Helper()
	if !slices.Contains(lines, want) {
		t.Errorf("Load() error lines = %q, want the line %q", lines, want)
	}
}

func TestCA3_EmbeddedChannelsLoadTheFourInitialProfiles(t *testing.T) {
	got, err := profiles.Load(profiles.Channels())
	if err != nil {
		t.Fatalf("Load(Channels()) error = %v, want nil", err)
	}
	publish := profiles.Publish{Network: "youtube", Mode: "private"}
	nasa := &profiles.Source{
		Name:                  "NASA",
		FeedURL:               "https://www.nasa.gov/news-release/feed/",
		Credit:                "NASA",
		ExcludedTitlePrefixes: []string{"APOD:"},
		MinTextLength:         1200,
	}
	want := []profiles.Profile{
		{Name: "astro-en", Language: "en", Topic: "astronomy", Publish: publish},
		{Name: "astro-es", Language: "es", Topic: "astronomía", Publish: publish, Source: nasa},
		{Name: "fitness-en", Language: "en", Topic: "exercise and strength training science", Publish: publish},
		{Name: "fitness-es", Language: "es", Topic: "ciencia del ejercicio y la musculación", Publish: publish},
	}
	if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(profiles.Profile{}, "Filter")); diff != "" {
		t.Errorf("Load(Channels()) mismatch (-want +got):\n%s", diff)
	}
}

func TestCA4_MissingModeDefaultsToPrivate(t *testing.T) {
	got := mustLoad(t, fsWith(map[string]string{"p.yaml": "topic: t\nlanguage: es\npublish:\n  network: youtube\n"}))
	if len(got) != 1 {
		t.Fatalf("Load() returned %d profiles, want 1", len(got))
	}
	if got[0].Publish.Mode != "private" {
		t.Errorf("Load() Publish.Mode = %q, want %q", got[0].Publish.Mode, "private")
	}
}

func TestCA5_AcceptsEachPublishMode(t *testing.T) {
	for _, mode := range []string{"private", "unlisted", "public"} {
		t.Run(mode, func(t *testing.T) {
			content := "topic: t\nlanguage: es\npublish:\n  network: youtube\n  mode: " + mode + "\n"
			got := mustLoadOne(t, fsWith(map[string]string{"p.yaml": content}))
			if got.Publish.Mode != mode {
				t.Errorf("Load() Publish.Mode = %q, want %q", got.Publish.Mode, mode)
			}
		})
	}
}

func TestCA6_TopicIsRequired(t *testing.T) {
	const rest = "language: es\npublish:\n  network: youtube\n"
	tests := []struct {
		name    string
		content string
	}{
		{name: "absent", content: rest},
		{name: "empty", content: "topic: \"\"\n" + rest},
		{name: "only spaces", content: "topic: \"   \"\n" + rest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lines := loadErrorLines(t, fsWith(map[string]string{"p.yaml": tc.content}))
			assertHasLine(t, lines, "p: topic: required")
		})
	}
}

func TestCA7_LanguageMustBeEsOrEn(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "absent",
			content: "topic: t\npublish:\n  network: youtube\n",
			want:    "p: language: required",
		},
		{
			name:    "fr",
			content: "topic: t\nlanguage: fr\npublish:\n  network: youtube\n",
			want:    `p: language: must be es or en, got "fr"`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lines := loadErrorLines(t, fsWith(map[string]string{"p.yaml": tc.content}))
			assertHasLine(t, lines, tc.want)
		})
	}
}

func TestCA8_PublishNetworkMustBeYouTube(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "no publish",
			content: "topic: t\nlanguage: es\n",
			want:    "p: publish.network: required",
		},
		{
			name:    "no network",
			content: "topic: t\nlanguage: es\npublish:\n  mode: private\n",
			want:    "p: publish.network: required",
		},
		{
			name:    "tiktok",
			content: "topic: t\nlanguage: es\npublish:\n  network: tiktok\n",
			want:    `p: publish.network: must be youtube, got "tiktok"`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lines := loadErrorLines(t, fsWith(map[string]string{"p.yaml": tc.content}))
			assertHasLine(t, lines, tc.want)
		})
	}
}

func TestCA9_RejectsUnknownPublishMode(t *testing.T) {
	content := "topic: t\nlanguage: es\npublish:\n  network: youtube\n  mode: draft\n"
	lines := loadErrorLines(t, fsWith(map[string]string{"p.yaml": content}))
	assertHasLine(t, lines, `p: publish.mode: must be private, unlisted or public, got "draft"`)
}

func TestCA10_ReportsEveryInvalidFieldInSchemaOrder(t *testing.T) {
	content := "language: fr\npublish:\n  network: youtube\n  mode: draft\n"
	got := loadErrorLines(t, fsWith(map[string]string{"p.yaml": content}))
	want := []string{
		"p: topic: required",
		`p: language: must be es or en, got "fr"`,
		`p: publish.mode: must be private, unlisted or public, got "draft"`,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Load() error lines mismatch (-want +got):\n%s", diff)
	}
}

func TestCA11_InvalidFileGivesOneWholeFileLine(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "does not parse", content: "topic: [sin cerrar\n"},
		{name: "empty", content: ""},
		{name: "list", content: "- a\n"},
		{name: "scalar", content: "hola\n"},
		{name: "repeated key", content: "topic: a\ntopic: b\nlanguage: es\npublish:\n  network: youtube\n"},
		{name: "unknown top-level key", content: validProfile + "voice: x\n"},
		{name: "unknown publish key", content: "topic: t\nlanguage: es\npublish:\n  network: youtube\n  foo: x\n"},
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

func TestCA12_ErrorsOfSeveralProfilesAreSortedByName(t *testing.T) {
	lines := loadErrorLines(t, fsWith(map[string]string{
		"zeta.yaml":  "topic: t\nlanguage: fr\npublish:\n  network: youtube\n",
		"alfa.yaml":  "",
		"media.yaml": "language: es\npublish:\n  network: youtube\n",
		"ok.yaml":    validProfile,
	}))
	if len(lines) != 3 {
		t.Fatalf("Load() error lines = %q, want 3 lines", lines)
	}
	assertWholeFileLine(t, lines[0], "alfa")
	if diff := cmp.Diff([]string{"media: topic: required", `zeta: language: must be es or en, got "fr"`}, lines[1:]); diff != "" {
		t.Errorf("Load() error lines 1..2 mismatch (-want +got):\n%s", diff)
	}
}

func TestCA13_NameIsTheFileNameWithoutExtension(t *testing.T) {
	got := mustLoad(t, fsWith(map[string]string{"fitness-es.yaml": validProfile}))
	if len(got) != 1 {
		t.Fatalf("Load() returned %d profiles, want 1", len(got))
	}
	if got[0].Name != "fitness-es" {
		t.Errorf("Load() Name = %q, want %q", got[0].Name, "fitness-es")
	}
}
