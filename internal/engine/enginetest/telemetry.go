package enginetest

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/obi"
	"github.com/moriyoshi/wei/internal/otlpintake"
	"github.com/moriyoshi/wei/internal/otlprouter"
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
	// ebpf is a person's choice about eBPF tracing (OBI); ebpfUnsupported, when set, is why the machine can't run it (SetOBIUnsupported).
	ebpf            *bool
	ebpfUnsupported string
	in              *otlpintake.Intake
	lastAt          time.Time
	store           int64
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

// SetOTLPRouter gives the fake the daemon's router of OpenTelemetry (internal/otlprouter): every request WriteOTLP takes goes to the sink plugins that
// serve the machine, unread, as the real engine's does.
func (f *Fake) SetOTLPRouter(r *otlprouter.Router) { f.otlp.Store(r) }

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
	// To the sinks first and unread, as the real engine does: what the guest sent is theirs to judge, and the daemon's own store (the fake always has
	// one) is the only reader of it here.
	if r := f.otlp.Load(); r != nil {
		r.Submit(env, machine, "otlp", otlprouter.Signal(signal), isJSON, body)
	}
	if _, routed := f.lstore.(logstore.EnvUsage); routed {
		// The log store is the plugin of the environment, which is a sink too and is the one that parses (the daemon decodes nothing): only the count of what
		// was taken is the fake's.
		t.mu.Lock()
		t.lastAt = f.now()
		t.mu.Unlock()
		return nil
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
	st := api.TelemetryStatus{Machine: api.Name(machine), Enabled: on, Source: src, State: api.TelemetryOff, Ebpf: f.ebpfStatus(env, machine, t)}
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
	if r := f.otlp.Load(); r != nil {
		d.Limited = r.Limited(env, machine)
		st.Sinks = r.MachineStats(env, machine)
	}
	if !d.Zero() || d.Skewed != 0 {
		st.Dropped = &d
	}
	return st
}

