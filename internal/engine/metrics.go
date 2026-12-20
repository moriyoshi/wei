package engine

import (
	"context"
	"time"

	"github.com/moriyoshi/wei/api"
)

// MetricsQuery is what a chart asks for. Zero fields take the defaults of the
// API (the last hour, as fine as the figures are kept).
type MetricsQuery struct {
	Since, Until time.Time
	// Step is the seconds between points; 0 is the default.
	Step int
}

// Metrics is what an engine that keeps figures of machines offers. The REST
// layer answers 501 for an engine that doesn't have it.
type Metrics interface {
	// MachineMetrics is the series of one machine, NotFound for a machine
	// that doesn't exist, Invalid (naming the field) for a window that is not
	// allowed.
	MachineMetrics(ctx context.Context, env, machine string, q MetricsQuery) (api.MachineMetrics, error)
	// EnvironmentMetrics is the latest values of the machines of an
	// environment, or of those named when there are some.
	EnvironmentMetrics(ctx context.Context, env string, machines []string) (api.MetricsLatest, error)
}
