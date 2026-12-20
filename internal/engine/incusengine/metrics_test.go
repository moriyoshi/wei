package incusengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/incus/incustest"
	"github.com/moriyoshi/wei/internal/metrics"
)

type mclock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *mclock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *mclock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// withSampler gives the rig a sampler that the test drives (tick) and a clock
// that it moves; the fake Incus makes its figures at that time.
func withSampler(t *testing.T, r *rig) (*sampler, *mclock) {
	t.Helper()
	c := &mclock{t: time.Now().Truncate(time.Second)}
	r.inc.SetMetricsClock(c.now)
	r.eng.o.MetricsEvery = 15 * time.Second
	s := newSampler(r.eng)
	s.now = c.now
	r.eng.sampler = s
	// The engine's picture of Incus catches up with the Up a moment after it
	// ends: wait until every machine is seen running.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if run, exist := s.look(); len(run) == len(exist) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return s, c
}

func metricsRig(t *testing.T, specs ...api.MachineSpec) *rig {
	t.Helper()
	r := newRig(t)
	r.put("shop", specs...)
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	return r
}

func series(t *testing.T, m api.MachineMetrics, name string, attrs map[string]string) []api.MetricValue {
	t.Helper()
outer:
	for _, s := range m.Series {
		if s.Name != name {
			continue
		}
		for k, v := range attrs {
			if s.Attributes[k] != v {
				continue outer
			}
		}
		return s.Values
	}
	return nil
}

func lastOf(vs []api.MetricValue) float64 {
	for i := len(vs) - 1; i >= 0; i-- {
		if vs[i].Has() {
			return float64(vs[i])
		}
	}
	return math.NaN()
}

