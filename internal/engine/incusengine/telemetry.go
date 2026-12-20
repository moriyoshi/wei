package incusengine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/logintake"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/otlpintake"
	"github.com/moriyoshi/wei/internal/state"
)

// Telemetry of machines (.agents/docs/design/observability.md, step 3). For each machine whose telemetry is on and
// that runs, one receiver holds a stream to the guest agent (host.Client.OpenOTLP), which listens for OTLP/HTTP on
// the machine's loopback for as long as the stream is open. What it hands over is decoded and checked by
// otlpintake (a guest is not trusted), and kept: logs as records of the machine's log (source "otlp"), traces and
// metrics in the same store.
//
// Whether telemetry is on: a person's choice (beside the stored spec), else the spec's `telemetry`, else off. Nothing
// listens in a machine that has it off.

var (
	telReconcileEvery = 3 * time.Second
	telBackoffMin     = time.Second
	telBackoffMax     = 30 * time.Second
	telRetryUnsup     = 2 * time.Minute
)

func telUnsupportedErr() error {
	return engine.Unsupported("this daemon does not keep logs, traces and metrics: logs.store is off in its configuration (set it to auto, the default, and install the package wei-logs: see telemetry.md)")
}

var _ engine.Telemetry = (*Engine)(nil)

// telRun is what is known of receiving for one machine; it lives as long as telemetry is on for it.
type telRun struct {
	mu     sync.Mutex
	state  api.TelemetryState
	reason string
	listen []string
	agent  api.TelemetryDropped // the agent's refusals, since the daemon began
	store  int64                // items the store would not take
	in     *otlpintake.Intake
	lastAt time.Time
}

type telFollower struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type telMgr struct {
	e    *Engine
	lm   *logMgr
	tel  logstore.Telemetry // nil: the store keeps no traces and metrics
	now  func() time.Time
	mu   sync.Mutex
	fol  map[logstore.Key]*telFollower
	runs map[logstore.Key]*telRun
	kick chan struct{}
}

func newTelMgr(e *Engine, lm *logMgr) *telMgr {
	t, _ := lm.store.(logstore.Telemetry)
	return &telMgr{e: e, lm: lm, tel: t, now: time.Now, fol: map[logstore.Key]*telFollower{}, runs: map[logstore.Key]*telRun{}, kick: make(chan struct{}, 1)}
}

func (m *telMgr) poke() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

func (m *telMgr) loop() {
	t := time.NewTicker(telReconcileEvery)
	defer t.Stop()
	for {
		m.reconcile()
		select {
		case <-m.e.ctx.Done():
			m.stopAll()
			return
		case <-t.C:
		case <-m.kick:
		}
	}
}

func (m *telMgr) stopAll() {
	m.mu.Lock()
	fs := make([]*telFollower, 0, len(m.fol))
	for _, f := range m.fol {
		fs = append(fs, f)
	}
	m.fol = map[logstore.Key]*telFollower{}
	m.mu.Unlock()
	for _, f := range fs {
		f.cancel()
	}
	for _, f := range fs {
		<-f.done
	}
}

type telSetting struct {
	on     bool
	source api.LogSource
}

func (m *telMgr) settingOf(stored state.StoredSpec, machineName string) telSetting {
	var spec *bool
	for _, ms := range stored.Spec.Machines {
		if string(ms.Name) == machineName {
			spec = ms.Telemetry
		}
	}
	if c := stored.Choices[machineName]; c.Telemetry != nil {
		return telSetting{on: *c.Telemetry, source: api.LogSourcePerson}
	}
	if spec != nil {
		return telSetting{on: *spec, source: api.LogSourceProject}
	}
	return telSetting{source: api.LogSourceDefault}
}

func (m *telMgr) setting(env, machineName string) (telSetting, error) {
	stored, err := m.e.o.Store.GetSpec(env)
	if err != nil {
		return telSetting{}, err
	}
	return m.settingOf(stored, machineName), nil
}

