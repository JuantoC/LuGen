// Package config loads and validates the lugen configuration from the environment.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const (
	envVar         = "LUGEN_ENV"
	databaseURLVar = "LUGEN_DATABASE_URL"

	defaultEnv         = "dev"
	defaultDatabaseURL = "postgresql://lugen:lugen@localhost:5432/lugen" //nolint:gosec // G101: public local-dev default, same as compose.yaml

	// defaultPostgresPort is the port pgx and libpq use when the URL has none.
	defaultPostgresPort = "5432"
)

type Config struct {
	Env         string
	DatabaseURL string
}

// Load reads the configuration with getenv; an empty variable takes its default.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		Env:         cmp.Or(getenv(envVar), defaultEnv),
		DatabaseURL: cmp.Or(getenv(databaseURLVar), defaultDatabaseURL),
	}
	if err := errors.Join(validateEnv(c.Env), validateDatabaseURL(c.DatabaseURL)); err != nil {
		return Config{}, err
	}
	return c, nil
}

// DatabaseAddress returns host:port/path of DatabaseURL, without credentials or query.
func (c Config) DatabaseAddress() string {
	u, err := url.Parse(c.DatabaseURL)
	if err != nil {
		return ""
	}
	return net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), defaultPostgresPort)) + u.Path
}

func validateEnv(env string) error {
	if env != "dev" && env != "prod" {
		return fmt.Errorf("%s: must be dev or prod, got %q", envVar, env)
	}
	return nil
}

// validateDatabaseURL never wraps the *url.Error: its text carries the whole URL, password included.
func validateDatabaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s: not a valid url", databaseURLVar)
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return fmt.Errorf("%s: unsupported scheme %q, want postgres or postgresql", databaseURLVar, u.Scheme)
	}
	// An unescaped /, ? or # in the password ends the authority early, which leaves the @ before the host in a later part.
	// EscapedPath and EscapedFragment can turn a %40 back into @; an empty RawPath or RawFragment means the decoded one has the same @.
	afterAuthority := cmp.Or(u.RawPath, u.Path) + u.RawQuery + cmp.Or(u.RawFragment, u.Fragment)
	if strings.Contains(afterAuthority, "@") {
		return errors.New(databaseURLVar + ": special characters must be percent-encoded: / as %2F, ? as %3F, # as %23, @ as %40")
	}
	return nil
}
