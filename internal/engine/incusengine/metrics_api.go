package incusengine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/metrics"
)

var _ engine.Metrics = (*Engine)(nil)

// MachineMetrics implements engine.Metrics.
func (e *Engine) MachineMetrics(ctx context.Context, env, name string, q engine.MetricsQuery) (api.MachineMetrics, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return api.MachineMetrics{}, err
	}
	if e.sampler == nil || !e.sampler.enabled() {
		return api.MachineMetrics{}, engine.Unsupported("this daemon does not keep metrics")
	}
	now := e.sampler.now()
	if q.Step < 0 {
		return api.MachineMetrics{}, engine.Invalid(api.FieldErrors{{Pointer: "/step", Reason: "must not be negative"}}, "step must not be negative")
	}
	if !q.Until.IsZero() && !q.Since.IsZero() && !q.Since.Before(q.Until) {
		return api.MachineMetrics{}, engine.Invalid(api.FieldErrors{{Pointer: "/since", Reason: "must be before until"}}, "since must be before until")
	}
	if !q.Since.IsZero() && q.Since.Before(now.Add(-api.MetricsRollupKept)) {
		return api.MachineMetrics{}, engine.Invalid(api.FieldErrors{{Pointer: "/since", Reason: "the figures are kept for 24 hours"}}, "since is more than 24 hours ago")
	}
	res, err := e.sampler.store.Query(metrics.Key{Env: env, Machine: name}, q.Since, q.Until, q.Step)
	switch {
	case errors.Is(err, metrics.ErrTooManyPoints):
		return api.MachineMetrics{}, engine.Invalid(api.FieldErrors{{Pointer: "/step", Reason: fmt.Sprintf("the window has more than %d points at this step", api.MetricsMaxPoints)}}, "too many points: raise step")
	case err != nil:
		return api.MachineMetrics{}, err
	}
	out := api.MachineMetrics{
		Machine: api.Name(name), Start: res.Start, End: res.End, StepSeconds: res.StepSeconds,
		Times: res.Times, Series: res.Series, Unavailable: res.Unavailable, Restarts: res.Restarts,
		Sampling: e.sampler.status(),
	}
	if out.Series == nil {
		out.Series = []api.MetricSeries{}
	}
	if !res.HistorySince.IsZero() {
		t := res.HistorySince
		out.HistorySince = &t
	}
	out.Unavailable = append(out.Unavailable, e.whyEmpty(m, out)...)
	// A point stands for the step after its time, so an operation that began
	// in the last one is in the window.
	out.Operations = e.operationsIn(env, name, res.Start, res.End.Add(time.Duration(res.StepSeconds)*time.Second))
	return out, nil
}

// whyEmpty says, for the figures a chart would have and that have no series,
// why there is none, when the machine or the sampler is the reason.
func (e *Engine) whyEmpty(m api.Machine, out api.MachineMetrics) []api.MetricUnavailable {
	have := map[string]bool{}
	for _, s := range out.Series {
		have[s.Name] = true
	}
	for _, u := range out.Unavailable {
		have[u.Name] = true // the reason is already there
	}
	why := ""
	switch {
	case m.State != api.StateRunning && out.HistorySince == nil:
		why = "the machine is not running"
	case out.Sampling.State == api.SamplerPaused, out.Sampling.State == api.SamplerNoIncus:
		why = out.Sampling.Reason
	case m.State == api.StateRunning && out.HistorySince == nil:
		why = "not sampled yet: the first figures come within a few seconds of the machine starting"
	}
	if why == "" {
		return nil
	}
	var res []api.MetricUnavailable
	for _, n := range []string{api.MetricCPUUsage, api.MetricMemoryUsage, api.MetricDiskIO, api.MetricFilesystemUsage, api.MetricNetworkIO} {
		if !have[n] {
			res = append(res, api.MetricUnavailable{Name: n, Reason: why})
		}
	}
	return res
}

// operationsIn lists the operations on a machine that were running at some
// time in the window. Only the ones the operation manager still remembers.
func (e *Engine) operationsIn(env, name string, from, to time.Time) []api.MetricOperation {
	out := []api.MetricOperation{}
	for _, op := range e.o.Ops.List(env, 0) {
		on := len(op.Machines) == 0
		for _, mn := range op.Machines {
			if string(mn) == name {
				on = true
			}
		}
		if !on {
			continue
		}
		end := to
		if op.FinishedAt != nil {
			end = *op.FinishedAt
		}
		if op.CreatedAt.After(to) || end.Before(from) {
			continue
		}
		out = append(out, api.MetricOperation{ID: op.ID, Action: op.Action, Status: op.Status, CreatedAt: op.CreatedAt, FinishedAt: op.FinishedAt})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// EnvironmentMetrics implements engine.Metrics.
func (e *Engine) EnvironmentMetrics(ctx context.Context, env string, only []string) (api.MetricsLatest, error) {
	v, ok := e.envView(env)
	if !ok {
		if _, err := e.storedSpec(env); err != nil {
			return api.MetricsLatest{}, err
		}
	}
	if e.sampler == nil || !e.sampler.enabled() {
		return api.MetricsLatest{}, engine.Unsupported("this daemon does not keep metrics")
	}
	want := map[string]bool{}
	for _, n := range only {
		want[n] = true
	}
	st := e.sampler.status()
	out := api.MetricsLatest{Machines: []api.MachineLatest{}, Sampling: st}
	stale := time.Duration(staleIntervals*max(st.IntervalSeconds, 1)) * time.Second
	for _, m := range v.Machines {
		n := string(m.Name)
		if len(want) > 0 && !want[n] {
			continue
		}
		ml := api.MachineLatest{Machine: m.Name, Values: []api.MetricLatest{}, Unavailable: []api.MetricUnavailable{}}
		l, have := e.sampler.store.Latest(metrics.Key{Env: env, Machine: n})
		switch {
		case m.State != api.StateRunning:
			ml.Unavailable = append(ml.Unavailable, api.MetricUnavailable{Name: api.MetricCPUUsage, Reason: "the machine is not running"})
		case !have:
			why := "not sampled yet"
			if st.Reason != "" {
				why = st.Reason
			}
			ml.Unavailable = append(ml.Unavailable, api.MetricUnavailable{Name: api.MetricCPUUsage, Reason: why})
		case e.sampler.now().Sub(l.At) > stale:
			ml.At = &l.At
			ml.Unavailable = append(ml.Unavailable, api.MetricUnavailable{Name: api.MetricCPUUsage, Reason: fmt.Sprintf("no sample for %s", e.sampler.now().Sub(l.At).Round(time.Second))})
		default:
			ml.At, ml.Values, ml.Unavailable = &l.At, l.Values, l.Unavailable
		}
		out.Machines = append(out.Machines, ml)
	}
	return out, nil
}
