package api

import (
	"encoding/json"
	"math"
	"time"
)

// Metrics of machines: what each machine uses, sampled by the daemon from
// Incus, with nothing in the guest. The figures are kept in memory for the last
// 24 hours and are lost when the daemon restarts (.agents/docs/design/observability.md).
//
// A figure that is not there is never a zero: it is a null in a series (a gap:
// the machine did not run, a sample was missed, a counter started again) or an
// entry in `unavailable` with the reason in words (Incus does not give it for
// this kind of machine). The names follow OpenTelemetry's semantic conventions
// for system metrics.

// Names of the series, and what they measure.
const (
	MetricCPUUsage         = "system.cpu.usage"        // {cpu}: processors in use
	MetricCPULimit         = "system.cpu.limit"        // {cpu}: the machine's limit, when it has one
	MetricMemoryUsage      = "system.memory.usage"     // By: memory in use, without the cache that can be given back
	MetricMemoryCached     = "system.memory.cached"    // By: the cache that can be given back
	MetricMemoryLimit      = "system.memory.limit"     // By: the machine's limit, when it has one
	MetricDiskIO           = "system.disk.io"          // By/s, attribute direction=read|write
	MetricFilesystemUsage  = "system.filesystem.usage" // By: space used on the machine's root file system
	MetricFilesystemLimit  = "system.filesystem.limit" // By: its size
	MetricNetworkIO        = "system.network.io"       // By/s, attribute direction=receive|transmit
	MetricAttributeDir     = "direction"               //
	MetricDirectionRead    = "read"                    //
	MetricDirectionWrite   = "write"                   //
	MetricDirectionReceive = "receive"                 //
	MetricDirectionSend    = "transmit"                //
	MetricsMaxPoints       = 1440                      // the most points an answer has
	MetricsRawStep         = 15                        // seconds between the figures kept for the last hour
	MetricsRollupStep      = 60                        // seconds between the figures kept for the last 24 hours
	MetricsRawKept         = time.Hour                 // how long the figures every 15 seconds are kept
	MetricsRollupKept      = 24 * time.Hour            // how long the figures every minute are kept
)

// MetricValue is one value of a series: a number, or null where there is none.
type MetricValue float64

// NoMetric is the value of a gap.
var NoMetric = MetricValue(math.NaN())

// Has reports whether there is a value.
func (v MetricValue) Has() bool { return !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0) }

// MarshalJSON gives null for a gap.
func (v MetricValue) MarshalJSON() ([]byte, error) {
	if !v.Has() {
		return []byte("null"), nil
	}
	return json.Marshal(float64(v))
}

// UnmarshalJSON reads null as a gap.
func (v *MetricValue) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*v = NoMetric
		return nil
	}
	var f float64
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	*v = MetricValue(f)
	return nil
}

// MetricSeries is one chart line. Its Values (and Max) have one entry for each
// of the answer's Times.
type MetricSeries struct {
	Name        string            `json:"name"`
	Unit        string            `json:"unit"`
	Description string            `json:"description,omitempty"`
	Attributes  map[string]string `json:"attributes,omitempty"`
	// Values: the mean over the step, or the value itself where a step is one
	// sample. Null: no value.
	Values []MetricValue `json:"values"`
	// Max: the highest value in the step. Only when the step is more than
	// MetricsRawStep seconds; null where there is none.
	Max []MetricValue `json:"max,omitempty"`
}

// MetricUnavailable says why a figure has no series, or has no value now.
type MetricUnavailable struct {
	Name       string            `json:"name"`
	Attributes map[string]string `json:"attributes,omitempty"`
	Reason     string            `json:"reason"`
}

