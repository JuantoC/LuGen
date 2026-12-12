// Package profiles loads and validates the channel profiles built into the binary.
package profiles

import (
	"bytes"
	"cmp"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

const (
	profileExt  = ".yaml"
	defaultMode = "private"
)

//go:embed channels/*.yaml
var channelFiles embed.FS

type Profile struct {
	Name     string  `yaml:"-"`
	Topic    string  `yaml:"topic"`
	Language string  `yaml:"language"`
	Publish  Publish `yaml:"publish"`
}

type Publish struct {
	Network string `yaml:"network"`
	Mode    string `yaml:"mode"`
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
	var errs []error
	for _, f := range []fieldProblem{
		{"topic", topicProblem(p.Topic)},
		{"language", choiceProblem(p.Language, "must be es or en", "es", "en")},
		{"publish.network", choiceProblem(p.Publish.Network, "must be youtube", "youtube")},
		{"publish.mode", choiceProblem(p.Publish.Mode, "must be private, unlisted or public", "private", "unlisted", "public")},
	} {
		if f.problem != "" {
			errs = append(errs, fmt.Errorf("%s: %s: %s", p.Name, f.field, f.problem))
		}
	}
	return errors.Join(errs...)
}

func topicProblem(topic string) string {
	if strings.TrimSpace(topic) == "" {
		return "required"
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
