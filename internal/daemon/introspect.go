package daemon

import (
	"log/slog"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/introspect"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/product"
)

func introspectConfig(c config.Introspection) introspect.Config {
	max := catalog.Environment
	if c.MaxScope != "" {
		max = catalog.Scope(c.MaxScope)
	}
	return introspect.Config{Enabled: c.On(), SpecPolicy: c.Spec, AllowTools: c.AllowTools, MaxScope: max, LogEntries: c.LogEntries,
		Limits: introspect.Limits{CallsPerMinute: c.CallsPerMinute, Concurrent: c.Concurrent, CallTimeout: time.Duration(c.CallSeconds) * time.Second}}
}

// startIntrospect starts the service of machines' MCP endpoints over the engine and the daemon's MCP server. The engine that can't offer
// machines to it (a fake without them) leaves the service with grants and a log, and no endpoint.
func (d *Daemon) startIntrospect(o Options, lg *slog.Logger) (*introspect.Service, error) {
	var eng engine.Introspecter
	if e, ok := d.eng.(engine.Introspecter); ok {
		eng = e
	}
	svc, err := introspect.New(introspect.Options{Dir: strings.TrimRight(o.StateDir, "/"), Config: introspectConfig(o.Config.Introspection), Engine: eng,
		Providers: []introspect.Provider{introspect.NewHostProvider(d.mcp), introspect.NewPluginProvider(d.pluginHost)}, Version: product.Version, Log: lg})
	if err != nil {
		return nil, err
	}
	return svc, nil
}

// pluginHost is the plugin service for the tools that plugins declare (internal/introspect.PluginProvider), or nil: the service starts after the
// introspection service, and a daemon whose engine can't make plugins never has one.
func (d *Daemon) pluginHost() introspect.PluginHost {
	if s := d.pluginSvc.Load(); s != nil {
		return s
	}
	return nil
}
