package remote

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

func local(st logstore.Store) *Client { return NewClient(Local(&Server{Store: st})) }

// The suite of the interface, through the protocol's JSON, with the memory store behind it.
func TestSuiteThroughTheProtocol(t *testing.T) {
	storetest.Run(t, func(t *testing.T, o logstore.Options) logstore.Store { return local(memstore.New(o)) })
}

// Traces and metrics, the same way.
func TestTelemetrySuiteThroughTheProtocol(t *testing.T) {
	storetest.RunTelemetry(t, func(t *testing.T, o logstore.Options) logstore.Store { return local(memstore.New(o)) })
}

// A store that has no traces and metrics (a store of logs only) is answered with ErrNoTelemetry, not with a failure.
func TestAStoreWithoutTelemetryIsSaidSo(t *testing.T) {
	c := local(struct{ logstore.Store }{memstore.New(logstore.Options{})})
	k := logstore.Key{Env: "e", Machine: "m"}
	if err := c.IngestTelemetry(context.Background(), k, 'T', []byte{1}); !errors.Is(err, logstore.ErrNoTelemetry) {
		t.Fatalf("%v", err)
	}
	if _, err := c.SearchTraces(context.Background(), k, logstore.TraceQuery{}); !errors.Is(err, logstore.ErrNoTelemetry) {
		t.Fatalf("%v", err)
	}
	if _, err := c.Usage(context.Background()); err != nil {
		t.Fatalf("the store is still fine: %v", err)
	}
}

func TestUnknownOperationAndBadParams(t *testing.T) {
	s := &Server{Store: memstore.New(logstore.Options{})}
	if r := s.Handle(context.Background(), Request{ID: 7, Op: "nope"}); r.ID != 7 || r.Err == nil || r.Err.Code != CodeBadReq {
		t.Fatalf("%+v", r)
	}
	if r := s.Handle(context.Background(), Request{Op: OpAppend, Params: []byte(`{"key": 3}`)}); r.Err == nil || r.Err.Code != CodeBadReq {
		t.Fatalf("%+v", r)
	}
}

// A request or an answer of more than MaxFrame is refused, and the store is still good.
func TestARequestOfMoreThanAFrameIsNotSent(t *testing.T) {
	c := local(memstore.New(logstore.Options{}))
	big := []api.LogRecord{{Message: strings.Repeat("x", MaxFrame)}}
	_, _, err := c.Append(context.Background(), logstore.Key{Env: "e", Machine: "m"}, big, nil)
	var we *WireError
	if !errors.As(err, &we) || we.Code != CodeTooLarge {
		t.Fatalf("%v", err)
	}
	if _, err := c.Usage(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// slow is a store whose Query waits until its context ends.
type slow struct {
	logstore.Store
}

func (s *slow) Query(ctx context.Context, k logstore.Key, q logstore.Query) (logstore.Page, error) {
	<-ctx.Done()
	return logstore.Page{}, ctx.Err()
}

// The caller's context ends the work of the request: the answer is the cancelled error, not a hang.
func TestCancelStopsTheWork(t *testing.T) {
	c := local(&slow{Store: memstore.New(logstore.Options{})})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := c.Query(ctx, logstore.Key{Env: "e", Machine: "m"}, logstore.Query{}); done <- err }()
	cancel()
	err := <-done
	var we *WireError
	if !errors.Is(err, context.Canceled) && !(errors.As(err, &we) && we.Code == CodeCancelled) {
		t.Fatalf("%v", err)
	}
}
