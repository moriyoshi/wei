package daemon

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/volumes"
)

// lateVolumes is the engine's view of the volume service, which exists a moment after the engine does: until it does, a machine is built
// without volumes (the daemon is not serving yet, so nothing builds).
type lateVolumes struct{ d *Daemon }

var _ machine.VolumeProvider = lateVolumes{}

func (l lateVolumes) VolumeDevices(ctx context.Context, env, mach string) ([]machine.VolumeDevice, error) {
	if s := l.d.volumesSvc.Load(); s != nil {
		return s.VolumeDevices(ctx, env, mach)
	}
	return nil, nil
}

func (l lateVolumes) MachineGone(ctx context.Context, env, mach string) {
	if s := l.d.volumesSvc.Load(); s != nil {
		s.MachineGone(ctx, env, mach)
	}
}

// lateCredentials is the engine's view of the volume service for a service machine's credentials: until the service exists, a machine
// of a service box can't be made (the daemon is not serving yet, so none is).
type lateCredentials struct{ d *Daemon }

var _ engine.ServiceCredentials = lateCredentials{}

func (l lateCredentials) EnsureCredentials(ctx context.Context, req engine.CredentialsRequest) (bool, error) {
	s := l.d.volumesSvc.Load()
	if s == nil {
		return false, engine.Unavailable("the volume service is not running yet")
	}
	return s.EnsureCredentials(ctx, req)
}

func (l lateCredentials) CredentialsProjected(ctx context.Context, env, mach, volume string, keys []string) (bool, string, string) {
	s := l.d.volumesSvc.Load()
	if s == nil {
		return false, "the volume service is not running yet", ""
	}
	return s.CredentialsProjected(ctx, env, mach, volume, keys)
}

func (l lateCredentials) PublishCredentials(ctx context.Context, env, volume string, files map[string][]byte) error {
	s := l.d.volumesSvc.Load()
	if s == nil {
		return engine.Unavailable("the volume service is not running yet")
	}
	return s.PublishCredentials(ctx, env, volume, files)
}

func (l lateCredentials) EnsureParameters(ctx context.Context, req engine.ParametersRequest) (bool, error) {
	s := l.d.volumesSvc.Load()
	if s == nil {
		return false, engine.Unavailable("the volume service is not running yet")
	}
	return s.EnsureParameters(ctx, req)
}

func (l lateCredentials) DropParameters(ctx context.Context, env, mach string) {
	if s := l.d.volumesSvc.Load(); s != nil {
		s.DropParameters(ctx, env, mach)
	}
}

func (l lateCredentials) CredentialValues(env, volume string) []string {
	if s := l.d.volumesSvc.Load(); s != nil {
		return s.CredentialValues(env, volume)
	}
	return nil
}

// startVolumes starts the volume service over the engine.
func (d *Daemon) startVolumes(ctx context.Context, o Options, lg *slog.Logger) (*volumes.Service, error) {
	var (
		store volumes.Storage
		vol   engine.Volumer
		proj  engine.VolumeProjector
		every time.Duration
	)
	if o.FakeEngine {
		store = volumes.NewMemStorage()
		every = 300 * time.Millisecond // no destroy hook in the fake: its scenarios wait for the pass that notices
		vol, _ = d.eng.(engine.Volumer)
		proj, _ = d.eng.(engine.VolumeProjector)
	} else {
		store = &volumes.IncusStorage{Incus: d.incus, PoolName: o.Config.Storage.Pool}
		vol, _ = d.eng.(engine.Volumer)
		proj, _ = d.eng.(engine.VolumeProjector)
	}
	if o.VolumesEvery > 0 {
		every = o.VolumesEvery
	}
	svc, err := volumes.New(volumes.Options{Dir: strings.TrimRight(o.StateDir, "/"), Storage: store, Host: volumes.EngineHost{Engine: d.eng, Volumer: vol, Projector: proj}, Log: lg, Every: every, Changes: d.changes,
		AskNonMembers: o.Config.Volumes.AskNonMembers, MaxTotalBytes: o.Config.Volumes.MaxTotalBytes,
		Building: d.environmentBuilding, PluginActive: pluginsLate{&d.pluginSvc}.active, PluginDataGone: d.pluginDataGone})
	if err != nil {
		return nil, err
	}
	if s, ok := d.eng.(interface{ SetVolumeProvider(machine.VolumeProvider) }); ok {
		s.SetVolumeProvider(svc)
	}
	if s, ok := d.eng.(interface {
		SetServiceCredentials(engine.ServiceCredentials)
	}); ok {
		s.SetServiceCredentials(svc) // the fake engine; the real one has it from its options (lateCredentials)
	}
	d.volumesSvc.Store(svc)
	svc.Start(ctx)
	return svc, nil
}

// environmentBuilding says whether an operation other than a destroy is running in the environment (see volumes.Options.Building).
func (d *Daemon) environmentBuilding(env string) bool {
	if d.ops == nil {
		return false
	}
	for _, op := range d.ops.Running() {
		if string(op.Environment) == env && op.Action != api.ActionDestroy {
			return true
		}
	}
	return false
}
