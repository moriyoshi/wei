package incusengine

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"strings"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

var _ engine.Volumer = (*Engine)(nil)

// volumeDevices asks the volume service for the devices of the machine's volumes. No service: none.
func (e *Engine) volumeDevices(ctx context.Context, env, name string) ([]machine.VolumeDevice, error) {
	if e.o.Volumes == nil {
		return nil, nil
	}
	return e.o.Volumes.VolumeDevices(ctx, env, name)
}

// volumePlan is what a machine of the given system gets of the volumes it is a member of: the disk devices, and the volumes that it can't
// have as it is (a path of the other system), with the reason. A Windows machine gets a virtiofs device as a synced folder does: Incus's
// agent mounts nothing there, so the device has a neutral path and ours mounts the share where the member says (a Windows path, or
// C:\ProgramData\wei\volumes\NAME).
func (e *Engine) volumePlan(ctx context.Context, env, name string, os agentapi.GuestOS) (devs []machine.VolumeDevice, bad []engine.VolumeAttach, err error) {
	want, err := e.volumeDevices(ctx, env, name)
	if err != nil {
		return nil, nil, err
	}
	taken := map[string]string{}
	for _, v := range want {
		fail := func(format string, args ...any) {
			bad = append(bad, engine.VolumeAttach{Device: v.Device, State: api.AttachError, Reason: fmt.Sprintf(format, args...)})
		}
		if os != agentapi.OSWindows {
			if api.IsWindowsVolumePath(v.Path) {
				fail("the path %s is a Windows path and the machine is not a Windows machine: give this member a Unix path", v.Path)
				continue
			}
			devs = append(devs, v)
			continue
		}
		mp := v.Path
		switch {
		case !v.Explicit:
			mp = api.DefaultWindowsVolumePath(v.Volume)
		case !api.IsWindowsVolumePath(mp):
			fail("the path %s is a Unix path and the machine is a Windows machine: give this member a Windows path (C:\\ProgramData\\app)", mp)
			continue
		}
		n, err := agentapi.NormalizeWindowsMountPoint(mp)
		if err != nil {
			fail("the path %s can't be a mount point on Windows: %v", mp, err)
			continue
		}
		if other, dup := taken[strings.ToLower(n)]; dup {
			fail("it would be at %s, where volume %s is", n, other)
			continue
		}
		taken[strings.ToLower(n)] = v.Volume
		v.Mount, v.Path = n, machine.WindowsDevicePath(v.Device)
		devs = append(devs, v)
	}
	return devs, bad, nil
}

// planVolumes is the volume devices of a machine that is being built. A volume the machine can't have as it is goes to the operation's
// log, and the machine is built without it (its state says why).
func (m *mc) planVolumes(ctx context.Context, traits machine.ImageTraits) ([]machine.VolumeDevice, error) {
	devs, bad, err := m.e.volumePlan(ctx, m.env, m.name, traits.OS)
	if err != nil {
		return nil, fmt.Errorf("volumes of the machine: %w", err)
	}
	for _, b := range bad {
		m.step("Not attaching volume %s: %s", strings.TrimPrefix(b.Device, machine.DevVolume), b.Reason)
	}
	return devs, nil
}

// volumeFolders are the shares of a Windows machine's volumes, for its agent to mount like its synced folders. They are optional: a
// machine boots without a volume, and says in a note why one is not mounted.
func (m *mc) volumeFolders(ctx context.Context) ([]machine.FolderPlan, error) {
	devs, _, err := m.e.volumePlan(ctx, m.env, m.name, agentapi.OSWindows)
	if err != nil {
		return nil, fmt.Errorf("volumes of the machine: %w", err)
	}
	var out []machine.FolderPlan
	for _, v := range devs {
		out = append(out, machine.FolderPlan{Device: v.Device, Host: "volume " + v.Volume, Guest: v.Path, Mount: v.Mount, ReadOnly: v.ReadOnly, Optional: true, Volume: v.Volume})
	}
	return out, nil
}

// VolumeSupport implements engine.Volumer.
func (e *Engine) VolumeSupport(ctx context.Context, env, name string) string { return "" }

// windowsShareStates says how the volumes of a running Windows machine stand, by what its agent says it has mounted: a volume is attached
// when the agent has mounted it, and never on the strength of the device alone (the agent may be old, or the driver missing).
func (e *Engine) windowsShareStates(ctx context.Context, instName string, devs []machine.VolumeDevice) []engine.VolumeAttach {
	out := make([]engine.VolumeAttach, 0, len(devs))
	all := func(state, reason string) []engine.VolumeAttach {
		for _, v := range devs {
			out = append(out, engine.VolumeAttach{Device: v.Device, State: state, Reason: reason})
		}
		return out
	}
	a, _, err := e.o.Agents.Ensure(ctx, instName)
	if err != nil {
		return all(api.AttachPendingRestart, "the machine's agent can't be reached to ask whether it has mounted the volume: "+firstLine(err.Error()))
	}
	sa, ok := a.(incus.ShareAgent)
	if !ok {
		return all(api.AttachError, "the agent of this machine can't mount folders: update it")
	}
	st, err := sa.Shares(ctx)
	if err != nil || st == nil {
		return all(api.AttachPendingRestart, "the machine's agent could not say what it has mounted")
	}
	byTag := map[string]agentapi.ShareState{}
	for _, s := range st.Shares {
		byTag[s.Tag] = s
	}
	for _, v := range devs {
		s, known := byTag[v.Tag()]
		switch {
		case known && s.Mounted:
			out = append(out, engine.VolumeAttach{Device: v.Device, State: api.AttachAttached})
		case known && s.Error != "":
			out = append(out, engine.VolumeAttach{Device: v.Device, State: api.AttachError, Reason: "the machine's agent could not mount it: " + s.Error})
		default:
			out = append(out, engine.VolumeAttach{Device: v.Device, State: api.AttachPendingRestart, Reason: "the machine's agent has not mounted it (it does at the machine's next start)"})
		}
	}
	return out
}