func (m *telMgr) runOf(k logstore.Key) *telRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[k]
	if r == nil {
		r = &telRun{state: api.TelemetryWaiting, in: otlpintake.New(k.Env, k.Machine, m.now)}
		m.runs[k] = r
	}
	return r
}

func (r *telRun) set(st api.TelemetryState, reason string) {
	r.mu.Lock()
	r.state, r.reason = st, reason
	if st != api.TelemetryListening {
		r.listen = nil
	}
	r.mu.Unlock()
}

func (m *telMgr) reconcile() {
	cands := m.lm.candidates()
	specs := map[string]state.StoredSpec{}
	want := map[logstore.Key]logCand{}
	for _, c := range cands {
		sp, ok := specs[c.key.Env]
		if !ok {
			var err error
			if sp, err = m.e.o.Store.GetSpec(c.key.Env); err != nil {
				specs[c.key.Env] = state.StoredSpec{}
				continue
			}
			specs[c.key.Env] = sp
		}
		if sp.Name == "" {
			continue
		}
		if m.settingOf(sp, c.key.Machine).on {
			want[c.key] = c
		}
	}
	m.mu.Lock()
	for k, f := range m.fol {
		if c, ok := want[k]; !ok || !c.running || c.windows {
			f.cancel()
			delete(m.fol, k)
		}
	}
	for k := range m.runs {
		if _, ok := want[k]; !ok {
			delete(m.runs, k)
		}
	}
	m.mu.Unlock()
	for k, c := range want {
		run := m.runOf(k)
		switch {
		case m.tel == nil:
			run.set(api.TelemetryUnsupported, "the log store of this daemon keeps no traces and metrics")
			continue
		case c.windows:
			run.set(api.TelemetryUnsupported, "OTLP is not supported in Windows machines yet")
			continue
		case !c.running:
			run.set(api.TelemetryWaiting, "the machine is not running")
			continue
		}
		m.mu.Lock()
		if _, have := m.fol[k]; !have {
			ctx, cancel := context.WithCancel(m.e.ctx)
			f := &telFollower{cancel: cancel, done: make(chan struct{})}
			m.fol[k] = f
			m.e.wg.Add(1)
			go func() {
				defer m.e.wg.Done()
				defer close(f.done)
				m.follow(ctx, c, run)
			}()
		}
		m.mu.Unlock()
	}
}

