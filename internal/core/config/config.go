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
	// u.Scheme is always lowercase, and pgx only reads a lowercase scheme followed by :// as a URL.
	afterSlashes, isURLForPgx := strings.CutPrefix(raw, u.Scheme+"://")
	if !isURLForPgx {
		return errors.New(databaseURLVar + ": must start with postgres:// or postgresql://, in lowercase")
	}
	return validateCredentialsEscaping(afterSlashes)
}

// validateCredentialsEscaping reads the raw text because url.Parse splits at the last @ and pgx at the first one.
func validateCredentialsEscaping(afterSlashes string) error {
	beforeLastAt := afterSlashes[:max(strings.LastIndex(afterSlashes, "@"), 0)]
	if strings.ContainsAny(beforeLastAt, "/?#@") {
		return errors.New(databaseURLVar + ": special characters must be percent-encoded: / as %2F, ? as %3F, # as %23, @ as %40")
	}
	return nil
}
