// Package profiles loads and validates the channel profiles built into the binary.
package profiles

import (
	"bytes"
	"cmp"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

const (
	profileExt  = ".yaml"
	defaultMode = "private"

	lowestMinTextLength = 1
	lowestMinScore      = 1
	highestMinScore     = 5
)

//go:embed channels/*.yaml
var channelFiles embed.FS

type Profile struct {
	Name     string  `yaml:"-"`
	Topic    string  `yaml:"topic"`
	Language string  `yaml:"language"`
	Publish  Publish `yaml:"publish"`
	Source   *Source `yaml:"source"`
	Filter   *Filter `yaml:"filter"`
}

type Publish struct {
	Network string `yaml:"network"`
	Mode    string `yaml:"mode"`
}

type Source struct {
	Name                  string   `yaml:"name"`
	FeedURL               string   `yaml:"feed_url"`
	Credit                string   `yaml:"credit"`
	ExcludedTitlePrefixes []string `yaml:"excluded_title_prefixes"`
	MinTextLength         int      `yaml:"min_text_length"`
}

type Filter struct {
	Audience string `yaml:"audience"`
	MinScore int    `yaml:"min_score"`
}

// UnmarshalYAML covers what the decoder accepts silently: nulls dropped from a []string and 1.000 read as the integer 1.
func (s *Source) UnmarshalYAML(unmarshal func(any) error) error {
	type plainSource Source
	if err := unmarshal((*plainSource)(s)); err != nil {
		return err
	}
	var written struct {
		Prefixes      []*string      `yaml:"excluded_title_prefixes"`
		MinTextLength any            `yaml:"min_text_length"`
		OtherKeys     map[string]any `yaml:",inline"`
	}
	if err := unmarshal(&written); err != nil {
		return err
	}
	if err := rejectDecimal("source.min_text_length", written.MinTextLength); err != nil {
		return err
	}
	if slices.Contains(written.Prefixes, nil) {
		s.ExcludedTitlePrefixes = append(s.ExcludedTitlePrefixes, "")
	}
	return nil
}

// UnmarshalYAML covers what the decoder accepts silently: 1.000 read as the integer 1.
func (f *Filter) UnmarshalYAML(unmarshal func(any) error) error {
	type plainFilter Filter
	if err := unmarshal((*plainFilter)(f)); err != nil {
		return err
	}
	var written struct {
		MinScore  any            `yaml:"min_score"`
		OtherKeys map[string]any `yaml:",inline"`
	}
	if err := unmarshal(&written); err != nil {
		return err
	}
	return rejectDecimal("filter.min_score", written.MinScore)
}

func rejectDecimal(field string, written any) error {
	if _, isDecimal := written.(float64); isDecimal {
		return fmt.Errorf("%s must be an integer without a decimal point or exponent", field)
	}
	return nil
}

// Channels panics if the embedded directory is missing: that is a build mistake, not a runtime condition.
func Channels() fs.FS {
	channels, err := fs.Sub(channelFiles, "channels")
	if err != nil {
		panic(err)
	}
	return channels
}

// Load reads every *.yaml at the root of fsys; its error has one line per problem, "<name>: <field>: <message>".
func Load(fsys fs.FS) ([]Profile, error) {
	names, err := profileNames(fsys)
	if err != nil {
		return nil, err
	}
	loaded := make([]Profile, 0, len(names))
	errs := make([]error, 0, len(names))
	for _, name := range names {
		p, err := loadProfile(fsys, name)
		loaded = append(loaded, p)
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return loaded, nil
}

func profileNames(fsys fs.FS) ([]string, error) {
	paths, err := fs.Glob(fsys, "*"+profileExt)
	if err != nil {
		return nil, fmt.Errorf("list profiles: %w", err)
	}
	names := make([]string, len(paths))
	for i, path := range paths {
		names[i] = strings.TrimSuffix(path, profileExt)
	}
	slices.Sort(names)
	return names, nil
}

func loadProfile(fsys fs.FS, name string) (Profile, error) {
	data, err := fs.ReadFile(fsys, name+profileExt)
	if err != nil {
		return Profile{}, wholeFileError(name, err)
	}
	p := Profile{Name: name}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&p); err != nil {
		return Profile{}, wholeFileError(name, err)
	}
	p.Publish.Mode = cmp.Or(p.Publish.Mode, defaultMode)
	return p, p.validate()
}

// wholeFileError keeps only the first line: decoder errors can span several, and Load promises one per problem.
func wholeFileError(name string, err error) error {
	firstLine, _, _ := strings.Cut(err.Error(), "\n")
	return fmt.Errorf("%s: -: %s", name, firstLine)
}

type fieldProblem struct {
	field   string
	problem string
}

func (p Profile) validate() error {
	problems := []fieldProblem{
		{"topic", requiredProblem(p.Topic)},
		{"language", choiceProblem(p.Language, "must be es or en", "es", "en")},
		{"publish.network", choiceProblem(p.Publish.Network, "must be youtube", "youtube")},
		{"publish.mode", choiceProblem(p.Publish.Mode, "must be private, unlisted or public", "private", "unlisted", "public")},
	}
	var errs []error
	for _, f := range slices.Concat(problems, p.Source.problems(), p.Filter.problems()) {
		if f.problem != "" {
			errs = append(errs, fmt.Errorf("%s: %s: %s", p.Name, f.field, f.problem))
		}
	}
	return errors.Join(errs...)
}

func (s *Source) problems() []fieldProblem {
	if s == nil {
		return nil
	}
	return []fieldProblem{
		{"source.name", requiredProblem(s.Name)},
		{"source.feed_url", feedURLProblem(s.FeedURL)},
		{"source.credit", requiredProblem(s.Credit)},
		{"source.excluded_title_prefixes", prefixesProblem(s.ExcludedTitlePrefixes)},
		{"source.min_text_length", minTextLengthProblem(s.MinTextLength)},
	}
}

func (f *Filter) problems() []fieldProblem {
	if f == nil {
		return nil
	}
	return []fieldProblem{
		{"filter.audience", requiredProblem(f.Audience)},
		{"filter.min_score", minScoreProblem(f.MinScore)},
	}
}

func requiredProblem(value string) string {
	if isBlank(value) {
		return "required"
	}
	return ""
}

func isBlank(value string) bool {
	return strings.TrimSpace(value) == ""
}

func feedURLProblem(feedURL string) string {
	if isBlank(feedURL) {
		return "required"
	}
	parsed, err := url.Parse(feedURL)
	if err != nil || parsed.Hostname() == "" || !slices.Contains([]string{"http", "https"}, parsed.Scheme) {
		return "must be an http or https URL with a host"
	}
	return ""
}

func prefixesProblem(prefixes []string) string {
	if slices.ContainsFunc(prefixes, isBlank) {
		return "must not contain blank prefixes"
	}
	return ""
}

func minTextLengthProblem(length int) string {
	if length < lowestMinTextLength {
		return fmt.Sprintf("must be at least %d, got %d", lowestMinTextLength, length)
	}
	return ""
}

func minScoreProblem(score int) string {
	if score < lowestMinScore || score > highestMinScore {
		return fmt.Sprintf("must be from %d to %d, got %d", lowestMinScore, highestMinScore, score)
	}
	return ""
}

func choiceProblem(value, rule string, allowed ...string) string {
	if value == "" {
		return "required"
	}
	if slices.Contains(allowed, value) {
		return ""
	}
	return fmt.Sprintf("%s, got %q", rule, value)
}
