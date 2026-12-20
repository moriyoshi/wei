package incusengine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/metrics"
)

// The sampler keeps what the machines use (.agents/docs/design/observability.md). It reads
// Incus with one request for all of them, GET /1.0/metrics of the project, never
// goes through a guest, and is made to cost little (what it costs was measured:
// about 10 ms of incusd's time plus 3 ms for each running container, per sample).
//
//   - One sample every MetricsEvery (15 seconds), longer with many machines:
//     0.6 seconds for each running machine, so that incusd spends under half a
//     percent of one processor on it however many there are.
//   - Nothing at all while no machine of ours runs.
//   - Never two requests at once: one goroutine, and a request that is not
//     answered in time is given up before the next is due. When Incus answers
//     with an error or slowly, the interval doubles (up to 5 minutes), and
//     returns when it answers well.
//   - A Windows machine whose guest agent Incus would talk to for its figures
//     pauses the sampler: that agent can't take the connections (see internal/incus/quiet.go).

// slowAnswer is the time after which Incus has taken too long for what it is
// asked (tests make it short).
var slowAnswer = 3 * time.Second

// perMachineInterval is the time added to the interval for each running
// machine, and metricsTimeout the most a request may take.
var (
	perMachineInterval = 600 * time.Millisecond
	metricsTimeout     = 10 * time.Second
)

const (
	defaultMetricsEvery = 15 * time.Second
	maxBackoff          = 5 * time.Minute
	idleLook            = 2 * time.Second
	pausedLook          = 30 * time.Second
	// A figure older than this many intervals is not "the latest".
	staleIntervals = 3
)

// sampler is the engine's collector of machines' figures.
type sampler struct {
	e     *Engine
	store *metrics.Store
	now   func() time.Time

	mu       sync.Mutex
	state    api.SamplerState
	reason   string
	interval time.Duration
	lastAt   time.Time
	trouble  int // consecutive samples that failed or were slow
}

func newSampler(e *Engine) *sampler {
	every := e.o.MetricsEvery
	if every == 0 {
		every = defaultMetricsEvery
		if n := e.o.Config.Metrics.IntervalSeconds; n > 0 {
			every = time.Duration(n) * time.Second
		}
		if e.o.Config.Metrics.Disabled {
			every = -1
		}
	}
	e.o.MetricsEvery = every
	s := &sampler{e: e, now: time.Now, state: api.SamplerIdle, interval: max(every, 0)}
	s.store = metrics.New(metrics.Options{MaxMachines: e.o.MetricsMaxMachines, Now: func() time.Time { return s.now() }})
	return s
}

func (s *sampler) enabled() bool { return s.e.o.MetricsEvery > 0 }

