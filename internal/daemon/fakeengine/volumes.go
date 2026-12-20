package fakeengine

import (
	"context"
	"sync"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

// volFake is the fake engine with the volume feature's side: the machines it has get the volume devices that the volume service says
// (there is no Incus; "attached" is a record, which is what a scenario of the fake target can check).
type volFake struct {
	*introFake
	mu   sync.Mutex
	prov machine.VolumeProvider
}

var (
	_ engine.Volumer         = (*volFake)(nil)
	_ engine.VolumeProjector = (*volFake)(nil)
	_ interface {
		SetVolumeProvider(machine.VolumeProvider)
	} = (*volFake)(nil)
)

func newVolFake(i *introFake) *volFake { return &volFake{introFake: i} }

// SetVolumeProvider is how the daemon gives the engine its volume service.
func (e *volFake) SetVolumeProvider(p machine.VolumeProvider) {
	e.mu.Lock()
	e.prov = p
	e.mu.Unlock()
}

// VolumeApply implements engine.Volumer.
func (e *volFake) VolumeApply(ctx context.Context, env, name string) ([]engine.VolumeAttach, error) {
	e.mu.Lock()
	p := e.prov
	e.mu.Unlock()
	m, err := e.GetMachine(ctx, env, name)
	if err != nil || p == nil || m.State == api.StateNotCreated {
		return nil, nil
	}
	devs, err := p.VolumeDevices(ctx, env, name)
	if err != nil {
		return nil, err
	}
	out := make([]engine.VolumeAttach, 0, len(devs))
	for _, d := range devs {
		out = append(out, engine.VolumeAttach{Device: d.Device, State: api.AttachAttached})
	}
	return out, nil
}

// VolumeSupport implements engine.Volumer.
func (e *volFake) VolumeSupport(context.Context, string, string) string { return "" }

// VolumesDirEnv names a folder where the fake engine keeps each running machine's file system ("<env>.<machine>/", with the machine's own
// paths under it: /mnt/volumes/x is <dir>/<env>.<machine>/fs/mnt/volumes/x). A scenario of the fake target reads it to see what the
// machine's guest agent projected (the agent is the real one, in the daemon's process: internal/egress/fakeguest).
const VolumesDirEnv = "WEI_FAKE_VOLUMES_DIR"

// VolumeAttach implements engine.VolumeProjector.
func (e *volFake) VolumeAttach(ctx context.Context, env, name string) (*mux.Session, error) {
	fg, err := e.guestOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return fg.g.AttachVolumes(ctx, mux.Config{})
}

// VolumeProject implements engine.VolumeProjector.
func (e *volFake) VolumeProject(ctx context.Context, env, name, vol string, p agentapi.VolumeProjection) (*agentapi.VolumeProjected, error) {
	fg, err := e.guestOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return fg.g.PutVolume(ctx, vol, p)
}

// VolumeUnproject implements engine.VolumeProjector.
func (e *volFake) VolumeUnproject(ctx context.Context, env, name, vol string) error {
	fg, err := e.guestOf(ctx, env, name)
	if err != nil {
		return err
	}
	return fg.g.DeleteVolume(ctx, vol)
}

// VolumeOS implements engine.VolumeProjector.
func (e *volFake) VolumeOS(context.Context, string, string) agentapi.GuestOS { return agentapi.OSLinux }
