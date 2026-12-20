package daemon

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/operation"
)

// FakeControl is what a test can steer on the in-memory engine.
type FakeControl interface {
	SetStepDelay(d time.Duration)
	FailAt(action api.OpAction, machine, step string, err error)
}

// FakeFactory makes the in-memory engine. The engine and the handle on it are
// the same object.
type FakeFactory func(ops *operation.Manager, stepDelay time.Duration, forwardAddress string, logs logstore.Store) (engine.Engine, FakeControl)

var (
	fakeMu      sync.Mutex
	fakeFactory FakeFactory
)

// RegisterFakeEngine is called by internal/daemon/fakeengine, which only tests
// and the developer build (go build -tags fakeengine) import. The daemon
// itself doesn't import the fake: the shipped binary must not carry it, nor the
// headless screen it uses (scripts/check-release.sh checks that).
func RegisterFakeEngine(f FakeFactory) {
	fakeMu.Lock()
	fakeFactory = f
	fakeMu.Unlock()
}

// FakeInspector is isoinspect.Inspector.Run for the fake engine: which files
// are Windows ISOs without reading real ones.
type FakeInspector func(ctx context.Context, f *os.File, size int64) (*api.WindowsISO, error)

var fakeInspector FakeInspector

// RegisterFakeInspector is RegisterFakeEngine's partner for the ISO inspection.
func RegisterFakeInspector(f FakeInspector) {
	fakeMu.Lock()
	fakeInspector = f
	fakeMu.Unlock()
}

var errNoFake = errors.New("this build has no fake engine (it is for tests: build with -tags fakeengine)")

// logs is the store that logs.store of the configuration names (nil: the fake makes its own memory store).
func newFake(ops *operation.Manager, delay time.Duration, forward string, logs logstore.Store) (engine.Engine, FakeControl, error) {
	fakeMu.Lock()
	f := fakeFactory
	fakeMu.Unlock()
	if f == nil {
		return nil, nil, errNoFake
	}
	e, c := f(ops, delay, forward, logs)
	return e, c, nil
}
