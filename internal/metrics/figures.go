// Package metrics keeps what machines use, in memory and in a fixed size.
//
// The sampler gives it readings (the counters and gauges of one machine at one
// moment); it turns the counters into rates, and keeps the last hour every 15
// seconds and the last 24 hours every minute (the mean and the highest value).
// Nothing here knows Incus.
//
// The rules that keep it honest:
//   - A value that is not there is NaN inside and null outside; it is never a
//     zero, and a rate is never made across a break.
//   - A counter that started again (the machine restarted, the source of the
//     figures changed) gives no rate for that step and a new baseline.
//   - Time between two readings is the monotonic time; when the wall clock
//     disagrees (a suspended host, a clock set) the step is a break.
//   - Memory is bounded: a machine has arrays of a fixed size, and there is a
//     limit on the number of machines.
package metrics

import (
	"math"
	"time"

	"github.com/moriyoshi/wei/api"
)

// A figure is one of the series a machine has. The rate figures are made from
// counters; the others are taken as they are.
type figure int

const (
	fCPU figure = iota
	fCPULimit
	fMemUsed
	fMemCached
	fMemLimit
	fDiskRead
	fDiskWrite
	fFSUsed
	fFSLimit
	fNetRx
	fNetTx
	nFigures
)

type figureInfo struct {
	name, unit, desc string
	attrs            map[string]string
	rate             bool // made from a counter
}

var figures = [nFigures]figureInfo{
	fCPU:       {name: api.MetricCPUUsage, unit: "{cpu}", desc: "Processors in use", rate: true},
	fCPULimit:  {name: api.MetricCPULimit, unit: "{cpu}", desc: "The processors the machine may use"},
	fMemUsed:   {name: api.MetricMemoryUsage, unit: "By", desc: "Memory in use, without the cache that can be given back"},
	fMemCached: {name: api.MetricMemoryCached, unit: "By", desc: "Cache that can be given back"},
	fMemLimit:  {name: api.MetricMemoryLimit, unit: "By", desc: "The memory the machine may use"},
	fDiskRead:  {name: api.MetricDiskIO, unit: "By/s", desc: "Bytes read from disks", attrs: map[string]string{api.MetricAttributeDir: api.MetricDirectionRead}, rate: true},
	fDiskWrite: {name: api.MetricDiskIO, unit: "By/s", desc: "Bytes written to disks", attrs: map[string]string{api.MetricAttributeDir: api.MetricDirectionWrite}, rate: true},
	fFSUsed:    {name: api.MetricFilesystemUsage, unit: "By", desc: "Space used on the root file system"},
	fFSLimit:   {name: api.MetricFilesystemLimit, unit: "By", desc: "Size of the root file system"},
	fNetRx:     {name: api.MetricNetworkIO, unit: "By/s", desc: "Bytes received", attrs: map[string]string{api.MetricAttributeDir: api.MetricDirectionReceive}, rate: true},
	fNetTx:     {name: api.MetricNetworkIO, unit: "By/s", desc: "Bytes sent", attrs: map[string]string{api.MetricAttributeDir: api.MetricDirectionSend}, rate: true},
}

// Figure names the figures for a reading's reasons.
type Figure = figure

// The figures a Reading can give a reason for.
const (
	CPU        = fCPU
	Memory     = fMemUsed // also the cache and the limit
	DiskRead   = fDiskRead
	DiskWrite  = fDiskWrite
	Filesystem = fFSUsed // also its size
	NetRx      = fNetRx
	NetTx      = fNetTx
)

// Reading is what one sample says of one machine. A figure that Incus did not
// give is NaN; Missing says why, for the ones a person would ask about.
type Reading struct {
	// At is when the figures were taken, by the wall clock: it places them on the
	// axis.
	At time.Time
	// Mono is the same moment by a clock that only goes forward and doesn't
	// stop (time since the daemon started, from time.Since): the time between
	// two readings is taken from it. Zero: use At.
	Mono time.Duration
	// Boot is when the machine started, if the source knows (zero: unknown).
	// A change means the counters started again.
	Boot time.Time
	// Source tells where the figures come from ("guest": the machine's own
	// view; "host": what the host sees of it). Counters of two sources are not
	// comparable, so a change starts a new baseline.
	Source string

	CPUTime               float64 // seconds of processor time used, in total
	CPULimit              float64 // processors the machine may use; NaN: no limit
	MemUsed, MemCached    float64 // bytes
	MemLimit              float64 // bytes; NaN: no limit
	DiskRead, DiskWritten float64 // bytes, in total
	FSUsed, FSLimit       float64 // bytes
	NetRx, NetTx          float64 // bytes, in total

	// Missing: why a figure has no value. Only for figures that never come
	// for this kind of machine, not for a figure that just failed once.
	Missing map[Figure]string
	// Notes: what a person should know of a figure that is there, such as
	// that memory is read from the host and so counts everything the guest has
	// touched. It goes in the series' description.
	Notes map[Figure]string
}

// NewReading is a reading with every figure missing.
func NewReading(at time.Time) Reading {
	n := math.NaN()
	return Reading{At: at, CPUTime: n, CPULimit: n, MemUsed: n, MemCached: n, MemLimit: n, DiskRead: n, DiskWritten: n, FSUsed: n, FSLimit: n, NetRx: n, NetTx: n}
}

// counters and gauges of a reading by figure.
func (r *Reading) value(f figure) float64 {
	switch f {
	case fCPU:
		return r.CPUTime
	case fCPULimit:
		return r.CPULimit
	case fMemUsed:
		return r.MemUsed
	case fMemCached:
		return r.MemCached
	case fMemLimit:
		return r.MemLimit
	case fDiskRead:
		return r.DiskRead
	case fDiskWrite:
		return r.DiskWritten
	case fFSUsed:
		return r.FSUsed
	case fFSLimit:
		return r.FSLimit
	case fNetRx:
		return r.NetRx
	case fNetTx:
		return r.NetTx
	}
	return math.NaN()
}