// MetricOperation is an operation that ran in the window, for marking on a
// chart.
type MetricOperation struct {
	ID         string     `json:"id"`
	Action     OpAction   `json:"action"`
	Status     OpStatus   `json:"status"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// SamplerState says what the sampler does.
type SamplerState string

const (
	SamplerSampling   SamplerState = "sampling"    // taking a sample every `interval_seconds`
	SamplerIdle       SamplerState = "idle"        // no machine runs: nothing is sampled
	SamplerBackingOff SamplerState = "backing_off" // Incus answered badly or slowly: the interval grew
	SamplerPaused     SamplerState = "paused"      // reading would harm a machine; `reason` says which
	SamplerNoIncus    SamplerState = "no_incus"    // Incus can't be reached
)

// MetricsSampling describes the sampler, so that a chart can say why it is empty.
type MetricsSampling struct {
	State           SamplerState `json:"state"`
	IntervalSeconds int          `json:"interval_seconds"`
	LastSampleAt    *time.Time   `json:"last_sample_at,omitempty"`
	Reason          string       `json:"reason,omitempty"`
}

// MachineMetrics is the answer for one machine.
type MachineMetrics struct {
	Machine Name      `json:"machine"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	// StepSeconds is the distance between Times, which may be more than the
	// step asked for: the figures are kept every 15 seconds for the last hour and
	// every minute for 24 hours.
	StepSeconds int `json:"step_seconds"`
	// Times are the starts of the steps, in seconds since 1970, ascending.
	Times  []int64        `json:"times"`
	Series []MetricSeries `json:"series"`
	// Unavailable lists the figures Incus does not give for this machine now.
	Unavailable []MetricUnavailable `json:"unavailable"`
	Operations  []MetricOperation   `json:"operations"`
	// Restarts are the times at which the machine started again, so that the
	// counters began anew: the lines are broken there.
	Restarts []int64 `json:"restarts"`
	// HistorySince is when the daemon began to keep this machine's figures. The
	// chart before that is empty because there was nothing to keep, not because
	// the machine was idle: the daemon restarted, or the machine is new.
	HistorySince *time.Time      `json:"history_since,omitempty"`
	Sampling     MetricsSampling `json:"sampling"`
}

// MetricLatest is the last value of one figure.
type MetricLatest struct {
	Name       string            `json:"name"`
	Unit       string            `json:"unit"`
	Attributes map[string]string `json:"attributes,omitempty"`
	Value      MetricValue       `json:"value"`
}

// MachineLatest is what the last sample of one machine said.
type MachineLatest struct {
	Machine Name `json:"machine"`
	// At is when the sample was taken; absent when there is none.
	At          *time.Time          `json:"at,omitempty"`
	Values      []MetricLatest      `json:"values"`
	Unavailable []MetricUnavailable `json:"unavailable"`
}

// MetricsLatest is the answer for the machines of an environment.
type MetricsLatest struct {
	Machines []MachineLatest `json:"machines"`
	Sampling MetricsSampling `json:"sampling"`
}

// MachineTrend is what one machine uses over a window, for the small charts
// in a list: processors, memory, disk (read and write) and network (receive and
// transmit). Each series has one entry for each of Times (null where there is
// none), and is empty when the machine has no such figure (it does not run, or
// Incus does not give it).
type MachineTrend struct {
	Machine Name          `json:"machine"`
	Times   []int64       `json:"times"`
	CPU     []MetricValue `json:"cpu"`
	Memory  []MetricValue `json:"memory"`

	DiskRead        []MetricValue `json:"disk_read"`
	DiskWrite       []MetricValue `json:"disk_write"`
	NetworkReceive  []MetricValue `json:"network_receive"`
	NetworkTransmit []MetricValue `json:"network_transmit"`
}

// MetricsTrend is the answer for the machines of an environment: only the
// figures a list shows, over the same window, in one answer.
type MetricsTrend struct {
	Start       time.Time       `json:"start"`
	End         time.Time       `json:"end"`
	StepSeconds int             `json:"step_seconds"`
	Machines    []MachineTrend  `json:"machines"`
	Sampling    MetricsSampling `json:"sampling"`
}
