package incusengine

import (
	"context"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/product"
)

// SetHostIssue lets the daemon report a problem it knows of that Incus can't
// (for example that first-boot storage setup failed). A non-empty issue makes
// the server report incus_ready false with it as the reason; "" clears it.
func (e *Engine) SetHostIssue(issue string) {
	e.mu.Lock()
	changed := e.issue != issue
	e.issue = issue
	e.mu.Unlock()
	if changed {
		e.refreshServer(e.ctx)
	}
}

// serverView builds the Server object from what is known.
func (e *Engine) serverView() api.Server {
	e.mu.Lock()
	defer e.mu.Unlock()
	ready, reason := e.ready, e.reason
	if e.issue != "" {
		ready, reason = false, e.issue
	}
	srv := api.Server{Version: product.Version, APIVersion: api.Version}
	srv.Features.IncusOSAPI = e.o.Config.IncusOSAPI
	if e.o.NetUpdate != nil {
		srv.AgentUpdates = e.o.NetUpdate.Status()
	}
	srv.Host = api.ServerHost{IncusReady: ready, IncusError: reason}
	if e.ready {
		i := e.info
		srv.Features.VM = i.VMCapable
		srv.Host.OSName, srv.Host.IncusVersion = i.OSName, i.Version
		srv.Host.CPUs, srv.Host.MemoryTotalBytes, srv.Host.MemoryUsedBytes = i.CPUs, int64(i.MemTotal), int64(i.MemUsed)
		if e.pool.Name != "" {
			srv.Host.Storage = &api.ServerStorage{Pool: e.pool.Name, Driver: e.pool.Driver,
				TotalBytes: int64(e.pool.Total), UsedBytes: int64(e.pool.Used)}
		}
	}
	return srv
}

// refreshServer rereads host details and publishes a server event when
// anything changed.
func (e *Engine) refreshServer(ctx context.Context) api.Server {
	e.mu.Lock()
	ready := e.ready
	e.mu.Unlock()
	if ready {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		info, err := e.o.Incus.Info(cctx)
		var pool incus.PoolInfo
		if err == nil {
			name := e.o.Config.Storage.Pool
			if name == "" {
				name, _ = e.o.Incus.DefaultPool(cctx)
			}
			if name != "" {
				pool, _ = e.o.Incus.Pool(cctx, name)
			}
		}
		cancel()
		e.mu.Lock()
		if err == nil {
			e.info, e.pool = info, pool
		}
		e.mu.Unlock()
	}
	srv := e.serverView()
	e.mu.Lock()
	changed := srv != e.lastSrv && !sameServer(srv, e.lastSrv)
	if changed {
		e.lastSrv = srv
	}
	e.mu.Unlock()
	if changed {
		e.bus.Publish(api.StateEvent{Kind: api.StateKindServer, Server: &srv})
	}
	return srv
}

func sameServer(a, b api.Server) bool {
	if (a.Host.Storage == nil) != (b.Host.Storage == nil) {
		return false
	}
	sa, sb := a.Host.Storage, b.Host.Storage
	a.Host.Storage, b.Host.Storage = nil, nil
	if sa != nil && *sa != *sb {
		return false
	}
	return a == b
}

// serverLoop refreshes usage figures so watchers see them move, at most once
// per interval.
func (e *Engine) serverLoop() {
	t := time.NewTicker(e.o.ServerEvery)
	defer t.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-t.C:
			e.refreshServer(e.ctx)
		}
	}
}

// Server implements engine.Engine.
func (e *Engine) Server(ctx context.Context) (api.Server, error) {
	return e.refreshServer(ctx), nil
}