func (m *telMgr) follow(ctx context.Context, c logCand, run *telRun) {
	backoff := telBackoffMin
	for ctx.Err() == nil {
		wait, err := m.session(ctx, c, run)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.e.log.Debug("telemetry of a machine", "environment", c.key.Env, "machine", c.key.Machine, "error", err)
		}
		if wait > 0 {
			backoff = telBackoffMin
		} else {
			wait = backoff
			backoff = min(backoff*2, telBackoffMax)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (m *telMgr) session(ctx context.Context, c logCand, run *telRun) (time.Duration, error) {
	k := c.key
	if lv := m.e.Leaving(k.Env, k.Machine); lv != engine.NotLeaving {
		run.set(api.TelemetryWaiting, "the machine is stopping, restarting, or its agent is being replaced")
		return time.Second, nil
	}
	oa, ok := m.e.o.Agents.Client(c.inst).(incus.OTLPAgent)
	if !ok {
		run.set(api.TelemetryUnsupported, "this machine's guest agent can't receive OTLP")
		return telRetryUnsup, nil
	}
	conn, err := oa.OpenOTLP(ctx, agentapi.OTLPOpen{})
	if err != nil {
		if errors.Is(err, host.ErrOTLPUnsupported) {
			run.set(api.TelemetryUnsupported, logintake.Label(err.Error(), 400))
			return telRetryUnsup, err
		}
		run.set(api.TelemetryWaiting, "the machine's guest agent can't be reached: "+logintake.Label(err.Error(), 300))
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	return m.pump(ctx, k, run, conn)
}

func (m *telMgr) pump(ctx context.Context, k logstore.Key, run *telRun, conn host.OTLPStream) (time.Duration, error) {
	got := false
	for {
		typ, flags, payload, err := conn.Next()
		if err != nil {
			if ctx.Err() != nil {
				return 0, nil
			}
			run.set(api.TelemetryWaiting, "the stream to the guest agent ended: "+logintake.Label(err.Error(), 200))
			if got {
				return time.Second, err
			}
			return 0, err
		}
		got = true
		switch typ {
		case agentapi.OTLPFrameHello:
			var h agentapi.OTLPHello
			if json.Unmarshal(payload, &h) == nil {
				run.mu.Lock()
				run.state, run.reason = api.TelemetryListening, ""
				for _, l := range h.Listen {
					run.listen = append(run.listen, logintake.Label(l, 64))
				}
				run.mu.Unlock()
			}
		case agentapi.OTLPFrameState:
			var s agentapi.OTLPState
			if json.Unmarshal(payload, &s) == nil {
				run.set(api.TelemetryFailing, logintake.Label(s.Reason, 400))
			}
			return telRetryUnsup, nil
		case agentapi.OTLPFrameDrops:
			var d agentapi.OTLPDrops
			if json.Unmarshal(payload, &d) == nil {
				run.mu.Lock()
				run.agent.Rate += d.Rate
				run.agent.Queue += d.Queue
				run.agent.Size += d.Size
				run.agent.Format += d.Format
				run.agent.Busy += d.Busy
				run.mu.Unlock()
			}
		case agentapi.OTLPFrameLogs, agentapi.OTLPFrameTraces, agentapi.OTLPFrameMetrics:
			m.take(ctx, k, run, typ, flags&agentapi.OTLPFlagJSON != 0, payload)
		default:
			// a type this daemon does not know: ignored, so that a newer agent can say more
		}
	}
}

func (m *telMgr) take(ctx context.Context, k logstore.Key, run *telRun, typ byte, isJSON bool, body []byte) {
	res, err := run.in.Take(typ, isJSON, body)
	if err != nil {
		return
	}
	run.mu.Lock()
	run.lastAt = m.now()
	run.mu.Unlock()
	switch typ {
	case otlpintake.Logs:
		if len(res.Logs) == 0 {
			return
		}
		kept, notKept, err := m.lm.store.Append(ctx, k, res.Logs, nil)
		if err != nil || notKept > 0 {
			n := int64(len(res.Logs))
			if err == nil {
				n = int64(notKept)
			}
			run.mu.Lock()
			run.store += n
			run.mu.Unlock()
			if err != nil && ctx.Err() == nil {
				m.e.log.Debug("could not keep the logs OTLP brought", "environment", k.Env, "machine", k.Machine, "error", err)
			}
		}
		if len(kept) > 0 {
			m.lm.hub.Publish(k, kept)
		}
	default:
		if res.Data == nil || m.tel == nil {
			return
		}
		if err := m.tel.IngestTelemetry(ctx, k, typ, res.Data); err != nil {
			run.mu.Lock()
			run.store += int64(res.Items)
			run.mu.Unlock()
			if ctx.Err() == nil {
				m.e.log.Debug("could not keep the telemetry OTLP brought", "environment", k.Env, "machine", k.Machine, "error", err)
			}
		}
	}
}

// ---- API ----

func (e *Engine) telKey(env, name string) (logstore.Key, error) {
	if e.tel == nil {
		return logstore.Key{}, telUnsupportedErr()
	}
	if _, err := e.machineRef(env, name); err != nil {
		return logstore.Key{}, err
	}
	return logstore.Key{Env: env, Machine: name}, nil
}

// telStore is the store for reading traces and metrics, or the error to give.
func (e *Engine) telStore(env, name string) (logstore.Key, logstore.Telemetry, error) {
	k, err := e.telKey(env, name)
	if err != nil {
		return k, nil, err
	}
	if e.tel.tel == nil {
		return k, nil, engine.Unsupported("the log store of this daemon keeps no traces and metrics (see telemetry.md)")
	}
	return k, e.tel.tel, nil
}

func (m *telMgr) storeErr(err error) error {
	if errors.Is(err, logstore.ErrNoTelemetry) {
		return engine.Unsupported("the program that keeps the logs is too old to keep traces and metrics: update the package wei-logs")
	}
	return m.lm.storeErr(err)
}

func (m *telMgr) status(ctx context.Context, env, name string) (api.TelemetryStatus, error) {
	set, err := m.setting(env, name)
	if err != nil {
		return api.TelemetryStatus{}, err
	}
	k := logstore.Key{Env: env, Machine: name}
	st := api.TelemetryStatus{Machine: api.Name(name), Enabled: set.on, Source: set.source, State: api.TelemetryOff}
	if m.tel != nil {
		if n, err := m.tel.TelemetryUsage(ctx, k); err == nil {
			st.StoreBytes = n
		}
	}
	if !set.on {
		return st, nil
	}
	m.mu.Lock()
	run := m.runs[k]
	m.mu.Unlock()
	st.State, st.Reason = api.TelemetryWaiting, "not followed yet"
	if run == nil {
		return st, nil
	}
	run.mu.Lock()
	st.State, st.Reason = run.state, run.reason
	st.Listen = append([]string(nil), run.listen...)
	if !run.lastAt.IsZero() {
		t := run.lastAt
		st.LastAt = &t
	}
	agent, store := run.agent, run.store
	run.mu.Unlock()
	totals, d, _ := run.in.Snapshot()
	st.Taken = totals
	d.Rate, d.Queue, d.Size, d.Format, d.Busy = agent.Rate, agent.Queue, agent.Size, agent.Format, agent.Busy
	d.Store = store
	if !d.Zero() || d.Skewed != 0 {
		st.Dropped = &d
	}
	if st.State == api.TelemetryListening && m.tel == nil {
		st.State = api.TelemetryUnsupported
	}
	return st, nil
}

// MachineTelemetryStatus implements engine.Telemetry.
func (e *Engine) MachineTelemetryStatus(ctx context.Context, env, name string) (api.TelemetryStatus, error) {
	if _, err := e.telKey(env, name); err != nil {
		return api.TelemetryStatus{}, err
	}
	return e.tel.status(ctx, env, name)
}

// SetMachineTelemetry implements engine.Telemetry.
func (e *Engine) SetMachineTelemetry(ctx context.Context, env, name string, s api.TelemetrySettings) (api.TelemetryStatus, error) {
	if _, err := e.telKey(env, name); err != nil {
		return api.TelemetryStatus{}, err
	}
	_, err := e.o.Store.SetChoices(env, name, func(c state.MachineChoices) state.MachineChoices {
		c.Telemetry = nil
		if s.Enabled != nil {
			on := *s.Enabled
			c.Telemetry = &on
		}
		return c
	})
	if err != nil {
		return api.TelemetryStatus{}, err
	}
	// It acts at once, so that the status says "waiting" or "listening", not "off".
	e.tel.reconcile()
	return e.tel.status(ctx, env, name)
}

// SearchTraces implements engine.Telemetry.
func (e *Engine) SearchTraces(ctx context.Context, env, name string, q logstore.TraceQuery) (api.TracePage, error) {
	k, t, err := e.telStore(env, name)
	if err != nil {
		return api.TracePage{}, err
	}
	if q.Limit > api.TelemetryMaxTraceLimit {
		return api.TracePage{}, engine.Invalid(api.FieldErrors{{Pointer: "/limit", Reason: "at most 500"}}, "limit is at most %d", api.TelemetryMaxTraceLimit)
	}
	if len(q.Name) > api.TelemetryMaxName || len(q.Service) > api.TelemetryMaxName {
		return api.TracePage{}, engine.Invalid(api.FieldErrors{{Pointer: "/name", Reason: "at most 256 bytes"}}, "name and service are at most %d bytes", api.TelemetryMaxName)
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until) {
		return api.TracePage{}, engine.Invalid(api.FieldErrors{{Pointer: "/since", Reason: "must be before until"}}, "since must be before until")
	}
	p, err := t.SearchTraces(ctx, k, q)
	return p, e.tel.storeErr(err)
}

// GetTrace implements engine.Telemetry.
func (e *Engine) GetTrace(ctx context.Context, env, name, id string) (api.Trace, error) {
	k, t, err := e.telStore(env, name)
	if err != nil {
		return api.Trace{}, err
	}
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		return api.Trace{}, engine.Invalid(api.FieldErrors{{Pointer: "/trace", Reason: "32 lowercase hexadecimal digits"}}, "a trace id is 32 lowercase hexadecimal digits")
	}
	tr, err := t.GetTrace(ctx, k, id)
	if err != nil {
		return api.Trace{}, e.tel.storeErr(err)
	}
	if len(tr.Spans) == 0 {
		return api.Trace{}, engine.NotFound("no trace %s is kept for the machine %s (it may have been dropped by the retention)", id, name)
	}
	return tr, nil
}

// ListMachineMetrics implements engine.Telemetry.
func (e *Engine) ListMachineMetrics(ctx context.Context, env, name string) (api.AppMetricList, error) {
	k, t, err := e.telStore(env, name)
	if err != nil {
		return api.AppMetricList{}, err
	}
	l, err := t.ListMetrics(ctx, k)
	return l, e.tel.storeErr(err)
}

// QueryMachineMetric implements engine.Telemetry.
func (e *Engine) QueryMachineMetric(ctx context.Context, env, name string, q logstore.MetricQuery) (api.AppMetricRange, error) {
	k, t, err := e.telStore(env, name)
	if err != nil {
		return api.AppMetricRange{}, err
	}
	if q.Name == "" || len(q.Name) > api.TelemetryMaxName {
		return api.AppMetricRange{}, engine.Invalid(api.FieldErrors{{Pointer: "/name", Reason: "required, at most 256 bytes"}}, "name of the metric is required")
	}
	now := e.tel.now()
	if q.Until.IsZero() {
		q.Until = now
	}
	if q.Since.IsZero() {
		q.Since = q.Until.Add(-time.Hour)
	}
	if !q.Since.Before(q.Until) {
		return api.AppMetricRange{}, engine.Invalid(api.FieldErrors{{Pointer: "/since", Reason: "must be before until"}}, "since must be before until")
	}
	if len(q.Labels) > 16 {
		return api.AppMetricRange{}, engine.Invalid(api.FieldErrors{{Pointer: "/label", Reason: "at most 16"}}, "at most 16 labels")
	}
	r, err := t.QueryMetric(ctx, k, q)
	return r, e.tel.storeErr(err)
}

// forgetTelemetry stops the receiver of a destroyed machine (its records go with the logs').
func (e *Engine) forgetTelemetry(env, name string) {
	if e.tel == nil {
		return
	}
	k := logstore.Key{Env: env, Machine: name}
	e.tel.mu.Lock()
	f := e.tel.fol[k]
	delete(e.tel.fol, k)
	delete(e.tel.runs, k)
	e.tel.mu.Unlock()
	if f != nil {
		f.cancel()
		select {
		case <-f.done:
		case <-time.After(10 * time.Second):
		}
	}
}

// applyTelemetrySetting makes the spec's `telemetry` the value in force when it says one: a person's choice made
// since is forgotten. A spec that says nothing leaves what a person chose.
func (m *mc) applyTelemetrySetting(spec api.MachineSpec) {
	if spec.Telemetry == nil {
		return
	}
	cleared := false
	_, err := m.e.o.Store.SetChoices(m.env, m.name, func(c state.MachineChoices) state.MachineChoices {
		if c.Telemetry != nil {
			cleared = true
			c.Telemetry = nil
		}
		return c
	})
	if err != nil {
		m.e.log.Warn("could not apply the telemetry setting of the spec", "environment", m.env, "machine", m.name, "error", err)
		return
	}
	if cleared && m.e.tel != nil {
		m.step("Telemetry is %s, as the Vagrantfile says", map[bool]string{true: "on", false: "off"}[*spec.Telemetry])
		m.e.tel.poke()
	}
}
