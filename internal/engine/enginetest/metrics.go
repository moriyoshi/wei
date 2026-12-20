package enginetest

import (
	"context"
	"math"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

var _ engine.Metrics = (*Fake)(nil)

// The fake's figures are made up from the time alone, so that a page has
// something to draw (and a test something to expect) without Incus: a running
// machine has a processor load that rises and falls over 10 minutes, memory
// that grows by steps, traffic in bursts. A stopped machine has none, with the
// reason. They are not stored: a window is worked out when it is asked for.

func fakeStep(q engine.MetricsQuery) int {
	if q.Step > 0 {
		return max(15, (q.Step+14)/15*15)
	}
	return 15
}

// FakeMetricValue is what the fake gives for a figure of a machine at a time
// (unix seconds), so that a test can know it.
func FakeMetricValue(name, direction string, t int64) float64 {
	phase := float64(t%600) / 600 * 2 * math.Pi
	switch name {
	case api.MetricCPUUsage:
		return 0.5 + 0.4*math.Sin(phase)
	case api.MetricMemoryUsage:
		return float64(200<<20) + float64((t/60)%30)*float64(8<<20)
	case api.MetricMemoryCached:
		return float64(100 << 20)
	case api.MetricDiskIO:
		if direction == api.MetricDirectionWrite {
			return 2e5 * (1 + math.Sin(phase))
		}
		return 1e5
	case api.MetricNetworkIO:
		if direction == api.MetricDirectionSend {
			return 5e3
		}
		return 2e4 * (1 + math.Cos(phase))
	case api.MetricFilesystemUsage:
		return float64(3<<30) + float64(t%3600)*1e4
	}
	return math.NaN()
}

// MachineMetrics implements engine.Metrics.
func (f *Fake) MachineMetrics(ctx context.Context, env, machine string, q engine.MetricsQuery) (api.MachineMetrics, error) {
	f.mu.Lock()
	e, fm, err := f.machine(env, machine)
	if err != nil {
		f.mu.Unlock()
		return api.MachineMetrics{}, err
	}
	spec, _ := machineSpec(e, machine)
	state, hist := fm.state, fm.createdAt
	f.mu.Unlock()
	if q.Step < 0 {
		return api.MachineMetrics{}, engine.Invalid(api.FieldErrors{{Pointer: "/step", Reason: "must not be negative"}}, "step must not be negative")
	}
	now := f.now()
	until := q.Until
	if until.IsZero() || until.After(now) {
		until = now
	}
	since := q.Since
	if since.IsZero() {
		since = until.Add(-time.Hour)
	}
	if since.Before(now.Add(-api.MetricsRollupKept)) {
		return api.MachineMetrics{}, engine.Invalid(api.FieldErrors{{Pointer: "/since", Reason: "the figures are kept for 24 hours"}}, "since is more than 24 hours ago")
	}
	if !since.Before(until) {
		return api.MachineMetrics{}, engine.Invalid(api.FieldErrors{{Pointer: "/since", Reason: "must be before until"}}, "since must be before until")
	}
	step := int64(fakeStep(q))
	if since.Before(now.Add(-api.MetricsRawKept)) && step < api.MetricsRollupStep {
		step = api.MetricsRollupStep
	}
	for (until.Unix()-since.Unix())/step+1 > api.MetricsMaxPoints {
		step += 60
	}
	out := api.MachineMetrics{
		Machine: api.Name(machine), Start: since, End: until, StepSeconds: int(step), Times: []int64{},
		Series: []api.MetricSeries{}, Unavailable: []api.MetricUnavailable{}, Operations: []api.MetricOperation{},
		Restarts: []int64{},
		Sampling: api.MetricsSampling{State: api.SamplerSampling, IntervalSeconds: 15},
	}
	for t := since.Unix() / step * step; t <= until.Unix(); t += step {
		out.Times = append(out.Times, t)
	}
	if state != api.StateRunning {
		out.Sampling.State = api.SamplerIdle
		for _, n := range []string{api.MetricCPUUsage, api.MetricMemoryUsage, api.MetricDiskIO, api.MetricFilesystemUsage, api.MetricNetworkIO} {
			out.Unavailable = append(out.Unavailable, api.MetricUnavailable{Name: n, Reason: "the machine is not running"})
		}
		return out, nil
	}
	out.HistorySince = &hist
	add := func(name, unit, desc, dir string) {
		var attrs map[string]string
		if dir != "" {
			attrs = map[string]string{api.MetricAttributeDir: dir}
		}
		vals := make([]api.MetricValue, len(out.Times))
		for i, t := range out.Times {
			// A step that began before the figures did, and is not over, has what there is of it (as the real store gives the
			// minute that a machine came up in): only a step that ended before they began has none.
			if t+step <= hist.Unix() {
				vals[i] = api.NoMetric
				continue
			}
			vals[i] = api.MetricValue(FakeMetricValue(name, dir, t))
		}
		out.Series = append(out.Series, api.MetricSeries{Name: name, Unit: unit, Description: desc, Attributes: attrs, Values: vals})
	}
	add(api.MetricCPUUsage, "{cpu}", "Processor time in use, in processors", "")
	add(api.MetricMemoryUsage, "By", "Memory in use, without the cache that can be given back", "")
	add(api.MetricMemoryCached, "By", "Memory that holds files and can be given back", "")
	add(api.MetricDiskIO, "By/s", "Disk traffic", api.MetricDirectionRead)
	add(api.MetricDiskIO, "By/s", "Disk traffic", api.MetricDirectionWrite)
	add(api.MetricFilesystemUsage, "By", "Space used on the root file system", "")
	add(api.MetricNetworkIO, "By/s", "Network traffic", api.MetricDirectionReceive)
	add(api.MetricNetworkIO, "By/s", "Network traffic", api.MetricDirectionSend)
	if spec.MemoryMiB > 0 {
		vals := make([]api.MetricValue, len(out.Times))
		for i := range vals {
			vals[i] = api.MetricValue(float64(spec.MemoryMiB) * 1048576)
		}
		out.Series = append(out.Series, api.MetricSeries{Name: api.MetricMemoryLimit, Unit: "By", Description: "The most memory the machine may use", Values: vals})
	}
	for _, op := range f.mgr.List(env, 0) {
		end := now
		if op.FinishedAt != nil {
			end = *op.FinishedAt
		}
		if op.CreatedAt.After(until) || end.Before(since) {
			continue
		}
		on := len(op.Machines) == 0
		for _, n := range op.Machines {
			on = on || string(n) == machine
		}
		if on {
			out.Operations = append(out.Operations, api.MetricOperation{ID: op.ID, Action: op.Action, Status: op.Status, CreatedAt: op.CreatedAt, FinishedAt: op.FinishedAt})
		}
	}
	if step > api.MetricsRawStep {
		for i := range out.Series {
			out.Series[i].Max = append([]api.MetricValue(nil), out.Series[i].Values...)
		}
	}
	return out, nil
}

// EnvironmentMetrics implements engine.Metrics.
func (f *Fake) EnvironmentMetrics(ctx context.Context, env string, only []string) (api.MetricsLatest, error) {
	f.mu.Lock()
	e, err := f.env(env)
	if err != nil {
		f.mu.Unlock()
		return api.MetricsLatest{}, err
	}
	type mm struct {
		name  string
		state api.MachineState
	}
	var ms []mm
	for _, n := range e.order {
		if fm := e.machines[n]; fm != nil {
			ms = append(ms, mm{n, fm.state})
		}
	}
	f.mu.Unlock()
	want := map[string]bool{}
	for _, n := range only {
		want[n] = true
	}
	now := f.now()
	out := api.MetricsLatest{Machines: []api.MachineLatest{}, Sampling: api.MetricsSampling{State: api.SamplerSampling, IntervalSeconds: 15}}
	for _, m := range ms {
		if len(want) > 0 && !want[m.name] {
			continue
		}
		ml := api.MachineLatest{Machine: api.Name(m.name), Values: []api.MetricLatest{}, Unavailable: []api.MetricUnavailable{}}
		if m.state != api.StateRunning {
			ml.Unavailable = append(ml.Unavailable, api.MetricUnavailable{Name: api.MetricCPUUsage, Reason: "the machine is not running"})
			out.Machines = append(out.Machines, ml)
			continue
		}
		at := now.Truncate(15 * time.Second)
		ml.At = &at
		t := at.Unix()
		for _, v := range []struct{ n, u, d string }{
			{api.MetricCPUUsage, "{cpu}", ""}, {api.MetricMemoryUsage, "By", ""},
			{api.MetricNetworkIO, "By/s", api.MetricDirectionReceive}, {api.MetricNetworkIO, "By/s", api.MetricDirectionSend},
		} {
			l := api.MetricLatest{Name: v.n, Unit: v.u, Value: api.MetricValue(FakeMetricValue(v.n, v.d, t))}
			if v.d != "" {
				l.Attributes = map[string]string{api.MetricAttributeDir: v.d}
			}
			ml.Values = append(ml.Values, l)
		}
		out.Machines = append(out.Machines, ml)
	}
	return out, nil
}
