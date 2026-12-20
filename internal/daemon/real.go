package daemon

import (
	"context"
	"fmt"
	"github.com/moriyoshi/wei/internal/agentupdate"
	"net/netip"

	osapitypes "github.com/lxc/incus-os/incus-osd/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/bootstrap"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/engine/incusengine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/incusapp"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/rest/osapi"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/system"
)

// incusAPIPort is where Incus conventionally listens for its remote API.
const incusAPIPort = 8443

// setMarker makes the host ready for the IncusOS-compatible API, or ready
// for it not to exist. It runs before the daemon reports itself ready, because
// incus.service starts after us and reads the marker once, at startup.
func setMarker(ctx context.Context, o Options) error {
	if !o.Config.IncusOSAPI {
		if err := system.WithdrawMarker(o.MarkerRoot); err != nil {
			o.Logger.Warn("couldn't withdraw the IncusOS marker", "error", err)
		}
		return nil
	}
	rep := system.CheckHost(ctx, system.CheckOptions{Root: o.MarkerRoot})
	if err := rep.Verify(); err != nil {
		return fmt.Errorf("incusos_api is on, but this looks like a real IncusOS host, "+
			"where it must not run: %w", err)
	}
	if err := system.EnsureMarker(o.MarkerRoot, rep); err != nil {
		return fmt.Errorf("prepare the IncusOS marker: %w", err)
	}
	return nil
}

// reservedFunc builds the engine's port reservation from the daemon's list.
// An empty IP reserves the port on every address.
func reservedFunc(list []api.HostPort) func(ip string, port int, proto string) bool {
	return func(ip string, port int, proto string) bool {
		for _, r := range list {
			if r.Port != port {
				continue
			}
			if r.IP == "" || ip == "" || r.IP == ip || wildcard(r.IP) || wildcard(ip) {
				return true
			}
		}
		return false
	}
}

func wildcard(ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && a.IsUnspecified()
}

// startEngine creates the engine backed by Incus.
func (d *Daemon) startEngine(reserved []api.HostPort) error {
	o := d.opts
	var inc incus.API = o.IncusAPI
	if inc == nil {
		inc = incus.NewConn(o.IncusSocket)
	}
	agents := o.Agents
	if agents == nil {
		agents = incus.NewAgentProvider(inc)
	}
	eo := incusengine.Options{
		Incus: inc, Agents: agents, Ops: d.ops, Store: d.store, Config: o.Config, Log: d.log,
		Reserved: reservedFunc(reserved), HostRoutes: machine.HostRoutes,
	}
	if ls, err := d.openLogStore(o.Config.Logs); err != nil {
		return err
	} else if ls != nil {
		eo.LogStore = ls
	}
	if o.Agents == nil {
		// The guests' own update over the network (internal/agentupdate): only with the real agent provider, and only on
		// bridges this daemon made.
		eo.NetUpdate = agentupdate.New(&agentupdate.EmbeddedSource{}, 0, o.Config.Agent.UpdatesOverNetwork(), func(msg string, args ...any) { d.log.Info(msg, args...) })
	}
	if o.EngineOptions != nil {
		o.EngineOptions(&eo)
	}
	eng, err := incusengine.New(eo)
	if err != nil {
		return err
	}
	d.real, d.eng = eng, eng
	return nil
}

// startOSAPI serves the IncusOS-compatible API when it is switched on. The
// provisioning API is mounted in it for incusd's /os proxy as the Proxy kind:
// incusd has authorised the client already, and no credentials are issued to it.
func (d *Daemon) startOSAPI(ctx context.Context, deps provision.Deps) error {
	o := d.opts
	if !o.Config.IncusOSAPI {
		return nil
	}
	proxyDeps := deps
	proxyDeps.Kind = provision.Proxy
	srv, err := osapi.New(osapi.Options{
		Host: system.New(system.Options{Root: o.HostRoot, Version: product.Version, Log: d.log}),
		App:  incusapp.New(incusapp.Options{Socket: o.IncusSocket, Log: d.log}),
		Licenses: system.NewLicenses(o.HostRoot, []string{"incus"}, osapitypes.License{Name: product.Name, Type: "local", Content: product.Name + " uses the Incus client libraries from the Linux Containers project\n" +
			"(https://linuxcontainers.org), licensed under the Apache License 2.0. See the NOTICE file shipped with the package."}),
		Power:     system.Systemctl{},
		Provision: provision.New(proxyDeps),
		Log:       d.log,
	})
	if err != nil {
		return err
	}
	path := o.OSAPISocket
	if path == "" {
		path = osapi.DefaultSocket
	}
	ln, err := osapi.Listen(path)
	if err != nil {
		return fmt.Errorf("IncusOS API socket: %w", err)
	}
	d.osSrv, d.osLn = srv, ln
	d.serve(func() error { return srv.Serve(ln) })
	d.log.Info("serving the IncusOS-compatible API", "socket", path)
	_ = ctx
	return nil
}

// startBootstrap creates the pool, bridge and profile on first start, in the
// background: it waits for Incus, which starts after us. A failure is shown
// through the server's incus_error and doesn't stop the daemon.
func (d *Daemon) startBootstrap(ctx context.Context) {
	o := d.opts
	if !o.Config.Bootstrap || d.real == nil {
		return
	}
	bo := bootstrap.Options{
		PoolPath: o.Config.Storage.Path, PoolName: o.Config.Storage.Pool,
		Host:   system.New(system.Options{Root: o.HostRoot, Version: product.Version, Log: d.log}),
		Socket: o.IncusSocket, Log: d.log,
		OnChange: func(s bootstrap.Status) { d.real.SetHostIssue(bootstrapIssue(s)) },
	}
	if o.BootstrapOptions != nil {
		o.BootstrapOptions(&bo)
	}
	b, err := bootstrap.New(bo)
	if err != nil {
		d.real.SetHostIssue("first-start setup can't run: " + err.Error())
		d.log.Error("bootstrap can't start", "error", err)
		return
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		if err := b.Run(ctx); err != nil && ctx.Err() == nil {
			d.log.Error("first-start setup failed", "error", err)
		}
	}()
}

// bootstrapIssue turns the bootstrapper's progress into what the server
// reports while it isn't finished.
func bootstrapIssue(s bootstrap.Status) string {
	switch s.State {
	case bootstrap.StateWaiting:
		return "first-start setup is waiting for Incus to start"
	case bootstrap.StateRunning:
		step := ""
		for _, st := range s.Steps {
			if st.State == bootstrap.StepRunning {
				step = ": " + st.Name
			}
		}
		return "first-start setup of storage and networking is running" + step
	case bootstrap.StateFailed:
		return "first-start setup failed: " + s.Error
	}
	return ""
}

// openLogStore makes the store that logs.store names (nil for "off") and remembers it, to close it after
// the engine. The fake engine has no package to look for: with "auto" it gets nil and makes a memory store of its own.
func (d *Daemon) openLogStore(lc config.Logs) (logstore.Store, error) {
	kind := lc.Kind()
	if kind == "off" || (kind == "auto" && d.opts.FakeEngine) {
		return nil, nil
	}
	lc.Store = kind
	if lc.Socket == "" {
		lc.Socket = config.DefaultLogSocket
	}
	ls, err := logstore.Open(lc.Store, logstore.OpenOptions{RetentionHours: lc.RetentionHours, MaxMiB: lc.MaxMiB, Socket: lc.Socket, ScanBudget: lc.MemoryScanBudget})
	if err != nil {
		return nil, err
	}
	d.logs = ls
	return ls, nil
}
