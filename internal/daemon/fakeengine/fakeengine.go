// Package fakeengine links the in-memory engine into the daemon: import it
// for its effect. Tests and the developer build (-tags fakeengine, see
// cmd/weid) do; the shipped daemon doesn't.
package fakeengine

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/moriyoshi/wei/internal/catalog"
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
		// A scenario can take the network away from the catalogue's builds (the file OfflineFile in the folder of ProxiesDirEnv).
		f.SetCatalogBuildCheck(func(*catalog.Plan) error {
			if d := os.Getenv(ProxiesDirEnv); d != "" {
				if _, err := os.Stat(filepath.Join(d, OfflineFile)); err == nil {
					return errors.New("apt-get update failed: the build machine could not reach deb.debian.org:80 (no network)")
				}
			}
			return nil
		})
		pollOTLP(f)
		eg := newPlugFake(newVolFake(newIntroFake(newSSHFake(newEgressFake(f)))))
		return eg, eg
	})
}
