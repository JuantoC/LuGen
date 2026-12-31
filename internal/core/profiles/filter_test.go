package profiles_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/JuantoC/LuGen/internal/core/profiles"
)

// withFilter returns the profile p, valid and with that raw YAML as its filter section.
func withFilter(section string) fstest.MapFS {
	return fsWith(map[string]string{"p.yaml": validProfile + "filter:" + section})
}

func TestCA23_LoadsTheFilterAsWritten(t *testing.T) {
	const audience = "Familias curiosas: 10 a 99 años"
	for _, tc := range []struct {
		name, minScore string
		want           int
	}{{"lowest", "1", 1}, {"usual", "4", 4}, {"highest", "5", 5}} {
		t.Run(tc.name, func(t *testing.T) {
			got := mustLoadOne(t, withFilter("\n  audience: \""+audience+"\"\n  min_score: "+tc.minScore+"\n"))
			want := &profiles.Filter{Audience: audience, MinScore: tc.want}
			if diff := cmp.Diff(want, got.Filter); diff != "" {
				t.Errorf("Load() Filter mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCA23_AProfileWithoutFilterIsValid(t *testing.T) {
	if got := mustLoadOne(t, fsWith(map[string]string{"p.yaml": validProfile})); got.Filter != nil {
		t.Errorf("Load() Filter = %+v, want nil", got.Filter)
	}
}

func TestCA24_ReportsEachProblemOfTheFilter(t *testing.T) {
	const (
		noAudience = "p: filter.audience: required"
		badScore   = "p: filter.min_score: must be from 1 to 5, got "
	)
	for _, tc := range []struct {
		name, section string
		want          []string
	}{
		{"without audience", "\n  min_score: 4\n", []string{noAudience}},
		{"empty audience", "\n  audience: \"\"\n  min_score: 4\n", []string{noAudience}},
		{"blank audience", "\n  audience: \"  \"\n  min_score: 4\n", []string{noAudience}},
		{"without score", "\n  audience: a\n", []string{badScore + "0"}},
		{"score 0", "\n  audience: a\n  min_score: 0\n", []string{badScore + "0"}},
		{"score 6", "\n  audience: a\n  min_score: 6\n", []string{badScore + "6"}},
		{"negative score", "\n  audience: a\n  min_score: -1\n", []string{badScore + "-1"}},
		{"empty section", " {}\n", []string{noAudience, badScore + "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertErrorLines(t, withFilter(tc.section), tc.want...)
		})
	}
}

func TestCA24_AMalformedFilterGivesOneWholeFileLine(t *testing.T) {
	for _, tc := range []struct{ name, section string }{
		{"score with a decimal point", "\n  audience: a\n  min_score: 4.0\n"},
		{"score with thousands", "\n  audience: a\n  min_score: 1.000\n"},
		{"score with an exponent", "\n  audience: a\n  min_score: 4e0\n"},
		{"score as text", "\n  audience: a\n  min_score: high\n"},
		{"unknown key", "\n  audience: a\n  min_score: 4\n  max_score: 5\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := loadErrorLines(t, withFilter(tc.section))
			if len(lines) != 1 {
				t.Fatalf("Load() error lines = %q, want 1", lines)
			}
			assertWholeFileLine(t, lines[0], "p")
		})
	}
}

func TestCA25_OnlyAstroEsHasAFilter(t *testing.T) {
	loaded, err := profiles.Load(profiles.Channels())
	if err != nil {
		t.Fatalf("Load(Channels()) error = %v, want nil", err)
	}
	got := map[string]*profiles.Filter{}
	for _, p := range loaded {
		got[p.Name] = p.Filter
	}
	want := map[string]*profiles.Filter{"astro-en": nil, "astro-es": {MinScore: 4}, "fitness-en": nil, "fitness-es": nil}
	if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(profiles.Filter{}, "Audience")); diff != "" {
		t.Fatalf("filters of the embedded profiles mismatch (-want +got):\n%s", diff)
	}
	if audience := got["astro-es"].Audience; strings.TrimSpace(audience) == "" {
		t.Errorf("audience of astro-es = %q, want one", audience)
	}
}
