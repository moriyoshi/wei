package engine

import (
	"context"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// LogEvent is one event of a followed machine's logs: a record kept, the status
// of following changed, or (Name "lagged") the reader was too slow and the
// stream ends.
type LogEvent struct {
	Name   string // api.LogEventRecord, LogEventStatus or LogEventLagged
	Record *api.LogRecord
	Status *api.LogStatus
}

// LogFollow is a stream of a machine's log events. Events closes when the
// stream ends (Close, a reader that lagged, the daemon stopping).
type LogFollow interface {
	Events() <-chan LogEvent
	// Lagged says, once Events has closed, that it did because the reader was
	// too slow (the stream then ends with an event "lagged").
	Lagged() bool
	Close()
}

// Logs is what an engine that keeps the logs of machines offers (step 2 of
// .agents/docs/design/observability.md). The REST layer answers 501 for an engine
// that doesn't have it, and the engine answers Unsupported when the daemon has
// no store.
type Logs interface {
	// QueryLogs reads the records kept for a machine.
	QueryLogs(ctx context.Context, env, machine string, q logstore.Query) (api.LogPage, error)
	// FollowLogs streams the records kept from now on that pass the filter; with
	// f.After set, the ones kept since that record come first, none lost and none
	// twice.
	FollowLogs(ctx context.Context, env, machine string, f logstore.Filter) (LogFollow, error)
	// MachineLogStatus says whether logs are on for the machine, from where, and how
	// following goes.
	MachineLogStatus(ctx context.Context, env, machine string) (api.LogStatus, error)
	// EnvironmentLogStatus is that for the machines named (all when none) and
	// what the store holds.
	EnvironmentLogStatus(ctx context.Context, env string, machines []string) (api.EnvironmentLogStatus, error)
	// SetMachineLogs records a person's choice and acts on it at once.
	SetMachineLogs(ctx context.Context, env, machine string, s api.LogSettings) (api.LogStatus, error)
	// DeleteMachineLogs removes every record kept for the machine.
	DeleteMachineLogs(ctx context.Context, env, machine string) (api.LogsDeleted, error)
}