func (s *sampler) run() {
	for s.e.ctx.Err() == nil {
		wait := s.tick()
		select {
		case <-s.e.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// candidate is one machine to sample.
type candidate struct {
	inst, env, machine, gen string
	cfg                     map[string]string
	vm                      bool
}

// look lists what the cache says: the machines that run (to sample), and every
// machine that exists (to keep the figures of).
func (s *sampler) look() (run []candidate, exist map[metrics.Key]bool) {
	e := s.e
	e.mu.Lock()
	defer e.mu.Unlock()
	exist = map[metrics.Key]bool{}
	for name, inst := range e.cache {
		env, mach, ok := machine.Identity(inst.Config, name)
		if !ok {
			continue
		}
		exist[metrics.Key{Env: env, Machine: mach}] = true
		if inst.StatusCode != iapi.Running && inst.StatusCode != iapi.Frozen {
			continue
		}
		if inst.Config[machine.KeyCreating] != "" {
			continue // being made: the instance is not a machine yet
		}
		run = append(run, candidate{inst: name, env: env, machine: mach,
			gen: inst.Config["volatile.uuid"] + "|" + strconv.FormatInt(inst.CreatedAt.UnixNano(), 10),
			cfg: inst.ExpandedConfig, vm: inst.Type == string(iapi.InstanceTypeVM)})
	}
	sort.Slice(run, func(i, j int) bool { return run[i].inst < run[j].inst })
	return run, exist
}

func (s *sampler) set(state api.SamplerState, reason string, interval time.Duration) {
	s.mu.Lock()
	s.state, s.reason, s.interval = state, reason, interval
	s.mu.Unlock()
}

// tick takes one sample if there is something to sample, and returns how long
// to wait for the next look.
func (s *sampler) tick() time.Duration {
	base := s.e.o.MetricsEvery
	run, exist := s.look()
	s.store.Retain(exist)
	if len(run) == 0 {
		s.set(api.SamplerIdle, "", base)
		return idleLook
	}
	interval := max(base, (time.Duration(len(run)) * perMachineInterval).Round(time.Second))
	for i := 0; i < s.trouble && interval < maxBackoff; i++ {
		interval *= 2
	}
	interval = min(interval, maxBackoff)
	if err := s.e.requireReady(); err != nil {
		s.set(api.SamplerNoIncus, strings.TrimPrefix(err.Error(), "Incus is not available: "), interval)
		return min(interval, 5*time.Second)
	}
	for _, c := range run {
		if why := agentContact(c); why != "" {
			s.set(api.SamplerPaused, why, interval)
			return pausedLook
		}
	}

	timeout := min(interval, metricsTimeout)
	ctx, cancel := context.WithTimeout(s.e.ctx, timeout)
	rd, err := s.e.o.Incus.Metrics(ctx)
	cancel()
	if s.e.ctx.Err() != nil {
		return interval
	}
	if err != nil {
		var me *incus.MetricsError
		switch {
		case errors.As(err, &me) && (me.Status == http.StatusForbidden || me.Status == http.StatusNotFound):
			// Not a thing that gets better in a minute: look again rarely.
			s.set(api.SamplerPaused, fmt.Sprintf("Incus refuses to give the metrics (%d): the daemon's identity may not read them, or this Incus has no metrics", me.Status), maxBackoff)
			return maxBackoff
		}
		s.trouble++
		s.e.log.Debug("could not read the metrics of Incus", "error", err, "trouble", s.trouble)
		s.set(api.SamplerBackingOff, "Incus did not give the figures: "+err.Error(), min(interval*2, maxBackoff))
		return min(interval*2, maxBackoff)
	}

	for _, c := range run {
		im := rd.Instances[c.inst]
		if im == nil {
			continue // a gap: Incus had nothing for it (a monitor that was gone)
		}
		at, mono := rd.At, rd.Mono
		// Incus keeps an answer for 8 seconds: a figure it made earlier than
		// the request is from that cache, and was taken when it was made.
		if !im.Built.IsZero() && rd.At.Sub(im.Built) > 2*time.Second {
			at, mono = im.Built, mono-rd.At.Sub(im.Built)
		}
		s.store.Add(metrics.Key{Env: c.env, Machine: c.machine}, c.gen, readingOf(im, c.cfg, c.vm, at, mono))
	}
	s.mu.Lock()
	s.lastAt = rd.At
	s.mu.Unlock()
	if rd.Took > slowAnswer {
		s.trouble++
		s.set(api.SamplerBackingOff, fmt.Sprintf("Incus took %s to answer", rd.Took.Round(100*time.Millisecond)), min(interval*2, maxBackoff))
		return min(interval*2, maxBackoff)
	}
	s.trouble = 0
	s.set(api.SamplerSampling, "", interval)
	return interval
}

// agentContact says why reading the metrics would make Incus talk to a guest
// agent that can't take it ("" when it is safe). A Windows machine is made with
// security.agent.metrics off, which makes Incus read it from the host; one that
// was made before, or by hand, would be contacted at every sample.
func agentContact(c candidate) string {
	if !c.vm || agentapi.GuestOSOfConfig(c.cfg) != agentapi.OSWindows {
		return ""
	}
	if strings.EqualFold(c.cfg["security.agent.metrics"], "false") {
		return ""
	}
	return fmt.Sprintf("the machine %q runs Windows and Incus would ask its agent for the figures at every sample, which a Windows guest agent does not stand; security.agent.metrics is not false on it, and the daemon sets it to false the next time it starts the machine unless a person has set it to true (set it to false to read the machine from the host)", c.machine)
}

// status is what the API says of the sampler.
func (s *sampler) status() api.MetricsSampling {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := api.MetricsSampling{State: s.state, IntervalSeconds: int((s.interval + time.Second/2) / time.Second), Reason: s.reason}
	if !s.lastAt.IsZero() {
		t := s.lastAt
		st.LastSampleAt = &t
	}
	return st
}

// --- Incus's figures as a machine's -----------------------------------------

const (
	reasonNoCPU    = "Incus gave no processor time for this machine (for a container this needs the cpu controller of its cgroup)"
	reasonHostCPU  = "Incus can't see inside this virtual machine without its agent running in it: the processor time it has is only what the hypervisor itself used"
	reasonNoDisk   = "Incus gave no disk figures for this machine (for a container this needs the io controller of its cgroup)"
	reasonNoFS     = "Incus gave no file system figures for this machine (for a container on a pool that shares the host's file system it has none)"
	reasonHostFS   = "Incus gives file system figures of a virtual machine only with its agent running in it"
	reasonNoMemory = "Incus gave no memory figures for this machine"
	reasonNoNet    = "this machine has no network interface that Incus counts"
)

// readingOf makes a machine's reading of what Incus said of its instance. cfg is
// the instance's expanded configuration, for the limits.
func readingOf(im *incus.InstanceMetrics, cfg map[string]string, vm bool, at time.Time, mono time.Duration) metrics.Reading {
	r := metrics.NewReading(at)
	r.Mono, r.Boot = mono, im.Boot
	r.Missing = map[metrics.Figure]string{}
	r.Notes = map[metrics.Figure]string{}
	// A virtual machine that Incus read from the host (its agent is off, or
	// not answering) has no boot time and no processes, and zeros for what the
	// agent would have said: it must not be taken for a guest that says zero.
	host := vm && im.Boot.IsZero() && im.Built.IsZero()
	r.Source = "guest"
	if host {
		r.Source = "host"
	}

	// Processor time.
	switch {
	case host:
		r.Missing[metrics.CPU] = reasonHostCPU
	case im.CPU == nil:
		r.Missing[metrics.CPU] = reasonNoCPU
	default:
		var busy float64
		for mode, v := range im.CPU {
			if mode == "idle" || mode == "iowait" || mode == "steal" {
				continue
			}
			busy += v
		}
		r.CPUTime = busy
		if !ok(busy) || busy > maxFigure {
			r.CPUTime = math.NaN()
			r.Missing[metrics.CPU] = reasonImplausible
		}
	}
	r.CPULimit = cpuLimit(cfg, vm, im)

	// Memory: what is in use without the cache that can be given back is what
	// the limit (or the host) has less what is available.
	if ok(im.MemTotal) && ok(im.MemAvailable) && im.MemTotal > 0 {
		r.MemUsed = math.Max(0, im.MemTotal-im.MemAvailable)
		if !host && ok(im.MemCached) {
			r.MemCached = im.MemCached
		}
		if cfg["limits.memory"] != "" || vm {
			r.MemLimit = im.MemTotal
		}
		if host {
			r.Notes[metrics.Memory] = "what the machine holds on the host: everything the guest has touched, cache included"
		}
	} else {
		r.Missing[metrics.Memory] = reasonNoMemory
	}

	// Disk traffic.
	var rd, wr float64
	have := false
	for _, d := range im.Disk {
		if ok(d.Read) && ok(d.Written) {
			rd += d.Read
			wr += d.Written
			have = true
		}
	}
	if have {
		r.DiskRead, r.DiskWritten = rd, wr
	} else {
		r.Missing[metrics.DiskRead], r.Missing[metrics.DiskWrite] = reasonNoDisk, reasonNoDisk
	}

	// The root file system: "/" if there is one, else the biggest.
	var root *incus.Filesystem
	for i := range im.FS {
		f := &im.FS[i]
		if !ok(f.Size) || !ok(f.Free) {
			continue
		}
		if f.Mountpoint == "/" {
			root = f
			break
		}
		if root == nil || f.Size > root.Size {
			root = f
		}
	}
	switch {
	case root != nil:
		r.FSUsed, r.FSLimit = math.Max(0, root.Size-root.Free), root.Size
	case host:
		r.Missing[metrics.Filesystem] = reasonHostFS
	default:
		r.Missing[metrics.Filesystem] = reasonNoFS
	}

	// Network: every interface but the loopback.
	var rx, tx float64
	haveNet := false
	for _, n := range im.Net {
		if n.Device == "lo" || !ok(n.Rx) || !ok(n.Tx) {
			continue
		}
		rx += n.Rx
		tx += n.Tx
		haveNet = true
	}
	if haveNet {
		r.NetRx, r.NetTx = rx, tx
	} else {
		r.Missing[metrics.NetRx], r.Missing[metrics.NetTx] = reasonNoNet, reasonNoNet
	}
	distrust(&r, im)
	return r
}

// maxFigure is the most a sum of figures may be: above it the figures are not
// of this world, and not for a chart (the metrics package bounds the same).
const maxFigure = 1 << 60

const reasonImplausible = "the figures Incus gave for this machine were not plausible numbers"

// distrust takes out the figures of a group that Incus's answer had a problem
// with: too many devices to total, a series twice, a number that is not one.
// The reason is the figure's, so that the chart says why it has no line. The
// machine is a guest that is not trusted; what it makes up must not turn into
// a wrong figure (or a failure for the others).
func distrust(r *metrics.Reading, im *incus.InstanceMetrics) {
	nan := math.NaN()
	for g, why := range im.Problems {
		why = "the figures for this machine can't be trusted: " + why
		switch g {
		case incus.GroupCPU:
			r.CPUTime = nan
			r.Missing[metrics.CPU] = why
		case incus.GroupMemory:
			r.MemUsed, r.MemCached, r.MemLimit = nan, nan, nan
			r.Missing[metrics.Memory] = why
			delete(r.Notes, metrics.Memory)
		case incus.GroupDisk:
			r.DiskRead, r.DiskWritten = nan, nan
			r.Missing[metrics.DiskRead], r.Missing[metrics.DiskWrite] = why, why
		case incus.GroupFS:
			r.FSUsed, r.FSLimit = nan, nan
			r.Missing[metrics.Filesystem] = why
		case incus.GroupNet:
			r.NetRx, r.NetTx = nan, nan
			r.Missing[metrics.NetRx], r.Missing[metrics.NetTx] = why, why
		}
	}
}

func ok(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// cpuLimit is the processors the machine may use, NaN when it has no limit that
// can be told: limits.cpu as a number or a list of processors, and
// limits.cpu.allowance as a time ("10ms/100ms") or a percentage of those.
func cpuLimit(cfg map[string]string, vm bool, im *incus.InstanceMetrics) float64 {
	n := math.NaN()
	if s := strings.TrimSpace(cfg["limits.cpu"]); s != "" {
		n = countCPUs(s)
	} else if vm {
		// A virtual machine has one processor unless it is given more; the
		// agent says how many the guest sees.
		n = 1
		if ok(im.CPUs) && im.CPUs > 0 {
			n = im.CPUs
		}
	}
	if a := strings.TrimSpace(cfg["limits.cpu.allowance"]); a != "" {
		switch {
		case strings.HasSuffix(a, "%"):
			if p, err := strconv.ParseFloat(strings.TrimSuffix(a, "%"), 64); err == nil && ok(n) && p > 0 {
				return n * p / 100
			}
			return math.NaN() // a share of a number of processors that is not known
		case strings.Contains(a, "/"):
			parts := strings.SplitN(a, "/", 2)
			q, e1 := time.ParseDuration(strings.TrimSpace(parts[0]))
			p, e2 := time.ParseDuration(strings.TrimSpace(parts[1]))
			if e1 == nil && e2 == nil && p > 0 {
				v := float64(q) / float64(p)
				if ok(n) {
					v = math.Min(v, n)
				}
				return v
			}
			return math.NaN()
		}
	}
	return n
}

// countCPUs reads "4" or "0-3,6": the number of processors, NaN if it is neither.
func countCPUs(s string) float64 {
	if v, err := strconv.Atoi(s); err == nil {
		if v > 0 {
			return float64(v)
		}
		return math.NaN()
	}
	total := 0
	for _, part := range strings.Split(s, ",") {
		lo, hi, rng := strings.Cut(strings.TrimSpace(part), "-")
		a, err := strconv.Atoi(lo)
		if err != nil || a < 0 {
			return math.NaN()
		}
		if !rng {
			total++
			continue
		}
		b, err := strconv.Atoi(hi)
		if err != nil || b < a {
			return math.NaN()
		}
		total += b - a + 1
	}
	if total == 0 {
		return math.NaN()
	}
	return float64(total)
}