// VolumeApply implements engine.Volumer.
func (e *Engine) VolumeApply(ctx context.Context, env, name string) ([]engine.VolumeAttach, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	instName := machine.InstanceName(env, name)
	for attempt := 0; ; attempt++ {
		inst, etag, err := e.o.Incus.GetInstanceLight(ctx, instName)
		if err != nil {
			if incus.IsNotFound(err) {
				return nil, nil
			}
			return nil, wrap(err)
		}
		if !machine.IsManaged(inst) {
			return nil, nil
		}
		isVM := inst.Type == string(iapi.InstanceTypeVM)
		windows := machine.TraitsOfConfig(inst.ExpandedConfig).OS == agentapi.OSWindows
		running := inst.StatusCode == iapi.Running || inst.StatusCode == iapi.Frozen
		os := agentapi.OSLinux
		if windows {
			os = agentapi.OSWindows
		}
		want, bad, err := e.volumePlan(ctx, env, name, os)
		if err != nil {
			return nil, err
		}

		have := map[string]map[string]string{}
		for n, d := range inst.Devices {
			if machine.IsVolumeDevice(n, d) {
				have[n] = d
			}
		}
		wantDev := map[string]map[string]string{}
		for _, v := range want {
			wantDev[v.Device] = v.Config()
		}
		same := reflect.DeepEqual(have, wantDev) || len(have) == 0 && len(wantDev) == 0

		out := make([]engine.VolumeAttach, 0, len(want)+len(bad))
		out = append(out, bad...)
		note := func(state, reason string) {
			for _, v := range want {
				out = append(out, engine.VolumeAttach{Device: v.Device, State: state, Reason: reason})
			}
		}
		switch {
		case isVM && same:
			if windows && running && len(want) > 0 {
				return append(out, e.windowsShareStates(ctx, instName, want)...), nil
			}
			note(api.AttachAttached, "")
			return out, nil
		case isVM:
			why := "it applies when the machine next starts (a VM takes no disk while it runs; `up` or `reload` applies it)"
			if !running {
				why = "it applies when the machine next starts"
			}
			note(api.AttachPendingRestart, why)
			return out, nil
		case same:
			note(api.AttachAttached, "")
			return out, nil
		}

		put := inst.Writable()
		dev := map[string]map[string]string{}
		for n, d := range inst.Devices {
			if !machine.IsVolumeDevice(n, d) {
				dev[n] = maps.Clone(d)
			}
		}
		for n, d := range wantDev {
			dev[n] = d
		}
		put.Devices = dev
		if err := e.o.Incus.UpdateInstance(ctx, instName, put, etag); err != nil {
			if incus.IsConflict(err) && attempt < 4 {
				continue
			}
			if isUnavailable(err) {
				return nil, wrap(err)
			}
			note(api.AttachError, firstLine(err.Error()))
			return out, nil
		}
		e.refresh(ctx, instName)
		note(api.AttachAttached, "")
		return out, nil
	}
}

func isUnavailable(err error) bool { return incus.IsUnavailable(err) }

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

var _ engine.VolumeProjector = (*Engine)(nil)

// The real client of an agent is one.
var _ incus.VolumeAgent = (*host.Client)(nil)

// volumeAgent finds the agent of a running machine that can project volumes.
func (e *Engine) volumeAgent(ctx context.Context, env, name string) (incus.VolumeAgent, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	inst := e.instanceFor(env, name)
	if inst == nil {
		return nil, engine.NotFound("no machine named %q in environment %q", name, env)
	}
	if inst.StatusCode != iapi.Running {
		return nil, engine.Conflict("machine %q is not running", name)
	}
	a, _, err := e.o.Agents.Ensure(ctx, inst.Name)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, engine.Conflict("the guest agent of the machine can't be reached yet: %v", err)
	}
	va, ok := a.(incus.VolumeAgent)
	if !ok {
		return nil, fmt.Errorf("%w: this agent has no volumes/1", host.ErrAgentTooOld)
	}
	return va, nil
}

// VolumeAttach implements engine.VolumeProjector.
func (e *Engine) VolumeAttach(ctx context.Context, env, name string) (*mux.Session, error) {
	va, err := e.volumeAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return va.DialVolumesControl(ctx, mux.Config{})
}

// VolumeProject implements engine.VolumeProjector.
func (e *Engine) VolumeProject(ctx context.Context, env, name, vol string, p agentapi.VolumeProjection) (*agentapi.VolumeProjected, error) {
	va, err := e.volumeAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return va.PutVolumeProjection(ctx, vol, p)
}

// VolumeUnproject implements engine.VolumeProjector.
func (e *Engine) VolumeUnproject(ctx context.Context, env, name, vol string) error {
	va, err := e.volumeAgent(ctx, env, name)
	if err != nil {
		return err
	}
	return va.DeleteVolumeProjection(ctx, vol)
}

// VolumeOS implements engine.VolumeProjector.
func (e *Engine) VolumeOS(ctx context.Context, env, name string) agentapi.GuestOS {
	if e.requireReady() != nil {
		return ""
	}
	inst, _, err := e.o.Incus.GetInstanceLight(ctx, machine.InstanceName(env, name))
	if err != nil || inst == nil || !machine.IsManaged(inst) {
		return ""
	}
	return machine.TraitsOfConfig(inst.ExpandedConfig).OS
}
