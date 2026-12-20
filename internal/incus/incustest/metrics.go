package incustest

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/lxc/incus/v7/shared/api"
	"github.com/lxc/incus/v7/shared/units"

	"github.com/moriyoshi/wei/internal/incus"
)

// What GET /1.0/metrics does, as Incus 7.7 does it (internal/server/instance
// drivers and cmd/incusd/api_metrics.go), for what a sampler has to cope with:
//
//   - the answer is kept for 8 seconds, so a second request within that time
//     gets the same figures (Built does not move);
//   - a stopped instance is not in it; a restarted one has counters that begin
//     again and a new boot time;
//   - memory is the cgroup's: MemTotal is the limit (or the host's memory) and
//     MemAvailable is what is left once the cache that can be given back is
//     counted out;
//   - without the io or the cpuset controller of the cgroup there are no disk
//     figures; on a directory pool a container has no file system figures;
//   - a virtual machine whose agent is not answering (or whose agent metrics are
//     off: security.agent.metrics=false) is read from the host: the processor
//     time is only what QEMU itself used, memory is what QEMU holds, and the
//     rest is zero or missing, with no boot time and no process count;
//   - reading a Windows virtual machine with its agent's metrics on makes Incus
//     talk to the agent, which is a contact (windowsagent.go).

// MetricsLoad is what an instance does: the fake's counters follow it.
type MetricsLoad struct {
	CPU                 float64 // processors in use
	MemUsed, MemCached  int64   // bytes
	Rx, Tx              float64 // bytes a second received and sent by the machine
	DiskRead, DiskWrite float64 // bytes a second
	FSSize, FSUsed      int64   // the root file system, bytes; 0: not given
}

type mcounters struct {
	boots              int
	at, boot           time.Time
	cpu, rx, tx, rd, w float64
}

type metricsFake struct {
	clock      func() time.Time
	epoch      time.Time
	load       map[string]MetricsLoad
	ctr        map[string]*mcounters
	built      time.Time
	cache      map[string]*incus.InstanceMetrics
	delay      time.Duration
	noIO, noFS bool
	hostMemory int64
	builds     int
	requests   int
	inFlight   int
	maxFlight  int
	text       map[string]string
}

func (f *Fake) mfLocked() *metricsFake {
	if f.metrics == nil {
		f.metrics = &metricsFake{clock: time.Now, epoch: time.Now(), load: map[string]MetricsLoad{}, ctr: map[string]*mcounters{}, hostMemory: 16 << 30}
	}
	return f.metrics
}

// SetMetricsClock sets the time the metrics are made at (default: the real
// time), so that a test can say how much time has gone by.
func (f *Fake) SetMetricsClock(now func() time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.mfLocked()
	m.clock, m.epoch = now, now()
}

// SetLoad says what an instance does from now on. The counters keep what the
// earlier load made until now.
func (f *Fake) SetLoad(name string, l MetricsLoad) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.mfLocked()
	if fi := f.insts[name]; fi != nil {
		m.advance(name, fi, m.clock())
	}
	m.load[name] = l
}

// MetricsWithout leaves out the disk figures (the cgroup has no io controller,
// as in the test environment) and the file system figures (a directory pool
// shares the host's).
func (f *Fake) MetricsWithout(io, fs bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.mfLocked()
	m.noIO, m.noFS = io, fs
}

// SetMetricsDelay makes Incus take that long to answer.
func (f *Fake) SetMetricsDelay(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mfLocked().delay = d
}

// MetricsBuilds is how many times the figures were made (a request answered
// from the cache is not one), MetricsRequests how many were asked for.
func (f *Fake) MetricsBuilds() int { f.mu.Lock(); defer f.mu.Unlock(); return f.mfLocked().builds }

// MetricsRequests: see MetricsBuilds.
func (f *Fake) MetricsRequests() int { f.mu.Lock(); defer f.mu.Unlock(); return f.mfLocked().requests }

// advance moves an instance's counters to now with the load it has had.
func (m *metricsFake) advance(name string, fi *finst, now time.Time) *mcounters {
	c := m.ctr[name]
	if c == nil || c.boots != fi.boots {
		c = &mcounters{boots: fi.boots, at: now, boot: now}
		m.ctr[name] = c
		return c
	}
	if dt := now.Sub(c.at).Seconds(); dt > 0 {
		l := m.load[name]
		c.cpu += l.CPU * dt
		c.rx += l.Rx * dt
		c.tx += l.Tx * dt
		c.rd += l.DiskRead * dt
		c.w += l.DiskWrite * dt
		c.at = now
	}
	return c
}

