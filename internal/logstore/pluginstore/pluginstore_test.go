package pluginstore

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

// fakePlugins stands for the plugin service: a store for each environment that has one turned on, reached by the protocol's bytes.
type fakePlugins struct {
	mu      sync.Mutex
	stores  map[string]*remote.Server
	opts    logstore.Options
	calls   []call
	forgot  []logstore.Key
	asleep  map[string]bool
	waking  []string
	noStore map[string]*logstore.NoStoreError
}

type call struct {
	env, machine string
	wake         bool
	op           string
}

func (f *fakePlugins) StoreCall(ctx context.Context, env, machine string, wake bool, body []byte) ([]byte, error) {
	var req remote.Request
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, call{env, machine, wake, req.Op})
	if ns := f.noStore[env]; ns != nil {
		f.mu.Unlock()
		return nil, ns
	}
	if f.asleep[env] {
		if !wake {
			f.mu.Unlock()
			return nil, &logstore.NoStoreError{Env: env, Reason: "asleep", Asleep: true}
		}
		f.asleep[env] = false
		f.waking = append(f.waking, env)
	}
	srv := f.stores[env]
	if srv == nil {
		srv = &remote.Server{Store: memstore.New(f.opts)}
		f.stores[env] = srv
	}
	f.mu.Unlock()
	return json.Marshal(srv.Handle(ctx, req))
}

func (f *fakePlugins) Forget(env, machine string) {
	f.mu.Lock()
	f.forgot = append(f.forgot, logstore.Key{Env: env, Machine: machine})
	f.mu.Unlock()
}

func (f *fakePlugins) HasStore(env string) bool { return f.noStore[env] == nil }

func newFake() *fakePlugins {
	return &fakePlugins{stores: map[string]*remote.Server{}, asleep: map[string]bool{}, noStore: map[string]*logstore.NoStoreError{}}
}

// suiteStore is the routing store as the suite sees it: the suite asks for the usage of "the store", which here is the environment's (the suite's own, e).
type suiteStore struct{ *Store }

func (s suiteStore) Usage(ctx context.Context) (api.LogStoreUsage, error) { return s.UsageOf(ctx, "e") }

// The routing store is a store like any other, as far as the suite can tell.
func TestSuiteThroughThePluginStore(t *testing.T) {
	storetest.Run(t, func(t *testing.T, o logstore.Options) logstore.Store {
		f := newFake()
		f.opts = o
		s := New()
		s.Bind(f)
		return suiteStore{s}
	})
}

func TestAnEnvironmentWithNoStoreIsToldSo(t *testing.T) {
	f := newFake()
	f.noStore["shop"] = &logstore.NoStoreError{Env: "shop", Reason: "turn on the plugin logs"}
	s := New()
	if _, err := s.Usage(context.Background()); !errors.Is(err, logstore.ErrUnavailable) {
		t.Errorf("a call with no environment: %v", err)
	}
	k := logstore.Key{Env: "shop", Machine: "a"}
	if _, err := s.Query(context.Background(), k, logstore.Query{}); !errors.Is(err, logstore.ErrUnavailable) {
		t.Errorf("before the daemon has the plugins: %v", err)
	}
	s.Bind(f)
	var ns *logstore.NoStoreError
	_, err := s.Query(context.Background(), k, logstore.Query{})
	if !errors.Is(err, logstore.ErrUnavailable) || !errors.As(err, &ns) || ns.Reason != "turn on the plugin logs" {
		t.Errorf("a query: %v", err)
	}
	if _, err := s.UsageOf(context.Background(), "shop"); !errors.Is(err, logstore.ErrUnavailable) {
		t.Errorf("usage of the environment: %v", err)
	}
	if err := s.IngestTelemetry(context.Background(), k, 'T', []byte("x")); err == nil {
		t.Error("the daemon ingested telemetry")
	}
}

// Reads wake a stopped store; what a status shows and what the journal writes do not.
func TestOnlyReadsWakeAStoppedStore(t *testing.T) {
	f := newFake()
	s := New()
	s.Bind(f)
	ctx := context.Background()
	k := logstore.Key{Env: "shop", Machine: "a"}
	now := time.Now().UTC()
	if _, _, err := s.Append(ctx, k, []api.LogRecord{{Kind: api.LogKindEntry, Time: now, ReceivedAt: now, Message: "x"}}, nil); err != nil {
		t.Fatal(err)
	}
	f.asleep["shop"] = true
	if _, err := s.MachineUsage(ctx, k); !logstore.Asleep(err) {
		t.Errorf("a status woke it, or said something else: %v", err)
	}
	if _, _, err := s.Append(ctx, k, nil, &logstore.Checkpoint{Cursor: "c"}); !logstore.Asleep(err) {
		t.Errorf("an append woke it: %v", err)
	}
	if len(f.waking) != 0 {
		t.Fatalf("woken by %v", f.waking)
	}
	p, err := s.Query(ctx, k, logstore.Query{})
	if err != nil || len(p.Records) != 1 || len(f.waking) != 1 {
		t.Errorf("a read: %+v %v, woken %v", p, err, f.waking)
	}
}

func TestForgetIsATombstoneAndCloseStops(t *testing.T) {
	f := newFake()
	s := New()
	s.Bind(f)
	k := logstore.Key{Env: "shop", Machine: "a"}
	s.Forget(context.Background(), k)
	if len(f.forgot) != 1 || f.forgot[0] != k {
		t.Errorf("%v", f.forgot)
	}
	_ = s.Close()
	if _, err := s.Query(context.Background(), k, logstore.Query{}); !errors.Is(err, logstore.ErrClosed) {
		t.Errorf("after close: %v", err)
	}
}
