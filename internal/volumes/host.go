package volumes

import (
	"context"
	"errors"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
)

// EngineHost is a Host over an engine: the machines come from the environment's view, and the devices from the engine's Volumer
// (nil: an engine without one attaches nothing, and says every volume is attached; the fake daemon's).
type EngineHost struct {
	Engine  engine.Engine
	Volumer engine.Volumer
	// Projector puts the files of config and secret volumes into machines (nil: they are unsupported).
	Projector engine.VolumeProjector
}

var (
	_ Host       = EngineHost{}
	_ Projecting = EngineHost{}
)

// Machines implements Host.
func (h EngineHost) Machines(ctx context.Context, env string) ([]MachineInfo, error) {
	e, err := h.Engine.GetEnvironment(ctx, env)
	if err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) && ee.Kind == engine.KindNotFound {
			return nil, ErrNoEnvironment
		}
		return nil, err
	}
	var out []MachineInfo
	for _, m := range e.Machines {
		if m.State == api.StateNotCreated {
			continue
		}
		out = append(out, MachineInfo{Name: string(m.Name), Type: m.Type, Running: m.State == api.StateRunning})
	}
	return out, nil
}

// Apply implements Host.
func (h EngineHost) Apply(ctx context.Context, env, machine string) ([]engine.VolumeAttach, error) {
	if h.Volumer == nil {
		return nil, nil
	}
	return h.Volumer.VolumeApply(ctx, env, machine)
}

// Support implements Host.
func (h EngineHost) Support(ctx context.Context, env, machine string) string {
	if h.Volumer == nil {
		return ""
	}
	return h.Volumer.VolumeSupport(ctx, env, machine)
}

var errNoProjector = errors.New("this engine can't put files into machines")

// Attach implements Projecting.
func (h EngineHost) Attach(ctx context.Context, env, machine string) (*mux.Session, error) {
	if h.Projector == nil {
		return nil, errNoProjector
	}
	return h.Projector.VolumeAttach(ctx, env, machine)
}

// Project implements Projecting.
func (h EngineHost) Project(ctx context.Context, env, machine, name string, p agentapi.VolumeProjection) (*agentapi.VolumeProjected, error) {
	if h.Projector == nil {
		return nil, errNoProjector
	}
	return h.Projector.VolumeProject(ctx, env, machine, name, p)
}

// Unproject implements Projecting.
func (h EngineHost) Unproject(ctx context.Context, env, machine, name string) error {
	if h.Projector == nil {
		return errNoProjector
	}
	return h.Projector.VolumeUnproject(ctx, env, machine, name)
}

// OS implements Projecting.
func (h EngineHost) OS(ctx context.Context, env, machine string) agentapi.GuestOS {
	if h.Projector == nil {
		return ""
	}
	return h.Projector.VolumeOS(ctx, env, machine)
}

// Changes implements Projecting: a signal whenever the engine's state stream says an environment changed (a machine started or
// stopped), so that a machine that has just started is brought up to date at once and not at the next pass.
func (h EngineHost) Changes(ctx context.Context) <-chan struct{} {
	if h.Engine == nil || h.Projector == nil {
		return nil
	}
	ws, err := h.Engine.WatchState(ctx)
	if err != nil {
		return nil
	}
	out := make(chan struct{}, 1)
	go func() {
		defer ws.Close()
		defer close(out)
		last := map[string]api.MachineState{}
		for {
			ev, err := ws.Next(ctx)
			if err != nil {
				return
			}
			if ev.Kind != api.StateKindEnvironment || ev.Environment == nil {
				continue
			}
			changed := false
			for _, m := range ev.Environment.Machines {
				k := string(ev.Environment.Name) + "/" + string(m.Name)
				if last[k] != m.State {
					last[k] = m.State
					changed = true
				}
			}
			if changed {
				select {
				case out <- struct{}{}:
				default:
				}
			}
		}
	}()
	return out
}