func ask(t *testing.T, r *rig, name string) api.MachineMetrics {
	t.Helper()
	m, err := r.eng.MachineMetrics(context.Background(), "shop", name, engine.MetricsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (c *mclock) step(s *sampler, d time.Duration) time.Duration {
	c.add(d)
	return s.tick()
}

func TestTheSamplerReadsIncusOnceForAllTheMachinesAndKnowsTheirLoad(t *testing.T) {
	r := metricsRig(t, machineSpec("a"), machineSpec("b"), machineSpec("c"))
	s, c := withSampler(t, r)
	for i, n := range []string{"a", "b", "c"} {
		inst := r.machine("shop", n).Instance
		r.inc.SetLoad(inst, incustest.MetricsLoad{CPU: 0.5 * float64(i+1), MemUsed: 100 << 20, MemCached: 50 << 20, Rx: 1000, Tx: 400, DiskRead: 2000, DiskWrite: 3000, FSSize: 10 << 30, FSUsed: 2 << 30})
	}
	before := r.inc.CallCount("Metrics")
	s.tick()
	c.step(s, 15*time.Second)
	c.step(s, 15*time.Second)
	if got := r.inc.CallCount("Metrics") - before; got != 3 {
		t.Fatalf("%d reads of the metrics for 3 samples of 3 machines", got)
	}
	for i, n := range []string{"a", "b", "c"} {
		m := ask(t, r, n)
		if got := lastOf(series(t, m, api.MetricCPUUsage, nil)); math.Abs(got-0.5*float64(i+1)) > 1e-6 {
			t.Errorf("%s: cpu %v", n, got)
		}
		if got := lastOf(series(t, m, api.MetricMemoryUsage, nil)); got != 100<<20 {
			t.Errorf("%s: memory %v", n, got)
		}
		if got := lastOf(series(t, m, api.MetricMemoryCached, nil)); got != 50<<20 {
			t.Errorf("%s: cache %v", n, got)
		}
		if got := lastOf(series(t, m, api.MetricNetworkIO, map[string]string{"direction": "receive"})); math.Abs(got-1000) > 1e-6 {
			t.Errorf("%s: rx %v (the loopback is not counted)", n, got)
		}
		if got := lastOf(series(t, m, api.MetricDiskIO, map[string]string{"direction": "write"})); math.Abs(got-3000) > 1e-6 {
			t.Errorf("%s: disk %v", n, got)
		}
		if got := lastOf(series(t, m, api.MetricFilesystemUsage, nil)); got != 2<<30 {
			t.Errorf("%s: fs %v", n, got)
		}
		if got := lastOf(series(t, m, api.MetricFilesystemLimit, nil)); got != 10<<30 {
			t.Errorf("%s: fs size %v", n, got)
		}
		if m.Sampling.State != api.SamplerSampling || m.Sampling.IntervalSeconds != 15 || m.HistorySince == nil {
			t.Errorf("%s: %+v", n, m.Sampling)
		}
		// No limit was set: none is drawn.
		if series(t, m, api.MetricMemoryLimit, nil) != nil || series(t, m, api.MetricCPULimit, nil) != nil {
			t.Errorf("%s: a limit that the machine doesn't have", n)
		}
	}
	l, err := r.eng.EnvironmentMetrics(context.Background(), "shop", nil)
	if err != nil || len(l.Machines) != 3 || l.Machines[0].At == nil || len(l.Machines[0].Values) == 0 {
		t.Fatalf("%+v %v", l, err)
	}
	if l, _ := r.eng.EnvironmentMetrics(context.Background(), "shop", []string{"b"}); len(l.Machines) != 1 || l.Machines[0].Machine != "b" {
		t.Errorf("%+v", l)
	}
}

func TestLimitsAreOnlyShownForMachinesThatHaveThem(t *testing.T) {
	r := metricsRig(t, machineSpec("lim", func(m *api.MachineSpec) {
		m.MemoryMiB, m.CPUs = 256, 2
	}))
	s, c := withSampler(t, r)
	r.inc.SetLoad(r.machine("shop", "lim").Instance, incustest.MetricsLoad{CPU: 1, MemUsed: 64 << 20})
	s.tick()
	c.step(s, 15*time.Second)
	m := ask(t, r, "lim")
	if got := lastOf(series(t, m, api.MetricMemoryLimit, nil)); got != 256<<20 {
		t.Errorf("memory limit %v", got)
	}
	if got := lastOf(series(t, m, api.MetricCPULimit, nil)); got != 2 {
		t.Errorf("cpu limit %v", got)
	}
}

func TestNothingIsReadWhileNoMachineRunsAndTheHistoryOutlivesTheRun(t *testing.T) {
	r := metricsRig(t, machineSpec("a"))
	s, c := withSampler(t, r)
	inst := r.machine("shop", "a").Instance
	r.inc.SetLoad(inst, incustest.MetricsLoad{CPU: 1, MemUsed: 1 << 20})
	s.tick()
	c.step(s, 15*time.Second)
	reads := r.inc.CallCount("Metrics")
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	for i := 0; i < 5; i++ {
		c.step(s, 15*time.Second)
	}
	if got := r.inc.CallCount("Metrics"); got != reads {
		t.Errorf("Incus was read %d times while nothing ran", got-reads)
	}
	if st := s.status(); st.State != api.SamplerIdle {
		t.Errorf("%+v", st)
	}
	m := ask(t, r, "a")
	if lastOf(series(t, m, api.MetricMemoryUsage, nil)) != 1<<20 {
		t.Errorf("the figures of the run are gone: %+v", m.Series)
	}
	// A halted machine that was never sampled says why it has no figures.
	r.put("shop", machineSpec("a"), machineSpec("never"))
	// Destroying the machine takes its figures with it.
	r.ok(r.eng.Destroy(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	c.step(s, 15*time.Second)
	if s.store.Len() != 0 {
		t.Errorf("the figures of destroyed machines were kept: %d", s.store.Len())
	}
}

func TestACounterThatStartsAgainWhenTheMachineRestartsIsABreak(t *testing.T) {
	r := metricsRig(t, machineSpec("a"))
	s, c := withSampler(t, r)
	inst := r.machine("shop", "a").Instance
	r.inc.SetLoad(inst, incustest.MetricsLoad{CPU: 1, MemUsed: 1 << 20, Rx: 500})
	s.tick()
	c.step(s, 15*time.Second)
	c.step(s, 15*time.Second)
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	r.inc.SetLoad(inst, incustest.MetricsLoad{CPU: 1, MemUsed: 1 << 20, Rx: 500})
	c.step(s, 15*time.Second)
	c.step(s, 15*time.Second)
	c.step(s, 15*time.Second)
	m := ask(t, r, "a")
	for _, v := range series(t, m, api.MetricCPUUsage, nil) {
		if v.Has() && (v < 0 || v > 1.0001) {
			t.Fatalf("a rate of %v across a restart: %v", v, series(t, m, api.MetricCPUUsage, nil))
		}
	}
	if len(m.Restarts) == 0 {
		t.Errorf("the restart is not marked: %+v", m.Restarts)
	}
}

func TestFiguresIncusDoesNotGiveHaveAReasonAndNoZeros(t *testing.T) {
	r := metricsRig(t, machineSpec("a"))
	s, c := withSampler(t, r)
	r.inc.MetricsWithout(true, true) // the test environment's cgroups and a directory pool
	r.inc.SetLoad(r.machine("shop", "a").Instance, incustest.MetricsLoad{CPU: 1, MemUsed: 1 << 20, Rx: 100, DiskRead: 5, FSSize: 1 << 30, FSUsed: 1 << 20})
	s.tick()
	c.step(s, 15*time.Second)
	m := ask(t, r, "a")
	if series(t, m, api.MetricDiskIO, nil) != nil || series(t, m, api.MetricFilesystemUsage, nil) != nil {
		t.Fatalf("a series of figures that are not given: %+v", m.Series)
	}
	want := map[string]int{api.MetricDiskIO: 2, api.MetricFilesystemUsage: 1}
	for _, u := range m.Unavailable {
		if u.Reason == "" {
			t.Errorf("no reason for %s", u.Name)
		}
		want[u.Name]--
	}
	for n, left := range want {
		if left != 0 {
			t.Errorf("%s: %d reasons short: %+v", n, left, m.Unavailable)
		}
	}
	// What is given is still there.
	if lastOf(series(t, m, api.MetricNetworkIO, map[string]string{"direction": "receive"})) != 100 {
		t.Error("network")
	}
}

func TestAnAnswerFromIncusCacheIsNotACopyOfTheNewFigures(t *testing.T) {
	r := metricsRig(t, machineSpec("a"))
	s, c := withSampler(t, r)
	r.inc.SetLoad(r.machine("shop", "a").Instance, incustest.MetricsLoad{CPU: 1, Rx: 1000})
	s.tick()
	c.step(s, 15*time.Second)
	reads := r.inc.MetricsBuilds()
	// Someone else (a Prometheus) asked 3 seconds ago, and Incus keeps its
	// answer for 8: ours is the same figures made then.
	c.add(12 * time.Second)
	r.inc.Metrics(context.Background())
	c.add(3 * time.Second)
	s.tick()
	m := ask(t, r, "a")
	for _, v := range series(t, m, api.MetricNetworkIO, map[string]string{"direction": "receive"}) {
		if v.Has() && math.Abs(float64(v)-1000) > 1e-6 {
			t.Fatalf("a rate of %v from figures that were counted twice", v)
		}
	}
	if r.inc.MetricsBuilds() != reads+1 {
		t.Errorf("builds %d, want %d", r.inc.MetricsBuilds(), reads+1)
	}
}

func TestTheIntervalGrowsWithTroubleAndComesBack(t *testing.T) {
	defer func(d time.Duration) { slowAnswer = d }(slowAnswer)
	slowAnswer = 20 * time.Millisecond
	r := metricsRig(t, machineSpec("a"))
	s, c := withSampler(t, r)
	r.inc.SetLoad(r.machine("shop", "a").Instance, incustest.MetricsLoad{CPU: 1})
	if next := s.tick(); next != 15*time.Second {
		t.Fatalf("%v", next)
	}
	r.inc.FailNext("Metrics", "", errors.New("Incus is busy"), 3)
	var waits []time.Duration
	for i := 0; i < 3; i++ {
		waits = append(waits, c.step(s, 15*time.Second))
	}
	if waits[0] != 30*time.Second || waits[1] != 60*time.Second || waits[2] != 120*time.Second {
		t.Errorf("the intervals after failures: %v", waits)
	}
	if st := s.status(); st.State != api.SamplerBackingOff || st.Reason == "" || st.IntervalSeconds != 120 {
		t.Errorf("%+v", st)
	}
	// A slow answer counts too, and the figures are still used.
	r.inc.SetMetricsDelay(60 * time.Millisecond)
	if next := c.step(s, time.Minute); next <= 15*time.Second {
		t.Errorf("a slow answer did not slow the sampler: %v", next)
	}
	r.inc.SetMetricsDelay(0)
	for i := 0; i < 6; i++ {
		c.step(s, 15*time.Second)
	}
	if st := s.status(); st.State != api.SamplerSampling || st.IntervalSeconds != 15 {
		t.Errorf("it did not come back: %+v", st)
	}
	// Nothing queues: a request that Incus does not answer is given up.
	defer func(d time.Duration) { metricsTimeout = d }(metricsTimeout)
	metricsTimeout = 100 * time.Millisecond
	ctxWait := make(chan struct{})
	r.inc.SetMetricsDelay(time.Hour)
	c.add(time.Minute)
	go func() { defer close(ctxWait); s.tick() }()
	select {
	case <-ctxWait:
	case <-time.After(5 * time.Second):
		t.Fatal("a request that is not answered held the sampler for longer than its timeout")
	}
	if st := s.status(); st.State != api.SamplerBackingOff {
		t.Errorf("%+v", st)
	}
}

func TestNeverTwoReadsAtOnce(t *testing.T) {
	r := metricsRig(t, machineSpec("a"))
	r.inc.SetMetricsDelay(30 * time.Millisecond)
	r.eng.o.MetricsEvery = 10 * time.Millisecond
	defer func(d time.Duration) { perMachineInterval = d }(perMachineInterval)
	perMachineInterval = 0
	s := newSampler(r.eng)
	r.eng.sampler = s
	done := make(chan struct{})
	go func() { s.run(); close(done) }()
	time.Sleep(600 * time.Millisecond)
	r.eng.cancel()
	<-done
	if n := r.inc.MetricsInFlightMax(); n != 1 {
		t.Errorf("%d reads at once", n)
	}
	if r.inc.CallCount("Metrics") < 3 {
		t.Errorf("only %d reads", r.inc.CallCount("Metrics"))
	}
}

func TestTheIntervalGrowsWithTheNumberOfRunningMachines(t *testing.T) {
	var specs []api.MachineSpec
	for i := 0; i < 60; i++ {
		specs = append(specs, machineSpec("m"+itoa(i)))
	}
	r := metricsRig(t, specs...)
	s, _ := withSampler(t, r)
	if next := s.tick(); next != 36*time.Second {
		t.Errorf("60 machines: the next sample in %v, want 0.6 s each", next)
	}
}

func TestMemoryOfTheFiguresIsBoundedByTheNumberOfMachines(t *testing.T) {
	var specs []api.MachineSpec
	for i := 0; i < 6; i++ {
		specs = append(specs, machineSpec("m"+itoa(i)))
	}
	r := newRig(t, func(o *Options) { o.MetricsMaxMachines = 4 })
	r.put("shop", specs...)
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	s, c := withSampler(t, r)
	s.tick()
	c.step(s, 15*time.Second)
	if s.store.Len() > 4 {
		t.Errorf("%d machines kept", s.store.Len())
	}
}

// A Windows machine's guest agent can't take the connections that Incus makes
// to read its figures: a machine made without security.agent.metrics=false
// stops the sampler (and says so), one made with it is read from the host.
func TestAWindowsMachineWhoseAgentWouldBeAskedPausesTheSampler(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win"), machineSpec("lin"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	win := r.machine("shop", "win").Instance
	inst, _ := r.inc.Instance(win)
	if inst.Config["security.agent.metrics"] != "false" {
		t.Fatalf("a new Windows machine is made with the agent's metrics off: %v", inst.Config)
	}
	r.inc.StallWindowsAgentAfter(3)
	s, c := withSampler(t, r)
	for i := 0; i < 8; i++ {
		c.step(s, 15*time.Second)
	}
	if n := r.inc.WindowsAgentContacts(win); n != 0 || r.inc.WindowsAgentDeaf(win) {
		t.Fatalf("the sampler made Incus talk to the Windows agent: %d contacts, deaf %v", n, r.inc.WindowsAgentDeaf(win))
	}
	if st := s.status(); st.State != api.SamplerSampling {
		t.Errorf("%+v", st)
	}
	// The Windows machine is read from the host: no processor time, and a
	// reason; the others are there.
	m := ask(t, r, "win")
	if series(t, m, api.MetricCPUUsage, nil) != nil {
		t.Errorf("a processor time of the host's view of a Windows machine")
	}
	found := false
	for _, u := range m.Unavailable {
		found = found || u.Name == api.MetricCPUUsage && u.Reason != ""
	}
	if !found {
		t.Errorf("no reason for the missing processor time: %+v", m.Unavailable)
	}
	if series(t, m, api.MetricMemoryUsage, nil) == nil {
		t.Errorf("memory is missing: %+v", m.Series)
	}

	// One made before, or by hand: Incus would ask its agent at every sample.
	r.inc.SetInstanceConfig(win, "security.agent.metrics", "true")
	r.eng.refresh(context.Background(), win)
	before := r.inc.CallCount("Metrics")
	c.step(s, 15*time.Second)
	if st := s.status(); st.State != api.SamplerPaused || st.Reason == "" {
		t.Fatalf("%+v", st)
	}
	if r.inc.CallCount("Metrics") != before || r.inc.WindowsAgentContacts(win) != 0 {
		t.Errorf("Incus was read while a Windows agent would be asked")
	}
	if l, _ := r.eng.EnvironmentMetrics(context.Background(), "shop", nil); len(l.Machines) != 2 {
		t.Errorf("%+v", l)
	}
}

func TestAVirtualMachineReadFromTheHostIsNotACopyOfOneReadFromItsAgent(t *testing.T) {
	r := newRig(t)
	r.put("shop", vmSpec("vm"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "vm").Instance
	s, c := withSampler(t, r)
	r.inc.SetLoad(inst, incustest.MetricsLoad{CPU: 2, MemUsed: 200 << 20, MemCached: 100 << 20, Rx: 100})
	s.tick()
	c.step(s, 15*time.Second)
	c.step(s, 15*time.Second)
	// The agent goes away (the guest is restarting its agent): Incus falls back
	// to the host's view. Its processor time is a few percent of the real one,
	// and counters of the two views don't continue each other.
	r.inc.SetInstanceConfig(inst, "security.agent.metrics", "false")
	r.eng.refresh(context.Background(), inst)
	c.step(s, 15*time.Second)
	c.step(s, 15*time.Second)
	m := ask(t, r, "vm")
	cpu := series(t, m, api.MetricCPUUsage, nil)
	for i, v := range cpu {
		if v.Has() && math.Abs(float64(v)-2) > 1e-6 {
			t.Errorf("point %d is %v: a rate across the change of source", i, v)
		}
	}
	if lastOf(cpu) != 2 {
		t.Errorf("%v", cpu)
	}
	found := false
	for _, u := range m.Unavailable {
		found = found || u.Name == api.MetricCPUUsage
	}
	if !found {
		t.Errorf("the host's view has no processor time and no reason: %+v", m.Unavailable)
	}
	// Memory is still given, with a note that it is the host's view.
	for _, s := range m.Series {
		if s.Name == api.MetricMemoryUsage && s.Description == "Memory in use, without the cache that can be given back" {
			t.Errorf("the host's view of memory is not told as that: %q", s.Description)
		}
	}
}

func TestTheWindowOfAQueryIsChecked(t *testing.T) {
	r := metricsRig(t, machineSpec("a"))
	withSampler(t, r)
	ctx := context.Background()
	now := time.Now()
	if _, err := r.eng.MachineMetrics(ctx, "shop", "a", engine.MetricsQuery{Since: now.Add(-48 * time.Hour)}); asEngineError(t, err).Kind != engine.KindInvalid {
		t.Errorf("%v", err)
	}
	// 23 hours at 15 seconds would be 5520 points: the figures that old are
	// kept by the minute, and the step is raised to that (the answer says which).
	m, err := r.eng.MachineMetrics(ctx, "shop", "a", engine.MetricsQuery{Since: now.Add(-23 * time.Hour), Step: 15})
	if err != nil || m.StepSeconds != 60 || len(m.Times) > api.MetricsMaxPoints {
		t.Errorf("%d points of %d s: %v", len(m.Times), m.StepSeconds, err)
	}
	if _, err := r.eng.MachineMetrics(ctx, "shop", "a", engine.MetricsQuery{Step: -1}); asEngineError(t, err).Kind != engine.KindInvalid {
		t.Errorf("%v", err)
	}
	if _, err := r.eng.MachineMetrics(ctx, "shop", "a", engine.MetricsQuery{Since: now, Until: now.Add(-time.Hour)}); asEngineError(t, err).Kind != engine.KindInvalid {
		t.Errorf("%v", err)
	}
	if _, err := r.eng.MachineMetrics(ctx, "shop", "nope", engine.MetricsQuery{}); asEngineError(t, err).Kind != engine.KindNotFound {
		t.Errorf("%v", err)
	}
	// A machine that was never sampled has an answer, with the reason.
	m, err = r.eng.MachineMetrics(ctx, "shop", "a", engine.MetricsQuery{})
	if err != nil || len(m.Series) != 0 || len(m.Unavailable) == 0 || m.Times == nil {
		t.Errorf("%+v %v", m, err)
	}
}

func TestOperationsInTheWindowAreMarked(t *testing.T) {
	r := metricsRig(t, machineSpec("a"), machineSpec("b"))
	s, c := withSampler(t, r)
	s.tick()
	_ = c
	m, err := r.eng.MachineMetrics(context.Background(), "shop", "a", engine.MetricsQuery{Since: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, op := range m.Operations {
		found = found || op.Action == api.ActionUp && op.Status == api.OpSucceeded
	}
	if !found {
		t.Errorf("the up of the machine is not in the window: %+v", m.Operations)
	}
	// What ran on another machine alone is not marked.
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Machines: []api.Name{"b"}, Parallel: true}))
	m, _ = r.eng.MachineMetrics(context.Background(), "shop", "a", engine.MetricsQuery{Since: time.Now().Add(-time.Hour)})
	for _, op := range m.Operations {
		if op.Action == api.ActionHalt {
			t.Errorf("a halt of b is marked on a: %+v", op)
		}
	}
}

func TestCPULimits(t *testing.T) {
	nan := math.NaN()
	for name, c := range map[string]struct {
		cfg  map[string]string
		vm   bool
		cpus float64
		want float64
	}{
		"none":            {nil, false, nan, nan},
		"count":           {map[string]string{"limits.cpu": "4"}, false, nan, 4},
		"range":           {map[string]string{"limits.cpu": "0-3,6"}, false, nan, 5},
		"pinned":          {map[string]string{"limits.cpu": "2,3"}, false, nan, 2},
		"time":            {map[string]string{"limits.cpu.allowance": "10ms/100ms"}, false, nan, 0.1},
		"time over count": {map[string]string{"limits.cpu": "2", "limits.cpu.allowance": "500ms/100ms"}, false, nan, 2},
		"percent of 4":    {map[string]string{"limits.cpu": "4", "limits.cpu.allowance": "50%"}, false, nan, 2},
		"percent of ?":    {map[string]string{"limits.cpu.allowance": "50%"}, false, nan, nan},
		"vm default":      {nil, true, nan, 1},
		"vm from agent":   {nil, true, 4, 4},
		"junk":            {map[string]string{"limits.cpu": "a-b"}, false, nan, nan},
	} {
		got := cpuLimit(c.cfg, c.vm, &incus.InstanceMetrics{CPUs: c.cpus})
		if math.IsNaN(c.want) != math.IsNaN(got) || !math.IsNaN(c.want) && math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestAReadingKeepsAGuestApartFromAHost(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	guest := &incus.InstanceMetrics{Name: "g", Type: "virtual-machine", Built: at, Boot: at.Add(-time.Hour), CPU: map[string]float64{"user": 10, "system": 5, "idle": 900, "iowait": 7, "steal": 3},
		MemTotal: 1000, MemAvailable: 400, MemFree: 100, MemCached: 300, Procs: 50, CPUs: 2}
	r := readingOf(guest, nil, true, at, time.Hour)
	if r.Source != "guest" || r.CPUTime != 15 || r.MemUsed != 600 || r.MemCached != 300 || r.MemLimit != 1000 {
		t.Errorf("%+v", r)
	}
	host := &incus.InstanceMetrics{Name: "h", Type: "virtual-machine", CPU: map[string]float64{"user": 1, "system": 1}, MemTotal: 1000, MemAvailable: 700, MemFree: 700, MemCached: 0}
	h := readingOf(host, nil, true, at, time.Hour)
	if h.Source != "host" || !math.IsNaN(h.CPUTime) || h.Missing[metrics.CPU] == "" || h.MemUsed != 300 || !math.IsNaN(h.MemCached) || h.Notes[metrics.Memory] == "" {
		t.Errorf("%+v", h)
	}
	// A container without limits has the host's memory as its total: no limit.
	c := &incus.InstanceMetrics{Name: "c", Type: "container", Built: at, Boot: at, CPU: map[string]float64{"user": 1, "system": 2}, MemTotal: 16 << 30, MemAvailable: 15 << 30, MemCached: 100}
	cr := readingOf(c, nil, false, at, time.Hour)
	if !math.IsNaN(cr.MemLimit) || cr.CPUTime != 3 || cr.MemUsed != 1<<30 {
		t.Errorf("%+v", cr)
	}
}

// A container's root makes interfaces, mounts and the numbers it says of
// itself. Whatever it makes, the answer for the machine is valid JSON, a
// figure that would be wrong has no value and a reason (without the guest's
// text), and the other machines are not touched.
func TestAGuestThatMakesUpItsFiguresCostsOnlyItsOwnFigures(t *testing.T) {
	r := metricsRig(t, machineSpec("a"), machineSpec("b"))
	s, c := withSampler(t, r)
	a, b := r.machine("shop", "a").Instance, r.machine("shop", "b").Instance
	r.inc.SetLoad(b, incustest.MetricsLoad{CPU: 1, MemUsed: 1 << 20, Rx: 100})
	line := func(metric, dev, v string) string {
		return fmt.Sprintf("incus_%s{device=%q,name=%q,project=\"default\",type=\"container\"} %s\n", metric, dev, a, v)
	}
	text := ""
	for i := 0; i < 5000; i++ { // more interfaces than are read
		d := fmt.Sprintf("evil\\n\x1b[2J%d", i)
		text += line("network_receive_bytes_total", d, "1") + line("network_transmit_bytes_total", d, "1")
	}
	text += line("memory_MemTotal_bytes", "", "1e308") + line("memory_MemAvailable_bytes", "", "-5")
	text += line("cpu_seconds_total", "", "+Inf") + line("disk_read_bytes_total", "sda", "NaN") + line("disk_written_bytes_total", "sda", "1")
	text += line("filesystem_size_bytes", "x", "1e300") + line("filesystem_free_bytes", "x", "1")
	r.inc.SetMetricsText(a, text)
	s.tick()
	c.step(s, 15*time.Second)
	c.step(s, 15*time.Second)

	for _, name := range []string{"a", "b"} {
		m := ask(t, r, name)
		raw, err := json.Marshal(m)
		if err != nil || !json.Valid(raw) {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.ContainsAny(string(raw), "\x1b") || strings.Contains(string(raw), "evil") {
			t.Errorf("%s: text of the guest in the answer: %s", name, raw)
		}
		if name == "b" {
			if lastOf(series(t, m, api.MetricCPUUsage, nil)) < 0.9 || lastOf(series(t, m, api.MetricNetworkIO, map[string]string{"direction": "receive"})) != 100 {
				t.Errorf("the other machine's figures: %+v", m.Series)
			}
			continue
		}
		for _, n := range []string{api.MetricCPUUsage, api.MetricMemoryUsage, api.MetricNetworkIO, api.MetricDiskIO, api.MetricFilesystemUsage} {
			for _, sr := range m.Series {
				if sr.Name == n {
					for _, v := range sr.Values {
						if v.Has() {
							t.Errorf("%s has a value %v", n, float64(v))
						}
					}
				}
			}
			found := false
			for _, u := range m.Unavailable {
				if u.Name == n {
					found = true
					if !strings.Contains(u.Reason, "can't be trusted") {
						t.Errorf("%s: %q", n, u.Reason)
					}
				}
			}
			if !found {
				t.Errorf("no reason for %s: %+v", n, m.Unavailable)
			}
		}
	}
	latest, err := r.eng.EnvironmentMetrics(context.Background(), "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(latest); err != nil || !json.Valid(raw) {
		t.Fatalf("latest: %v", err)
	}
}

// A Windows machine that has no security.agent.metrics (it was made before the
// daemon set it, or by hand) gets it set to false the next time the daemon
// starts it, never while it runs; a value a person set is kept, and the sampler
// then waits instead.
func TestAWindowsMachineGetsItsAgentMetricsOffWhenItStartsNotWhileItRuns(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("old"), windowsSpec("kept"), windowsSpec("off"), machineSpec("lin"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	old, kept, off, lin := r.machine("shop", "old").Instance, r.machine("shop", "kept").Instance, r.machine("shop", "off").Instance, r.machine("shop", "lin").Instance
	r.inc.SetInstanceConfig(old, "security.agent.metrics", "")
	r.inc.SetInstanceConfig(kept, "security.agent.metrics", "true")
	r.eng.refresh(ctx, old)
	r.eng.refresh(ctx, kept)

	// A machine that runs is not touched: it would be a change of a running
	// instance, and the daemon has no business with it until a start.
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if got := r.key(old, "security.agent.metrics"); got != "" {
		t.Errorf("a running machine's key was set: %q", got)
	}

	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if got := r.key(old, "security.agent.metrics"); got != "" {
		t.Errorf("a stopped machine's key was set: %q", got)
	}
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	for inst, want := range map[string]string{old: "false", kept: "true", off: "false"} {
		if got := r.key(inst, "security.agent.metrics"); got != want {
			t.Errorf("%s: security.agent.metrics is %q, want %q", inst, got, want)
		}
	}
	if got := r.key(lin, "security.agent.metrics"); got != "" {
		t.Errorf("a Linux machine got a key it doesn't need: %q", got)
	}

	// The one a person set to true: the sampler waits, and says why.
	s, c := withSampler(t, r)
	c.step(s, 15*time.Second)
	if st := s.status(); st.State != api.SamplerPaused || !strings.Contains(st.Reason, "kept") {
		t.Errorf("%+v", st)
	}
}
