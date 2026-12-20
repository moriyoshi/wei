package daemon

import (
	"time"

	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/operation"
)

// The in-memory engine, linked into this package's tests only. Other
// packages' tests import internal/daemon/fakeengine, which would be an import
// cycle here.
func init() {
	RegisterFakeEngine(func(ops *operation.Manager, delay time.Duration, forward string, logs logstore.Store) (engine.Engine, FakeControl) {
		f := enginetest.New(enginetest.Options{Operations: ops, StepDelay: delay, ForwardAddress: forward, LogStore: logs})
		return f, f
	})
}
