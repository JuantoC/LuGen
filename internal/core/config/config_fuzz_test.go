package config_test

import (
	"net"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/JuantoC/LuGen/internal/core/config"
)

// FuzzDatabaseAddressMatchesPgx fixes the contract with pgx: the host and port that lugen shows are the
// ones pgx connects to. When both read a URL differently, part of the password can end up in the address.
func FuzzDatabaseAddressMatchesPgx(f *testing.F) {
	// pgx takes the port from PGPORT when the URL has none.
	f.Setenv("PGPORT", "")
	for _, raw := range []string{
		"postgresql://lugen:lugen@localhost:5432/lugen",
		"postgres://u:p@db/x",
		"postgresql://u:a%40b%2Fc@db:6543/x",
		"postgresql://u:a@b@db:5432/x",
	} {
		f.Add(raw)
	}
	f.Fuzz(assertAddressMatchesPgx)
}

func assertAddressMatchesPgx(t *testing.T, raw string) {
	got, err := config.Load(getenvFrom(map[string]string{"LUGEN_DATABASE_URL": raw}))
	want, accepted := pgxAddress(raw)
	if err != nil || !accepted {
		return
	}
	if address, _, _ := strings.Cut(got.DatabaseAddress(), "/"); address != want {
		t.Errorf("DatabaseAddress() for %q starts with %q, want %q, where pgx connects", raw, address, want)
	}
}

func pgxAddress(raw string) (address string, accepted bool) {
	parsed, err := pgx.ParseConfig(raw)
	if err != nil || !namesOneTarget(raw) {
		return "", false
	}
	return net.JoinHostPort(parsed.Host, strconv.Itoa(int(parsed.Port))), true
}

// namesOneTarget leaves out the URLs where pgx takes the target from the query or from the PG* variables, those
// that one address does not describe (a list of hosts, a # that pgx keeps as part of the host) and the ports that
// start with 0: lugen shows them as written and pgx as a number.
func namesOneTarget(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.HasPrefix(u.Port(), "0") {
		return false
	}
	// pgx splits the list of hosts after decoding it, so %2C separates them too.
	return !strings.ContainsAny(raw, "?#") && !strings.Contains(u.Host, ",")
}
