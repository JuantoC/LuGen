//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// databaseProxy goes between lugen and Postgres. From the first query that has
// freezeOn, it takes what lugen sends and nothing answers.
type databaseProxy struct {
	postgres string
	freezeOn string
	frozen   atomic.Bool
	// waiting is closed when lugen waits for the frozen database.
	waiting chan struct{}
}

func startDatabaseProxy(t *testing.T, freezeOn string) (proxy *databaseProxy, databaseURL string) {
	t.Helper()
	target, err := url.Parse(testDatabaseURL())
	if err != nil {
		t.Fatalf("parse the URL of the test database: %v", err)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the database proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	proxy = &databaseProxy{waiting: make(chan struct{}), postgres: target.Host, freezeOn: freezeOn}
	go proxy.serve(t.Context(), listener)
	target.Host = listener.Addr().String()
	return proxy, target.String()
}

func (p *databaseProxy) serve(ctx context.Context, listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		server, err := (&net.Dialer{}).DialContext(ctx, "tcp", p.postgres)
		if err != nil {
			_ = client.Close()
			return
		}
		context.AfterFunc(ctx, func() { _, _ = client.Close(), server.Close() })
		go func() { _, _ = io.Copy(client, server) }()
		go func() { _, _ = io.Copy(freezingWriter{p, server}, client) }()
	}
}

type freezingWriter struct {
	proxy  *databaseProxy
	server io.Writer
}

func (w freezingWriter) Write(sent []byte) (int, error) {
	if bytes.Contains(sent, []byte(w.proxy.freezeOn)) && w.proxy.frozen.CompareAndSwap(false, true) {
		close(w.proxy.waiting)
	}
	if w.proxy.frozen.Load() {
		return len(sent), nil
	}
	return w.server.Write(sent)
}

func TestCA21_ADatabaseThatStopsAnsweringDoesNotDelayTheEnd(t *testing.T) {
	for _, tc := range []struct {
		freezeOn string
		args     []string
	}{
		{"pg_advisory_xact_lock", []string{"ingest", "astro"}},
		{"UPDATE content_items", []string{"run", "dummy", "--item", "1"}},
		{"goose_db_version", []string{"migrate"}},
		{"river_migration", []string{"migrate"}},
	} {
		t.Run(tc.args[0]+" frozen on "+tc.freezeOn, func(t *testing.T) {
			emptyDatabase(t)
			proxy, databaseURL := startDatabaseProxy(t, tc.freezeOn)
			assertEndsSoonAfterFreezing(t, proxy, databaseURL, tc.args)
		})
	}
}

// assertEndsSoonAfterFreezing interrupts lugen as soon as it waits for the frozen database.
func assertEndsSoonAfterFreezing(t *testing.T, proxy *databaseProxy, databaseURL string, args []string) {
	t.Helper()
	// docker stop kills the process after 10 seconds.
	const limit = 5 * time.Second
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	var interrupted time.Time
	go func() {
		<-proxy.waiting
		interrupted = time.Now()
		interrupt()
	}()

	code, stdout, stderr := runLugen(ctx, databaseURL, newsFeed(t), args...)

	<-ctx.Done()
	if elapsed := time.Since(interrupted); elapsed > limit {
		t.Errorf("lugen %s took %v to end after the interruption, want less than %v", args[0], elapsed, limit)
	}
	if code != 1 || stdout != "" || !strings.HasPrefix(stderr, args[0]+" error: ") {
		t.Errorf("lugen %s = %d, stdout %q, stderr %q, want 1 and its error", args[0], code, stdout, stderr)
	}
}
