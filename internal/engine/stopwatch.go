package engine

import (
	"context"
	"time"

	"github.com/moriyoshi/wei/api"
)

// MachineKey names a machine.
type MachineKey struct{ Env, Machine string }

// stopWatchRetry is how long WatchStops waits before following the engine
// again after the stream failed.
const stopWatchRetry = time.Second

// WatchStops follows the engine's state until ctx ends and tells stopped about
// every machine in live that is not running any more, was removed, or whose
// environment was removed. Things that belong to a running machine (shells,
// screens) can't outlive it. live is asked each time, so it may change.
func WatchStops(ctx context.Context, eng Engine, live func() []MachineKey, stopped func(k MachineKey, reason string)) {
	for ctx.Err() == nil {
		if st, err := eng.WatchState(ctx); err == nil {
			followStops(ctx, st, live, stopped)
			st.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(stopWatchRetry):
		}
	}
}

func followStops(ctx context.Context, st StateStream, live func() []MachineKey, stopped func(MachineKey, string)) {
	for {
		ev, err := st.Next(ctx)
		if err != nil {
			return
		}
		switch ev.Kind {
		case api.StateKindSnapshot:
			running := map[MachineKey]bool{}
			for _, e := range ev.Environments {
				for _, m := range e.Machines {
					running[MachineKey{string(e.Name), string(m.Name)}] = m.State == api.StateRunning
				}
			}
			for _, k := range live() {
				if !running[k] {
					stopped(k, "the machine stopped")
				}
			}
		case api.StateKindEnvironment:
			if ev.Environment == nil {
				continue
			}
			e := *ev.Environment
			state := map[string]api.MachineState{}
			for _, m := range e.Machines {
				state[string(m.Name)] = m.State
			}
			for _, k := range live() {
				if k.Env != string(e.Name) {
					continue
				}
				if s, ok := state[k.Machine]; !ok {
					stopped(k, "the machine was removed")
				} else if s != api.StateRunning {
					stopped(k, "the machine stopped")
				}
			}
		case api.StateKindEnvironmentRemoved:
			for _, k := range live() {
				if k.Env == string(ev.Name) {
					stopped(k, "the environment was removed")
				}
			}
		}
	}
}
