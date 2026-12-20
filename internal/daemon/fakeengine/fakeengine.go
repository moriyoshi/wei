// Package fakeengine links the in-memory engine into the daemon: import it
// for its effect. Tests and the developer build (-tags fakeengine, see
// cmd/weid) do; the shipped daemon doesn't.
package fakeengine

import (
	"time"

	"github.com/moriyoshi/wei/internal/daemon"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/isoinspect/isoinspecttest"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/operation"
)

func init() {
	daemon.RegisterFakeInspector(isoinspecttest.Run)
	daemon.RegisterFakeEngine(func(ops *operation.Manager, delay time.Duration, forward string, logs logstore.Store) (engine.Engine, daemon.FakeControl) {
		f := enginetest.New(enginetest.Options{Operations: ops, StepDelay: delay, ForwardAddress: forward, LogStore: logs})
		return f, f
	})
}
