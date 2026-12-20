package daemon

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logstore/pluginstore"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/builtin"
	"github.com/moriyoshi/wei/internal/plugin/fetch"
	"github.com/moriyoshi/wei/internal/volumes"
)

// pluginsLate is what the volume service asks of the plugin service, which is made after it (a plugin's volume is not deleted by a person
// while the plugin is enabled).
type pluginsLate struct {
	p *atomic.Pointer[plugin.Service]
}

func (l pluginsLate) active(env, name string) bool {
	if s := l.p.Load(); s != nil {
		return s.Active(env, name)
	}
	return false
}

// startPlugins starts the plugin service over the engine and the volume service. An engine that can't make plugin instances leaves the
// daemon with no plugin service: its plugins endpoints answer plugins_unavailable.
func (d *Daemon) startPlugins(ctx context.Context, o Options, lg *slog.Logger, vols *volumes.Service) (*plugin.Service, error) {
	eng, ok := d.eng.(engine.Plugger)
	if !ok {
		return nil, nil
	}
	reg, err := builtin.Registry()
	if o.FakeEngine {
		reg, err = builtin.FakeRegistry()
	}
	if err != nil {
		return nil, err
	}
	if s, ok := d.eng.(interface{ SetPluginRegistry(*plugin.Registry) }); ok {
		s.SetPluginRegistry(reg) // the fake engine runs the plugins' code, not their images
	}
	po := plugin.Options{Dir: strings.TrimRight(o.StateDir, "/"), Engine: eng, Registry: reg, Volumes: vols, Changes: d.changes, Log: lg, Specs: d.eng,
		PackageDir: strings.TrimRight(o.StateDir, "/") + "/plugin-packages", Program: builtin.ProgramBytes}
	if o.StateDir == "" {
		po.PackageDir = ""
	}
	if o.FakeEngine {
		po.Program = builtin.FakeProgramBytes
	}
	cfg := o.Config
	po.ThirdParty = func() plugin.ThirdParty {
		t := cfg.Plugins.ThirdParty
		return plugin.ThirdParty{Mode: t.Mode, Sources: t.Sources, URLAllow: t.URLAllow, RequireSignature: t.RequireSignature, Allow: t.Allow, MaxPerEnvironment: t.MaxPerEnvironment, MaxMemoryMiB: t.MaxMemoryMiB, MaxCPUs: t.MaxCPUs, MaxVolumeMiB: t.MaxVolumeMiB,
			MaxPackageMiB: t.MaxPackageMiB, MaxImageMiB: t.MaxImageMiB, MaxImageEntries: t.MaxImageEntries, RequireDiskQuota: t.RequireDiskQuota, Forbid: t.Forbid,
			MaxWatches: t.MaxWatches, DiskWalkSeconds: t.DiskWalkSeconds}
	}
	po.Fetcher = fetch.New(nil)
	po.HostMiB = func() int64 {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv, err := d.eng.Server(cctx); err == nil {
			return srv.Host.MemoryTotalBytes >> 20
		}
		return 0
	}
	po.SinkStats = d.otlp.PluginStats
	po.Egress = pluginEgress{d}
	po.GossipSigner = func() plugin.GossipSigner {
		if gr := d.gossipRemotes.Load(); gr != nil { // (the service is made after the plugins, and may not be there: then the callback says so)
			return gr
		}
		return nil
	}
	po.TrustCoverage = func() plugin.TrustCoverageSource {
		if s := d.egressSvc.Load(); s != nil {
			return trustCoverage{s}
		}
		return nil
	}
	rc := o.Config.Plugins.Restart
	po.Backoff, po.BackoffMax, po.MaxFastFailures, po.FastFailure = rc.Initial(), rc.Max(), rc.Trip(), rc.Fast()
	if o.FakeEngine {
		po.HostArch = "amd64"             // the fake's catalogue builds for it, whatever computer the test runs on
		po.StartTimeout = 5 * time.Second // (an init that never settles is refused after this long)
		po.ReconcileEvery, po.Grace = 300*time.Millisecond, 3*time.Second
		po.HealthEvery, po.HealthTimeout = time.Second, time.Second // the fake's scenarios don't wait ten seconds for a probe
		if rc.InitialSeconds == 0 {
			po.Backoff = 300 * time.Millisecond // the fake's scenarios don't wait whole seconds, unless the configuration says so
		}
	}
	svc, err := plugin.New(po)
	if err != nil {
		return nil, err
	}
	d.pluginSvc.Store(svc)
	d.otlp.Bind(svc, svc) // the machines' OpenTelemetry now has the plugins that are sinks to go to
	if ps, ok := d.logs.(*pluginstore.Store); ok {
		ps.Bind(svc) // and the logs and telemetry the plugin that is the environment's store to be read from
	}
	svc.Start(ctx)
	return svc, nil
}

// pluginDataGone is told that a plugin's data volume was deleted, so that the fake engine's data folder goes with it (a container's disk is its
// volume). The real engine has nothing to do: Incus removed the volume's files.
func (d *Daemon) pluginDataGone(env, incusName string) {
	if g, ok := d.eng.(interface{ PluginVolumeGone(env, source string) }); ok {
		g.PluginVolumeGone(env, incusName)
	}
}
