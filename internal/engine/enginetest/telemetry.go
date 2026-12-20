package enginetest

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/otlpintake"
)

var _ engine.Telemetry = (*Fake)(nil)

// The fake's telemetry is a model of the guest agent's receiver and of the daemon taking it in: WriteOTLP gives it
// the body of an OTLP/HTTP request as an application in the machine would send it, and it goes through the same
// checks and limits (package otlpintake) as the real engine's, into the store, when telemetry is on for the machine
// and the machine runs (an application that sends to a machine with telemetry off finds nothing listening, so
// WriteOTLP says so).

type fakeTel struct {
	mu     sync.Mutex
	choice *bool
	in     *otlpintake.Intake
	lastAt time.Time
	store  int64
}

func (f *Fake) telOf(env, machine string) *fakeTel {
	f.tmu.Lock()
	defer f.tmu.Unlock()
	k := env + "/" + machine
	t := f.tl[k]
	if t == nil {
		t = &fakeTel{in: otlpintake.New(env, machine, f.now)}
		f.tl[k] = t
	}
	return t
}

func (f *Fake) telFor(env, machine string) (*fakeTel, error) {
	f.mu.Lock()
	_, _, err := f.machine(env, machine)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.telOf(env, machine), nil
}

func (f *Fake) telEffective(env, machine string, t *fakeTel) (bool, api.LogSource) {
	t.mu.Lock()
	c := t.choice
	t.mu.Unlock()
	if c != nil {
		return *c, api.LogSourcePerson
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if e := f.envs[env]; e != nil {
		if ms, ok := machineSpec(e, machine); ok && ms.Telemetry != nil {
			return *ms.Telemetry, api.LogSourceProject
		}
	}
	return false, api.LogSourceDefault
}

// ErrNothingListens is what WriteOTLP says when the machine has telemetry off or does not run: the connection of the
// application would be refused.
var ErrNothingListens = errors.New("connection refused: nothing listens on 127.0.0.1:4318 in the machine")

// WriteOTLP delivers an OTLP/HTTP request (signal 'L', 'T' or 'M') as an application in the machine sends it.
func (f *Fake) WriteOTLP(env, machine string, signal byte, isJSON bool, body []byte) error {
	t, err := f.telFor(env, machine)
	if err != nil {
		return err
	}
	if on, _ := f.telEffective(env, machine, t); !on || !f.machineRunning(env, machine) {
		return ErrNothingListens
	}
	res, err := t.in.Take(signal, isJSON, body)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.lastAt = f.now()
	t.mu.Unlock()
	k := logstore.Key{Env: env, Machine: machine}
	ctx := context.Background()
	switch signal {
	case otlpintake.Logs:
		if len(res.Logs) == 0 {
			return nil
		}
		kept, notKept, err := f.lstore.Append(ctx, k, res.Logs, nil)
		t.mu.Lock()
		t.store += int64(notKept)
		if err != nil {
			t.store += int64(len(res.Logs))
		}
		t.mu.Unlock()
		f.lhub.Publish(k, kept)
	default:
		tel, ok := f.lstore.(logstore.Telemetry)
		if res.Data == nil || !ok {
			return nil
		}
		if err := tel.IngestTelemetry(ctx, k, signal, res.Data); err != nil {
			t.mu.Lock()
			t.store += int64(res.Items)
			t.mu.Unlock()
		}
	}
	return nil
}

func (f *Fake) telStatus(ctx context.Context, env, machine string, t *fakeTel) api.TelemetryStatus {
	on, src := f.telEffective(env, machine, t)
	st := api.TelemetryStatus{Machine: api.Name(machine), Enabled: on, Source: src, State: api.TelemetryOff}
	if !on {
		return st
	}
	st.State = api.TelemetryListening
	st.Listen = []string{"127.0.0.1:4318"}
	if !f.machineRunning(env, machine) {
		st.State, st.Reason, st.Listen = api.TelemetryWaiting, "the machine is not running", nil
	}
	totals, d, _ := t.in.Snapshot()
	st.Taken = totals
	t.mu.Lock()
	if !t.lastAt.IsZero() {
		a := t.lastAt
		st.LastAt = &a
	}
	d.Store = t.store
	t.mu.Unlock()
	if !d.Zero() || d.Skewed != 0 {
		st.Dropped = &d
	}
	return st
}

func (f *Fake) telStore() (logstore.Telemetry, error) {
	if t, ok := f.lstore.(logstore.Telemetry); ok {
		return t, nil
	}
	return nil, engine.Unsupported("the log store of this daemon keeps no traces and metrics")
}

// MachineTelemetryStatus implements engine.Telemetry.
func (f *Fake) MachineTelemetryStatus(ctx context.Context, env, machine string) (api.TelemetryStatus, error) {
	t, err := f.telFor(env, machine)
	if err != nil {
		return api.TelemetryStatus{}, err
	}
	return f.telStatus(ctx, env, machine, t), nil
}

// SetMachineTelemetry implements engine.Telemetry.
func (f *Fake) SetMachineTelemetry(ctx context.Context, env, machine string, s api.TelemetrySettings) (api.TelemetryStatus, error) {
	t, err := f.telFor(env, machine)
	if err != nil {
		return api.TelemetryStatus{}, err
	}
	t.mu.Lock()
	t.choice = nil
	if s.Enabled != nil {
		on := *s.Enabled
		t.choice = &on
	}
	t.mu.Unlock()
	return f.telStatus(ctx, env, machine, t), nil
}

// SearchTraces implements engine.Telemetry.
func (f *Fake) SearchTraces(ctx context.Context, env, machine string, q logstore.TraceQuery) (api.TracePage, error) {
	if _, err := f.telFor(env, machine); err != nil {
		return api.TracePage{}, err
	}
	tel, err := f.telStore()
	if err != nil {
		return api.TracePage{}, err
	}
	if q.Limit > api.TelemetryMaxTraceLimit {
		return api.TracePage{}, engine.Invalid(api.FieldErrors{{Pointer: "/limit", Reason: "at most 500"}}, "limit is at most %d", api.TelemetryMaxTraceLimit)
	}
	return tel.SearchTraces(ctx, logstore.Key{Env: env, Machine: machine}, q)
}

// GetTrace implements engine.Telemetry.
func (f *Fake) GetTrace(ctx context.Context, env, machine, id string) (api.Trace, error) {
	if _, err := f.telFor(env, machine); err != nil {
		return api.Trace{}, err
	}
	tel, err := f.telStore()
	if err != nil {
		return api.Trace{}, err
	}
	tr, err := tel.GetTrace(ctx, logstore.Key{Env: env, Machine: machine}, id)
	if err == nil && len(tr.Spans) == 0 {
		return api.Trace{}, engine.NotFound("no trace %s is kept for the machine %s", id, machine)
	}
	return tr, err
}

// ListMachineMetrics implements engine.Telemetry.
func (f *Fake) ListMachineMetrics(ctx context.Context, env, machine string) (api.AppMetricList, error) {
	if _, err := f.telFor(env, machine); err != nil {
		return api.AppMetricList{}, err
	}
	tel, err := f.telStore()
	if err != nil {
		return api.AppMetricList{}, err
	}
	return tel.ListMetrics(ctx, logstore.Key{Env: env, Machine: machine})
}

// QueryMachineMetric implements engine.Telemetry.
func (f *Fake) QueryMachineMetric(ctx context.Context, env, machine string, q logstore.MetricQuery) (api.AppMetricRange, error) {
	if _, err := f.telFor(env, machine); err != nil {
		return api.AppMetricRange{}, err
	}
	tel, err := f.telStore()
	if err != nil {
		return api.AppMetricRange{}, err
	}
	if q.Until.IsZero() {
		q.Until = f.now()
	}
	if q.Since.IsZero() {
		q.Since = q.Until.Add(-time.Hour)
	}
	return tel.QueryMetric(ctx, logstore.Key{Env: env, Machine: machine}, q)
}

func (f *Fake) forgetTelemetry(env, machine string) {
	f.tmu.Lock()
	delete(f.tl, env+"/"+machine)
	f.tmu.Unlock()
}

func (f *Fake) applyTelemetrySpec(env, machine string, spec api.MachineSpec) {
	if spec.Telemetry == nil {
		return
	}
	t := f.telOf(env, machine)
	t.mu.Lock()
	t.choice = nil
	t.mu.Unlock()
}