// ebpfEffective is the value in force for the machine's eBPF tracing: a person's choice, else the spec's `telemetry_ebpf`, else off.
func (f *Fake) ebpfEffective(env, machine string, t *fakeTel) (bool, api.LogSource) {
	t.mu.Lock()
	c := t.ebpf
	t.mu.Unlock()
	if c != nil {
		return *c, api.LogSourcePerson
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if e := f.envs[env]; e != nil {
		if ms, ok := machineSpec(e, machine); ok && ms.TelemetryEbpf != nil {
			return *ms.TelemetryEbpf, api.LogSourceProject
		}
	}
	return false, api.LogSourceDefault
}

// ebpfStatus is the model of the real engine's status of OBI: it traces while the machine runs, telemetry is on and nothing says it can't.
func (f *Fake) ebpfStatus(env, machine string, t *fakeTel) *api.TelemetryEbpf {
	on, src := f.ebpfEffective(env, machine, t)
	e := &api.TelemetryEbpf{Enabled: on, Source: src, State: api.TelemetryEbpfOff}
	if !on {
		return e
	}
	f.mu.Lock()
	mode := api.TelemetryEbpfContainer
	if x := f.envs[env]; x != nil {
		if ms, ok := machineSpec(x, machine); ok && ms.Type == api.MachineVM {
			mode = api.TelemetryEbpfVM
		}
	}
	f.mu.Unlock()
	e.Mode, e.Version = mode, obi.Version
	t.mu.Lock()
	unsupported := t.ebpfUnsupported
	t.mu.Unlock()
	telOn, _ := f.telEffective(env, machine, t)
	switch {
	case unsupported != "":
		e.State, e.Reason = api.TelemetryEbpfUnsupported, unsupported
	case !telOn:
		e.State, e.Reason = api.TelemetryEbpfWaiting, "telemetry is off for this machine: turn it on first"
	case !f.machineRunning(env, machine):
		e.State, e.Reason = api.TelemetryEbpfWaiting, "the machine is not running"
	default:
		e.State = api.TelemetryEbpfTracing
		now := f.now()
		e.Since = &now
	}
	return e
}

// SetOBIInstalled says whether the optional package wei-obi is on this (pretended) computer: it is, until a test says it is not, and then turning eBPF
// tracing on is refused with api.CodeObiNotInstalled, naming the package.
func (f *Fake) SetOBIInstalled(installed bool) { f.obiMissing.Store(!installed) }

// SetOBIUnsupported makes the machine say that it can't run OBI, with this reason (an old kernel, say); "" takes it back.
func (f *Fake) SetOBIUnsupported(env, machine, reason string) error {
	t, err := f.telFor(env, machine)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.ebpfUnsupported = reason
	t.mu.Unlock()
	return nil
}

// WriteOBI delivers an OTLP/HTTP request (signal 'T' or 'M') as OBI would export it for the machine: to the sinks, unread, through the router, as the real
// engine's does. Nothing listens unless eBPF tracing is on for the machine and it traces.
func (f *Fake) WriteOBI(env, machine string, signal byte, isJSON bool, body []byte) error {
	t, err := f.telFor(env, machine)
	if err != nil {
		return err
	}
	if e := f.ebpfStatus(env, machine, t); e.State != api.TelemetryEbpfTracing {
		return ErrNothingListens
	}
	if r := f.otlp.Load(); r != nil {
		r.Submit(env, machine, "otlp", otlprouter.Signal(signal), isJSON, body)
	}
	t.mu.Lock()
	t.lastAt = f.now()
	t.mu.Unlock()
	return nil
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

// SetMachineTelemetryEbpf implements engine.Telemetry.
func (f *Fake) SetMachineTelemetryEbpf(ctx context.Context, env, machine string, s api.TelemetrySettings) (api.TelemetryStatus, error) {
	t, err := f.telFor(env, machine)
	if err != nil {
		return api.TelemetryStatus{}, err
	}
	if s.Enabled != nil && *s.Enabled {
		if on, _ := f.telEffective(env, machine, t); !on {
			return api.TelemetryStatus{}, engine.Invalid(api.FieldErrors{{Pointer: "/enabled", Reason: "telemetry is off for this machine: turn it on first"}}, "eBPF tracing needs telemetry: turn telemetry on for the machine first")
		}
	}
	if s.Enabled != nil && *s.Enabled && f.obiMissing.Load() {
		return api.TelemetryStatus{}, engine.ConflictCode(api.CodeObiNotInstalled, "eBPF tracing needs OBI, which is not on this computer: install the wei-obi package (apt install wei-obi)")
	}
	t.mu.Lock()
	t.ebpf = nil
	if s.Enabled != nil {
		on := *s.Enabled
		t.ebpf = &on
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
	pg, err := tel.SearchTraces(ctx, logstore.Key{Env: env, Machine: machine}, q)
	return pg, storeErr(err)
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
	return tr, storeErr(err)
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
	l, err := tel.ListMetrics(ctx, logstore.Key{Env: env, Machine: machine})
	return l, storeErr(err)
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
	r, err := tel.QueryMetric(ctx, logstore.Key{Env: env, Machine: machine}, q)
	return r, storeErr(err)
}

func (f *Fake) forgetTelemetry(env, machine string) {
	f.tmu.Lock()
	delete(f.tl, env+"/"+machine)
	f.tmu.Unlock()
}

func (f *Fake) applyTelemetrySpec(env, machine string, spec api.MachineSpec) {
	if spec.Telemetry == nil && spec.TelemetryEbpf == nil {
		return
	}
	t := f.telOf(env, machine)
	t.mu.Lock()
	if spec.Telemetry != nil {
		t.choice = nil
	}
	if spec.TelemetryEbpf != nil {
		t.ebpf = nil
	}
	t.mu.Unlock()
}
