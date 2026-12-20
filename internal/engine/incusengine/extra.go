package incusengine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/provisioner"
)

// startOne starts an operation on one machine.
func (e *Engine) startOne(env, name string, action api.OpAction, params any, w work) (api.Operation, error) {
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	return e.o.Ops.Start(operation.Spec{Action: action, Environment: env, Machines: []string{name}, Params: params,
		Run: func(ctx context.Context, op *operation.Op) error {
			return w(ctx, e.newMC(env, name, op, false))
		}})
}

// Upload implements engine.Engine.
func (e *Engine) Upload(ctx context.Context, env, name string, req api.UploadRequest) (api.Operation, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return api.Operation{}, err
	}
	if m.State != api.StateRunning {
		return api.Operation{}, engine.Conflict("machine %q is not running", name)
	}
	return e.startOne(env, name, api.ActionUpload, req, func(ctx context.Context, m *mc) error {
		spec, _, err := m.spec()
		if err != nil {
			return m.errf(err)
		}
		a, err := m.waitAgent(ctx, m.bootLimit(spec, nil))
		if err != nil {
			return m.errf(err)
		}
		user := spec.SSH.User
		if user == "" {
			user = api.DefaultSSHUser
		}
		m.step("Copying upload to %s", req.Destination)
		r := &provisioner.Runner{Agent: a, Uploads: uploads{e.o.Store}}
		return m.errf(r.PutUpload(ctx, string(req.Upload), string(req.Destination), user, false))
	})
}

// Package implements engine.Engine: a halted machine is copied as it is; a running one needs the request to say how (Live: from a snapshot of it,
// crash-consistent; StopFirst: halt it, cleanly, first). The box is never a copy of the machine's identity: see boxfrom.go.
func (e *Engine) Package(ctx context.Context, env, name string, req api.PackageRequest) (api.Operation, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return api.Operation{}, err
	}
	switch m.State {
	case api.StatePoweroff:
	case api.StateRunning:
		if !req.Live && !req.StopFirst {
			return api.Operation{}, engine.Conflict("machine %q is running: stop it first (stop_first, `package --stop`) for a clean copy, or make the box from a snapshot of the running machine (live, `package --live`), which is crash-consistent: as if its power had been cut", name)
		}
	default:
		return api.Operation{}, engine.Conflict("machine %q must be halted or running to be packaged; it is %s", name, m.State)
	}
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	if err := box.CheckReserved(string(req.Box)); err != nil {
		return api.Operation{}, engine.Invalid(api.FieldErrors{{Pointer: "/box", Reason: err.Error()}}, "%s", err.Error())
	}
	if inst := e.instanceFor(env, name); m.State == api.StateRunning && req.Live && inst != nil && agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
		return api.Operation{}, engine.Invalid(api.FieldErrors{{Pointer: "/live", Reason: "a Windows machine is packaged halted: use stop_first, or halt it"}},
			"a Windows machine is packaged halted: use stop_first, or halt it")
	}
	alias := box.LocalAlias(string(req.Box), "", m.Type)
	if img, err := e.boxExists(ctx, alias, m.Type); err != nil {
		return api.Operation{}, err
	} else if img != nil {
		return api.Operation{}, engine.Conflict("box %q already exists; remove it first", req.Box)
	}
	return e.startOne(env, name, api.ActionPackage, req, func(ctx context.Context, m *mc) error {
		inst, _, err := m.current(ctx)
		if err != nil {
			return m.errf(err)
		}
		if inst == nil {
			return m.errf(errors.New("the machine is not created"))
		}
		if req.StopFirst && inst.StatusCode != iapi.Stopped {
			m.step("Stopping the machine first, so that the box is a clean copy of it (it stays stopped)")
			if err := m.halt(ctx, false); err != nil {
				return m.errf(err)
			}
			if inst, _, err = m.current(ctx); err != nil || inst == nil {
				return m.errf(errors.Join(err, errors.New("the machine is gone")))
			}
		}
		live := inst.StatusCode != iapi.Stopped
		windows := agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows
		switch {
		case live && !req.Live:
			return m.errf(errors.New("the machine is running (it started again since the request was accepted): stop it, or ask for a live copy"))
		case live && windows:
			return m.errf(errors.New("a Windows machine is packaged halted"))
		case live && inst.StatusCode != iapi.Running:
			return m.errf(fmt.Errorf("the machine is %s: resume it, or halt it", strings.ToLower(inst.Status)))
		}
		if err := m.scrubSignIn(ctx, inst); err != nil {
			return m.errf(err)
		}
		typ := api.MachineContainer
		if inst.Type == string(iapi.InstanceTypeVM) {
			typ = api.MachineVM
		}
		alias := box.LocalAlias(string(req.Box), "", typ)
		props := box.Props(string(req.Box), "")
		// Compressed with zstd, or stored as it is where the host has none (JOURNAL.md, 2026-12-28). The box stays on the daemon's Incus: no
		// file leaves it, so no other tool reads the image's compression.
		props["description"] = fmt.Sprintf("packaged from %s/%s", m.env, m.name)
		if live {
			props["description"] += " while it ran"
		}
		if windows {
			// As before: a Windows machine's image is not changed (a sealed copy is for the systems that have a Linux agent's `seal`).
			m.step("Packaging")
			if _, err := m.incus().PublishInstance(ctx, m.inst, alias, props, incus.PublishWithZstd()); err != nil {
				return m.errf(wrap(err))
			}
		} else if err := m.sealedBox(ctx, inst, live, alias, props); err != nil {
			return m.errf(err)
		}
		if err := e.storeNewBoxSuggestions(alias, req.SuggestedPlugins); err != nil {
			// The box is there; what could not be written is the list of plugins it suggests, which `box plugins` sets again.
			m.step("The box was made, but the plugins it suggests could not be saved: %v", err)
		}
		e.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
		return nil
	})
}

