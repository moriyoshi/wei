package incusengine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/state"
	"github.com/moriyoshi/wei/internal/winbox"
)

func (e *Engine) storedSpec(env string) (state.StoredSpec, error) {
	s, err := e.o.Store.GetSpec(env)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return s, engine.NotFound("no environment named %q", env)
		}
		return s, err
	}
	return s, nil
}

// ListEnvironments implements engine.Engine.
func (e *Engine) ListEnvironments(ctx context.Context) ([]api.Environment, error) {
	specs, err := e.o.Store.ListSpecs()
	if err != nil {
		return nil, err
	}
	out := make([]api.Environment, 0, len(specs))
	for _, s := range specs {
		if v, ok := e.envView(s.Name); ok {
			out = append(out, v)
		}
	}
	return out, nil
}

// GetEnvironment implements engine.Engine.
func (e *Engine) GetEnvironment(ctx context.Context, env string) (api.Environment, error) {
	if _, err := e.storedSpec(env); err != nil {
		return api.Environment{}, err
	}
	v, _ := e.envView(env)
	return v, nil
}

// GetEnvironmentSpec implements engine.Engine.
func (e *Engine) GetEnvironmentSpec(ctx context.Context, env string) (api.EnvironmentSpec, error) {
	s, err := e.storedSpec(env)
	return s.Spec, err
}

// PutEnvironment implements engine.Engine. Changing a spec never touches
// machines; `:reload` applies it.
func (e *Engine) PutEnvironment(ctx context.Context, env string, spec api.EnvironmentSpec) (api.Environment, error) {
	if errs := e.checkSpec(spec); len(errs) > 0 {
		return api.Environment{}, engine.Invalid(errs, "the spec has %d problem(s) this daemon can't honour: %s", len(errs), errs.Error())
	}
	if _, err := e.o.Store.PutSpec(env, spec, time.Now()); err != nil {
		return api.Environment{}, err
	}
	v, _ := e.envView(env)
	e.publishView(env, v)
	return v, nil
}

// DeleteEnvironment implements engine.Engine.
func (e *Engine) DeleteEnvironment(ctx context.Context, env string) error {
	if _, err := e.storedSpec(env); err != nil {
		return err
	}
	v, _ := e.envView(env)
	for _, m := range v.Machines {
		if m.State != api.StateNotCreated {
			return engine.Conflict("machine %q still exists; destroy it first", m.Name)
		}
	}
	if err := e.o.Store.DeleteSpec(env); err != nil {
		return err
	}
	e.forgetPublished(env)
	e.bus.Publish(api.StateEvent{Kind: api.StateKindEnvironmentRemoved, Name: api.Name(env)})
	return nil
}

// machineRef finds a machine of an environment, in the spec or orphaned.
func (e *Engine) machineRef(env, name string) (api.Machine, error) {
	if env == winbox.BuildEnvironment {
		return e.buildMachine(context.Background(), name)
	}
	if _, err := e.storedSpec(env); err != nil {
		return api.Machine{}, err
	}
	v, _ := e.envView(env)
	for _, m := range v.Machines {
		if string(m.Name) == name {
			return m, nil
		}
	}
	return api.Machine{}, engine.NotFound("no machine named %q in environment %q", name, env)
}

// GetMachine implements engine.Engine. The addresses of a running machine
// change without an event, so it is read afresh.
func (e *Engine) GetMachine(ctx context.Context, env, name string) (api.Machine, error) {
	if _, err := e.machineRef(env, name); err != nil {
		return api.Machine{}, err
	}
	if e.requireReady() == nil {
		e.refresh(ctx, machine.InstanceName(env, name))
	}
	return e.machineRef(env, name)
}

// ListSnapshots implements engine.Engine.
func (e *Engine) ListSnapshots(ctx context.Context, env, name string) ([]api.Snapshot, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return nil, err
	}
	out := []api.Snapshot{}
	if m.State == api.StateNotCreated {
		return out, nil
	}
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	snaps, err := e.o.Incus.ListSnapshots(ctx, m.Instance)
	if err != nil {
		return nil, wrap(err)
	}
	for _, s := range snaps {
		n := shortSnapshot(s.Name, m.Instance)
		if isTempSnapshot(n) {
			continue // only a step of an environment snapshot
		}
		out = append(out, api.Snapshot{Name: api.Name(n), CreatedAt: s.CreatedAt, Stateful: s.Stateful})
	}
	return out, nil
}

func shortSnapshot(name, instance string) string {
	return strings.TrimPrefix(name, instance+"/")
}

// checkSpec finds what this engine can't do with a spec, from the spec and the
// daemon's configuration alone, so the problem is reported when the spec is
// stored and not halfway through `up`. What depends on live state (ports in
// use, host subnets, sub-ids, missing folders) is checked by `up`.
func (e *Engine) checkSpec(spec api.EnvironmentSpec) api.FieldErrors {
	var errs api.FieldErrors
	add := func(ptr, format string, args ...any) {
		errs = append(errs, api.FieldError{Pointer: ptr, Reason: fmt.Sprintf(format, args...)})
	}
	for i, m := range spec.Machines {
		mp := fmt.Sprintf("/machines/%d", i)
		if err := box.CheckName(string(m.Box)); err != nil {
			add(mp+"/box", "%s", err.Error())
		} else if catalog.IsCatalogName(string(m.Box)) {
			errs = append(errs, e.catalogSpecErrors(i, m)...)
		}
		errs = append(errs, e.catalogSet().ParameterErrors(mp, m)...)
		errs = append(errs, e.catalogSet().GrantErrors(mp, m)...)
		if _, err := machine.PlanFolders(m); err != nil {
			add(mp+"/synced_folders", "%s", err.Error())
		}
		for j, n := range m.Networks {
			f := n.Forwarded
			if f == nil || e.o.Reserved == nil {
				continue
			}
			ip := f.HostIP
			if ip == "" {
				ip = e.o.Config.ForwardAddress
			}
			proto := string(f.Protocol)
			if proto == "" {
				proto = "tcp"
			}
			if e.o.Reserved(ip, f.Host, proto) {
				add(fmt.Sprintf("%s/networks/%d/host", mp, j), "port %d is reserved for the web UI or the Incus API", f.Host)
			}
		}
	}
	return errs
}
