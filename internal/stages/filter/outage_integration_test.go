//go:build integration

package filter_test

import (
	"context"
	"io"
	"net"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/stages/filter"
)

// connectThroughProxy opens a pool that loses Postgres for good, as in a restart, when the test calls cut. The other
// pools keep working.
func connectThroughProxy(t *testing.T) (pool *pgxpool.Pool, cut func()) {
	t.Helper()
	target, err := url.Parse(testDatabaseURL())
	if err != nil {
		t.Fatal("LUGEN_TEST_DATABASE_URL is not a valid url")
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the database proxy: %v", err)
	}
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("read the address of the database proxy: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	context.AfterFunc(ctx, func() { _ = listener.Close() })
	var serving sync.WaitGroup
	serving.Go(func() { serve(ctx, &serving, listener, target.Host) })
	cut = func() {
		cancel()
		serving.Wait()
	}
	t.Cleanup(cut)
	return connect(t, map[string]string{"host": host, "port": port}), cut
}

func serve(ctx context.Context, serving *sync.WaitGroup, listener net.Listener, postgres string) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		serving.Go(func() { relay(ctx, client, postgres) })
	}
}

// relay copies between the client and Postgres until one of them closes or ctx ends.
func relay(ctx context.Context, client net.Conn, postgres string) {
	defer func() { _ = client.Close() }()
	server, err := (&net.Dialer{}).DialContext(ctx, "tcp", postgres)
	if err != nil {
		return
	}
	closeBoth := func() { _, _ = client.Close(), server.Close() }
	defer closeBoth()
	context.AfterFunc(ctx, closeBoth)
	go func() {
		defer closeBoth()
		_, _ = io.Copy(client, server)
	}()
	_, _ = io.Copy(server, client)
}

func enqueue(t *testing.T, pool *pgxpool.Pool, items ...int64) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		return filter.Enqueue(t.Context(), tx, items)
	})
	if err != nil {
		t.Fatalf("enqueue items %v: %v", items, err)
	}
}

// passAnHour makes due what waits in the queue, and stuck what a dead process left running.
func passAnHour(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	execSQL(t, pool, `
UPDATE river_job SET attempted_at = attempted_at - interval '1 hour', scheduled_at = scheduled_at - interval '1 hour'`)
	execSQL(t, pool, "DELETE FROM river_leader")
}

// drainLater drains twice, an hour apart: the first one may only rescue the job, and leave its next attempt for the
// second.
func drainLater(t *testing.T, pool *pgxpool.Pool) []drained {
	t.Helper()
	var all []drained
	for range 2 {
		passAnHour(t, pool)
		all = append(all, drain(t))
	}
	return all
}

func TestCA29_ADatabaseLostDuringTheLastQuestionLosesNoNote(t *testing.T) {
	for name, last := range map[string]reply{
		"before an answer out of format": unstructured(),
		"before a good answer":           saysGood(t),
	} {
		t.Run(name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, unstructured(), unstructured(), last.held())
			item := seedNote(t, pool, ingestedNote())
			enqueue(t, pool, item)
			draining, cut := connectThroughProxy(t)
			done := startDrain(t.Context(), t, draining, llm.Client{Timeout: askLimit})
			waitQuestion(t, claude, done)

			cut()
			claude.release(t)

			waitDrained(t, done).assertSomeError(t)
			claude.assertRuns(t, 3)
			assertUntouched(t, pool, item)

			answeringClaude(t, goodAnswer().json(t))
			later := drainLater(t, pool)
			if got := readState(t, pool, item).Status; !slices.Contains([]string{"filtered", "failed"}, got) {
				t.Errorf("status of item %d after the drains %v with the database back = %q, want it filtered or failed",
					item, later, got)
			}
		})
	}
}
