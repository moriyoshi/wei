// Package pluginstore is the daemon's log store since the IMBH plugin: it keeps nothing. Each call is carried to the plugin that is the store of the call's
// environment, as one request of the store protocol (internal/logstore/remote) through the plugin service, which starts a stopped store for a person's read
// (`reads_while_stopped`) and answers `*logstore.NoStoreError` while the environment has no store turned on.
//
// It is `logs.store: plugin`, the default.
package pluginstore

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
)

func init() {
	logstore.Register("plugin", func(logstore.OpenOptions) (logstore.Store, error) { return New(), nil })
}

// Caller is what the plugin service gives the store: the carrying of a request, and the forgetting of a machine.
type Caller interface {
	// StoreCall carries one request to the environment's store plugin. machine is the machine the call is about ("" for none); wake lets it start a stopped store.
	StoreCall(ctx context.Context, env, machine string, wake bool, body []byte) ([]byte, error)
	// Forget has the environment's stores delete a machine's records when they can (a tombstone; it returns at once).
	Forget(env, machine string)
	// HasStore says whether the environment has a store plugin turned on.
	HasStore(env string) bool
}

// Store is the routing store.
type Store struct {
	c      atomic.Pointer[callerBox]
	closed atomic.Bool
}

type callerBox struct{ Caller }

var (
	_ logstore.Store     = (*Store)(nil)
	_ logstore.Telemetry = (*Store)(nil)
	_ logstore.EnvUsage  = (*Store)(nil)
	_ logstore.Forgetter = (*Store)(nil)
)

// New makes the store; calls fail with "the log store is starting" until Bind gives it the plugin service (which is made after the engine that holds the store).
func New() *Store { return &Store{} }

// Bind gives the store its caller.
func (s *Store) Bind(c Caller) { s.c.Store(&callerBox{c}) }

func (s *Store) caller() (Caller, error) {
	if s.closed.Load() {
		return nil, logstore.ErrClosed
	}
	b := s.c.Load()
	if b == nil {
		return nil, &logstore.NoStoreError{Reason: "the daemon is starting: the log store is not reachable yet"}
	}
	return b.Caller, nil
}

// client makes the protocol's client for one call.
func (s *Store) client(env, machine string, wake bool) (*remote.Client, error) {
	c, err := s.caller()
	if err != nil {
		return nil, err
	}
	return remote.NewClient(func(ctx context.Context, req remote.Request) (remote.Response, error) {
		body, err := marshal(req)
		if err != nil {
			return remote.Response{}, err
		}
		out, err := c.StoreCall(ctx, env, machine, wake, body)
		if err != nil {
			return remote.Response{}, err
		}
		return unmarshal(out)
	}), nil
}

// ErrNoEnvironment is what a call that names no environment gets: a plugin's store is the environment's.
var ErrNoEnvironment = &logstore.NoStoreError{Reason: "the log store is kept for each environment: this call names none"}

// Append implements logstore.Store: the journal's records, checked again by the plugin. It never wakes a stopped store (a stopped store is an environment with
// no running machine, which has nothing to write).
func (s *Store) Append(ctx context.Context, k logstore.Key, recs []api.LogRecord, cp *logstore.Checkpoint) ([]api.LogRecord, int, error) {
	c, err := s.client(k.Env, k.Machine, false)
	if err != nil {
		return nil, 0, err
	}
	return c.Append(ctx, k, recs, cp)
}

// Checkpoint implements logstore.Store.
func (s *Store) Checkpoint(ctx context.Context, k logstore.Key) (logstore.Checkpoint, bool, error) {
	c, err := s.client(k.Env, k.Machine, false)
	if err != nil {
		return logstore.Checkpoint{}, false, err
	}
	return c.Checkpoint(ctx, k)
}

// Query implements logstore.Store: a read, which starts a stopped store.
func (s *Store) Query(ctx context.Context, k logstore.Key, q logstore.Query) (logstore.Page, error) {
	c, err := s.client(k.Env, "", true)
	if err != nil {
		return logstore.Page{}, err
	}
	return c.Query(ctx, k, q)
}

