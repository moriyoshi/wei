package remote

import (
	"context"
	"errors"
	"testing"

	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

// Traces and metrics over the socket, with the memory store behind it.
func TestTelemetrySuiteOverSocket(t *testing.T) {
	storetest.RunTelemetry(t, func(t *testing.T, o logstore.Options) logstore.Store {
		p := sock(t)
		serve(t, memstore.New(o), p)
		c := NewClient(p)
		t.Cleanup(func() { c.Close() })
		return c
	})
}

// A store program that has no traces and metrics (an older one, or a store of logs only) is answered with
// ErrNoTelemetry, not with a failure of the connection.
func TestAStoreWithoutTelemetryIsSaidSo(t *testing.T) {
	p := sock(t)
	serve(t, struct{ logstore.Store }{memstore.New(logstore.Options{})}, p)
	c := NewClient(p)
	defer c.Close()
	k := logstore.Key{Env: "e", Machine: "m"}
	if err := c.IngestTelemetry(context.Background(), k, 'T', []byte{1}); !errors.Is(err, logstore.ErrNoTelemetry) {
		t.Fatalf("%v", err)
	}
	if _, err := c.SearchTraces(context.Background(), k, logstore.TraceQuery{}); !errors.Is(err, logstore.ErrNoTelemetry) {
		t.Fatalf("%v", err)
	}
	if _, err := c.Usage(context.Background()); err != nil {
		t.Fatalf("the connection is still fine: %v", err)
	}
}