// Metrics implements incus.API.
func (f *Fake) Metrics(ctx context.Context) (incus.MetricsReading, error) {
	if err := f.begin("Metrics", ""); err != nil {
		return incus.MetricsReading{}, err
	}
	f.mu.Lock()
	m := f.mfLocked()
	delay := m.delay
	m.inFlight++
	m.maxFlight = max(m.maxFlight, m.inFlight)
	f.mu.Unlock()
	defer func() { f.mu.Lock(); m.inFlight--; f.mu.Unlock() }()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return incus.MetricsReading{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := m.clock()
	m.requests++
	if m.cache == nil || now.Sub(m.built) >= 8*time.Second || now.Before(m.built) {
		m.cache = map[string]*incus.InstanceMetrics{}
		m.built = now
		m.builds++
		for name, fi := range f.insts {
			if fi.inst.StatusCode != api.Running && fi.inst.StatusCode != api.Frozen {
				delete(m.ctr, name)
				continue
			}
			m.cache[name] = m.make(name, fi, now)
		}
	}
	out := incus.MetricsReading{At: now, Mono: now.Sub(m.epoch) + time.Hour, Instances: map[string]*incus.InstanceMetrics{}}
	for n, v := range m.cache {
		c := *v
		out.Instances[n] = &c
	}
	return out, nil
}

// SetMetricsText makes Incus say what the text says of an instance, as the
// text of Prometheus it writes (a guest that makes up its figures, names its
// devices to look like lines or other machines, or has more than anyone has).
// The text goes through the parser of the real Conn.
func (f *Fake) SetMetricsText(name, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.mfLocked()
	if m.text == nil {
		m.text = map[string]string{}
	}
	m.text[name] = text
}

func (m *metricsFake) make(name string, fi *finst, now time.Time) *incus.InstanceMetrics {
	c := m.advance(name, fi, now)
	if t, ok := m.text[name]; ok {
		if im := incus.ParseMetrics(t)[name]; im != nil {
			return im
		}
	}
	l := m.load[name]
	nan := math.NaN()
	im := &incus.InstanceMetrics{Name: name, Type: "container", CPUs: nan, MemTotal: nan, MemAvailable: nan, MemFree: nan, MemCached: nan, Procs: nan}
	vm := fi.inst.Type == string(api.InstanceTypeVM)
	if vm {
		im.Type = "virtual-machine"
	}
	cfg := fi.inst.Config
	limit := m.hostMemory
	if s := cfg["limits.memory"]; s != "" {
		if b, err := units.ParseByteSizeString(s); err == nil {
			limit = b
		}
	}
	if vm && (fi.firstBoot || strings.EqualFold(cfg["security.agent.metrics"], "false")) {
		// Read from the host, as getQemuMetrics does.
		im.CPU = map[string]float64{"user": c.cpu * 0.02, "system": c.cpu * 0.01}
		rss := min(l.MemUsed+l.MemCached, limit)
		im.MemTotal, im.MemAvailable, im.MemFree = float64(limit), float64(limit-rss), float64(limit-rss)
		im.MemCached, im.Procs, im.CPUs = 0, 0, 0
		if !m.noIO {
			im.Disk = []incus.DiskIO{{Device: "root", Read: c.rd, Written: c.w}}
		}
		im.Net = []incus.NetIO{{Device: "eth0", Rx: c.tx, Tx: c.rx}} // the host's counters, reversed
		return im
	}
	im.Built, im.Boot = now.Truncate(time.Second), c.boot.Truncate(time.Second)
	im.Procs = 14
	im.CPU = map[string]float64{"user": c.cpu * 0.7, "system": c.cpu * 0.3}
	if vm {
		im.CPU["idle"] = 3600 // a guest reports the time it idled too
		im.CPUs = 2
	}
	im.MemTotal = float64(limit)
	im.MemAvailable = float64(limit - l.MemUsed)
	im.MemFree = float64(limit - l.MemUsed - l.MemCached)
	im.MemCached = float64(l.MemCached)
	if !m.noIO {
		im.Disk = []incus.DiskIO{{Device: "8:0", Read: c.rd, Written: c.w}}
	}
	if (vm || !m.noFS) && l.FSSize > 0 {
		im.FS = []incus.Filesystem{{Device: "/dev/sda2", Mountpoint: "/", Type: "ext4", Size: float64(l.FSSize), Free: float64(l.FSSize - l.FSUsed), Avail: float64(l.FSSize - l.FSUsed)}}
	}
	im.Net = []incus.NetIO{{Device: "lo", Rx: 1000, Tx: 1000}, {Device: "eth0", Rx: c.rx, Tx: c.tx}}
	return im
}

// MetricsInFlightMax is the most requests that were being answered at once.
func (f *Fake) MetricsInFlightMax() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mfLocked().maxFlight
}

// SetInstanceConfig sets one key of an instance's own configuration, as a
// person with the incus command would (and so as Incus would, with no event
// for the daemon to learn of it by other than its next read).
func (f *Fake) SetInstanceConfig(name, key, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fi := f.insts[name]; fi != nil {
		if fi.inst.Config == nil {
			fi.inst.Config = map[string]string{}
		}
		if fi.inst.ExpandedConfig == nil {
			fi.inst.ExpandedConfig = map[string]string{}
		}
		if value == "" {
			delete(fi.inst.Config, key)
			delete(fi.inst.ExpandedConfig, key)
			return
		}
		fi.inst.Config[key] = value
		fi.inst.ExpandedConfig[key] = value
	}
}