// DeleteMachine implements logstore.Store: a person's `observe logs --delete`, which starts a stopped store.
func (s *Store) DeleteMachine(ctx context.Context, k logstore.Key) (logstore.Deleted, error) {
	c, err := s.client(k.Env, "", true)
	if err != nil {
		return logstore.Deleted{}, err
	}
	return c.DeleteMachine(ctx, k)
}

// MachineUsage implements logstore.Store. It is what a status shows, and does not start a stopped store.
func (s *Store) MachineUsage(ctx context.Context, k logstore.Key) (logstore.MachineUsage, error) {
	c, err := s.client(k.Env, "", false)
	if err != nil {
		return logstore.MachineUsage{}, err
	}
	return c.MachineUsage(ctx, k)
}

// Usage implements logstore.Store: there is no store of the host to ask.
func (s *Store) Usage(context.Context) (api.LogStoreUsage, error) {
	return api.LogStoreUsage{}, ErrNoEnvironment
}

// UsageOf implements logstore.EnvUsage.
func (s *Store) UsageOf(ctx context.Context, env string) (api.LogStoreUsage, error) {
	c, err := s.client(env, "", false)
	if err != nil {
		return api.LogStoreUsage{}, err
	}
	return c.Usage(ctx)
}

// Forget implements logstore.Forgetter: a tombstone, which the plugin service keeps until the store has deleted the machine's records.
func (s *Store) Forget(_ context.Context, k logstore.Key) {
	if c, err := s.caller(); err == nil {
		c.Forget(k.Env, k.Machine)
	}
}

// Close implements logstore.Store.
func (s *Store) Close() error {
	s.closed.Store(true)
	return nil
}

// Reason implements logstore.Describer for a call that has no error to describe.
func (s *Store) Reason() string {
	if s.c.Load() == nil {
		return "the daemon is starting: the log store is not reachable yet"
	}
	return ""
}

// ---- Telemetry ----

// IngestTelemetry implements logstore.Telemetry: telemetry is delivered to the plugin by the router, which the plugin checks; the daemon never ingests.
func (s *Store) IngestTelemetry(context.Context, logstore.Key, byte, []byte) error {
	return errors.New("the daemon does not keep telemetry: the router delivers it to the log store plugin")
}

// SearchTraces implements logstore.Telemetry.
func (s *Store) SearchTraces(ctx context.Context, k logstore.Key, q logstore.TraceQuery) (api.TracePage, error) {
	c, err := s.client(k.Env, "", true)
	if err != nil {
		return api.TracePage{}, err
	}
	return c.SearchTraces(ctx, k, q)
}

// GetTrace implements logstore.Telemetry.
func (s *Store) GetTrace(ctx context.Context, k logstore.Key, id string) (api.Trace, error) {
	c, err := s.client(k.Env, "", true)
	if err != nil {
		return api.Trace{}, err
	}
	return c.GetTrace(ctx, k, id)
}

// ListMetrics implements logstore.Telemetry.
func (s *Store) ListMetrics(ctx context.Context, k logstore.Key) (api.AppMetricList, error) {
	c, err := s.client(k.Env, "", true)
	if err != nil {
		return api.AppMetricList{}, err
	}
	return c.ListMetrics(ctx, k)
}

// QueryMetric implements logstore.Telemetry.
func (s *Store) QueryMetric(ctx context.Context, k logstore.Key, q logstore.MetricQuery) (api.AppMetricRange, error) {
	c, err := s.client(k.Env, "", true)
	if err != nil {
		return api.AppMetricRange{}, err
	}
	return c.QueryMetric(ctx, k, q)
}

// TelemetryUsage implements logstore.Telemetry (what a status shows: it does not start a stopped store).
func (s *Store) TelemetryUsage(ctx context.Context, k logstore.Key) (int64, error) {
	c, err := s.client(k.Env, "", false)
	if err != nil {
		return 0, err
	}
	return c.TelemetryUsage(ctx, k)
}

// Describe is the words for an error of the store (an empty string for one that is not about its being unavailable).
func Describe(err error) string {
	var ns *logstore.NoStoreError
	if errors.As(err, &ns) {
		return ns.Reason
	}
	if errors.Is(err, logstore.ErrUnavailable) {
		return strings.TrimSpace(err.Error())
	}
	return ""
}