// SaveSnapshot implements engine.Engine.
func (e *Engine) SaveSnapshot(ctx context.Context, env, name, snap string, req api.SnapshotSaveRequest) (api.Operation, error) {
	if err := checkSnapshotName(snap); err != nil {
		return api.Operation{}, err
	}
	m, err := e.machineRef(env, name)
	if err != nil {
		return api.Operation{}, err
	}
	if m.State == api.StateNotCreated {
		return api.Operation{}, engine.Conflict("machine %q has not been created", name)
	}
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	exists, err := e.hasSnapshot(ctx, m.Instance, snap)
	if err != nil {
		return api.Operation{}, err
	}
	if exists && !req.Force {
		return api.Operation{}, engine.Conflict("snapshot %q already exists", snap)
	}
	return e.startOne(env, name, api.ActionSnapshotSave, req, func(ctx context.Context, m *mc) error {
		m.step("Saving snapshot %s", snap)
		if exists {
			if err := m.incus().DeleteSnapshot(ctx, m.inst, snap); err != nil && !isNotFound(err) {
				return m.errf(wrap(err))
			}
		}
		return m.errf(wrap(m.incus().CreateSnapshot(ctx, m.inst, iapi.InstanceSnapshotsPost{Name: snap})))
	})
}

func (e *Engine) hasSnapshot(ctx context.Context, instance, snap string) (bool, error) {
	snaps, err := e.o.Incus.ListSnapshots(ctx, instance)
	if err != nil {
		return false, wrap(err)
	}
	for _, s := range snaps {
		if shortSnapshot(s.Name, instance) == snap {
			return true, nil
		}
	}
	return false, nil
}

// RestoreSnapshot implements engine.Engine.
func (e *Engine) RestoreSnapshot(ctx context.Context, env, name, snap string, req api.SnapshotRestoreRequest) (api.Operation, error) {
	if err := checkSnapshotName(snap); err != nil {
		return api.Operation{}, err
	}
	m, err := e.machineRef(env, name)
	if err != nil {
		return api.Operation{}, err
	}
	if m.State == api.StateNotCreated {
		return api.Operation{}, engine.NotFound("no snapshot named %q", snap)
	}
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	if ok, err := e.hasSnapshot(ctx, m.Instance, snap); err != nil {
		return api.Operation{}, err
	} else if !ok {
		return api.Operation{}, engine.NotFound("no snapshot named %q", snap)
	}
	return e.startOne(env, name, api.ActionSnapshotRestore, req, func(ctx context.Context, m *mc) error {
		if err := m.halt(ctx, false); err != nil {
			return m.errf(err)
		}
		m.step("Restoring snapshot %s", snap)
		if err := m.incus().RestoreSnapshot(ctx, m.inst, snap, false); err != nil {
			return m.errf(wrap(err))
		}
		m.afterRestore()
		if !req.Start {
			return nil
		}
		// The restore is done and must not be repeated: from here a restart
		// continues with `up`.
		m.op.Commit()
		return m.up(ctx, api.ActionSnapshotRestore, req.Provision, nil)
	})
}

// DeleteSnapshot implements engine.Engine.
func (e *Engine) DeleteSnapshot(ctx context.Context, env, name, snap string) (api.Operation, error) {
	if err := checkSnapshotName(snap); err != nil {
		return api.Operation{}, err
	}
	m, err := e.machineRef(env, name)
	if err != nil {
		return api.Operation{}, err
	}
	if m.State == api.StateNotCreated {
		return api.Operation{}, engine.NotFound("no snapshot named %q", snap)
	}
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	if ok, err := e.hasSnapshot(ctx, m.Instance, snap); err != nil {
		return api.Operation{}, err
	} else if !ok {
		return api.Operation{}, engine.NotFound("no snapshot named %q", snap)
	}
	return e.startOne(env, name, api.ActionSnapshotDelete, nil, func(ctx context.Context, m *mc) error {
		m.step("Deleting snapshot %s", snap)
		return m.errf(wrap(m.incus().DeleteSnapshot(ctx, m.inst, snap)))
	})
}

var _ = machine.KeyEnv
