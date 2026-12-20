// Package daemon wires the pieces into a running supervisor: state, operation
// manager, engine, the Unix socket API and the loopback web UI.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/bootstrap"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/engine/incusengine"
	"github.com/moriyoshi/wei/internal/httpx"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/isoinspect"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/mcpscreen"
	"github.com/moriyoshi/wei/internal/mcpscript"
	"github.com/moriyoshi/wei/internal/mcpscript/worker"
	"github.com/moriyoshi/wei/internal/mcpserver"
	"github.com/moriyoshi/wei/internal/narrow"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/rest/osapi"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/state"
	"github.com/moriyoshi/wei/internal/tailnet"
	"github.com/moriyoshi/wei/internal/termsession"
	"github.com/moriyoshi/wei/internal/uploadsession"
	"github.com/moriyoshi/wei/internal/webui"
)

// Options configures a Daemon.
type Options struct {
	SocketPath string
	StateDir   string
	Config     config.Config

	// SocketGroup owns the socket. Empty leaves the group alone. If
	// SocketGroupExplicit is set, failing to apply it is fatal; the default
	// group only warns.
	SocketGroup         string
	SocketGroupExplicit bool
	SocketMode          os.FileMode

	// FakeEngine selects the in-memory developer engine. DEVELOPMENT ONLY:
	// it manages no machines. The default is the engine backed by Incus.
	FakeEngine    bool
	FakeStepDelay time.Duration
	// TailnetUnits starts and stops the host program's systemd units together with the feature (nil: it is not the daemon's
	// to do). The serve command sets it when systemd runs the computer and tailscale.manage_service allows it.
	TailnetUnits tailnet.Units
	// NarrowSocket is where the narrow socket is made when the feature
	// is on (default product.NarrowSocketPath), and NarrowGroup the group that
	// owns it (default product.TailscaleGroup; one that doesn't exist leaves the socket as it is).
	NarrowSocket, NarrowGroup string
	// NarrowEngine replaces the engine behind the narrow socket and the
	// feature's view of machines (tests).
	NarrowEngine narrow.Engine
	// NarrowPolicy replaces the list of enabled machines (tests of the program that has no daemon API).
	NarrowPolicy narrow.PolicyFunc
	// UIFiles overrides the embedded web UI (tests).
	UIFiles fs.FS
	// Clock, if set, is the web UI's clock for logins, sessions and run-time
	// public URLs (tests).
	Clock func() time.Time

	// IncusSocket is incusd's Unix socket; empty uses the Incus client's
	// default ($INCUS_SOCKET, $INCUS_DIR, then the usual paths).
	IncusSocket string
	// MarkerRoot is the filesystem prefix of the IncusOS marker directory
	// (/var/lib/incus-os), and HostRoot that of the host facts the IncusOS API
	// reports. Both default to "/"; tests point them at a temporary tree so the
	// daemon can run unprivileged.
	MarkerRoot string
	HostRoot   string
	// OSAPISocket is where the IncusOS-compatible API listens; default
	// osapi.DefaultSocket.
	OSAPISocket string
	// Overrides for tests: the Incus API, the guest agents, extra engine
	// settings, and the bootstrap options.
	IncusAPI         incus.API
	Agents           incus.AgentProvider
	EngineOptions    func(*incusengine.Options)
	BootstrapOptions func(*bootstrap.Options)

	Logger *slog.Logger
}

// Daemon is a running supervisor.
type Daemon struct {
	opts  Options
	log   *slog.Logger
	store *state.Store
	ops   *operation.Manager
	eng   engine.Engine
	fake  FakeControl
	// uploads holds the uploads in pieces, inspector reads uploaded ISOs.
	uploads   *uploadsession.Manager
	inspector *isoinspect.Inspector
	// screens holds the open screen sessions.
	screens *screensession.Manager
	// terms holds the terminals of MCP clients; tokens opens /mcp on the web
	// listener; mcp is the endpoint's logic.
	terms *termsession.Manager
	// webTerms holds the terminals that people keep in the web UI.
	webTerms *termsession.Manager
	// mscreens holds the screens that MCP clients hold.
	mscreens *mcpscreen.Manager
	// scripts runs the scripts of terminal_script.
	scripts *mcpscript.Manager
	tokens  *mcpauth.Store
	mcp     *mcpserver.Server
	real    *incusengine.Engine
	logs    logstore.Store // the engine's log store when the daemon made it (real.go)
	osSrv   *osapi.Server
	osLn    net.Listener

	cancel   context.CancelFunc
	sockLn   net.Listener
	sockSrv  *http.Server
	tailnet  *tailnet.Service // the feature's list of machines; nil while the feature is off
	feature  *tailnetFeature
	newConns httpx.NewConns
	web      *webui.Server
	webLn    net.Listener
	wg       sync.WaitGroup
	stopGC   chan struct{}

	errMu    sync.Mutex
	err      error
	done     chan struct{}
	once     sync.Once
	stopOnce sync.Once
}

// Start validates the options, opens the listeners and begins serving. It
// returns once both listeners accept connections, so the caller can tell
// systemd the service is ready.
func Start(ctx context.Context, o Options) (*Daemon, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.SocketMode == 0 {
		o.SocketMode = 0o660
	}
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	if o.SocketPath == "" || o.StateDir == "" {
		return nil, errors.New("daemon: socket path and state directory are required")
	}

	// Before anything is created: on a real IncusOS host this refuses to run.
	if err := setMarker(ctx, o); err != nil {
		return nil, err
	}

	d := &Daemon{opts: o, log: o.Logger, done: make(chan struct{}), stopGC: make(chan struct{})}
	baseCtx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	ok := false
	defer func() {
		if !ok {
			d.teardown()
		}
	}()

	var err error
	if d.store, err = state.Open(o.StateDir); err != nil {
		return nil, err
	}
	if d.ops, err = operation.Open(operation.Options{Store: d.store, Logger: o.Logger}); err != nil {
		return nil, err
	}
	// The web listener first: its port is reserved against forwarded ports.
	// Incus's own API port is reserved too: a machine must never take it.
	reserved := []api.HostPort{{Port: incusAPIPort}}
	var auth *webui.Auth
	if o.Config.UI.Listen != "" {
		if d.webLn, err = net.Listen("tcp", o.Config.UI.Listen); err != nil {
			return nil, fmt.Errorf("web UI listener: %w", err)
		}
		host, port, _ := net.SplitHostPort(d.webLn.Addr().String())
		n, _ := strconv.Atoi(port)
		reserved = append(reserved, api.HostPort{IP: host, Port: n})
	}
	if o.FakeEngine {
		d.log.Warn("running with the FAKE engine: no machines are managed (developer mode)")
		ls, lerr := d.openLogStore(o.Config.Logs)
		if lerr != nil {
			return nil, lerr
		}
		if d.eng, d.fake, err = newFake(d.ops, o.FakeStepDelay, o.Config.ForwardAddress, ls); err != nil {
			return nil, err
		}
	} else if err = d.startEngine(reserved); err != nil {
		return nil, err
	}
	// Operations that were running when the last daemon stopped: the real
	// engine resumes them (its hook is set), the fake marks them failed.
	d.ops.Recover()

	// The public URLs of ui.public_urls, and those added at run time through
	// the socket (which are in memory only: a restart drops them).
	pub, err := o.Config.PublicURLs()
	if err != nil {
		return nil, err
	}
	origins := webui.NewOrigins(pub, o.Clock, d.log)
	auth = webui.NewAuth(webui.AuthOptions{Now: o.Clock, Origins: origins, BaseURL: func() string {
		if d.web == nil {
			return ""
		}
		return d.web.BaseURL()
	}})

	// Screen sessions are shared by every listener: a logout on the web UI or
	// a machine stopping ends them wherever they were opened.
	d.screens = screensession.New(screensession.Options{Log: d.log})
	auth.OnSessionEnd(d.screens.CloseOwner)
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.screens.Watch(baseCtx, d.eng)
	}()

	// Terminals that MCP clients hold, and the tokens of the endpoint. A
	// revoked token ends its terminals at once.
	//
	// A token file that can't be read must not stop provisioning, which has
	// nothing to do with it: the store comes back unusable (no tokens, none
	// can be made, the file untouched) and the daemon says so, loudly.
	var tokErr error
	d.tokens, tokErr = mcpauth.Open(filepath.Join(o.StateDir, "mcp-tokens.json"))
	if tokErr != nil {
		d.log.Error("the MCP endpoint will accept no token and no token can be made: "+tokErr.Error(), "file", filepath.Join(o.StateDir, "mcp-tokens.json"))
	}
	d.terms = termsession.New(termsession.Options{Engine: d.eng, Log: d.log, OwnerValid: d.tokens.OwnerValid})
	// The terminals that people keep in the web UI are a manager of their own,
	// which the MCP server is never given: a person's shell is not reachable
	// by any handle an MCP client can name. A revoked token doesn't touch it.
	tc := o.Config.UI.Terminals
	d.webTerms = termsession.New(termsession.Options{
		Engine: d.eng, Log: d.log, Shared: true, IDPrefix: "wterm",
		Detach: time.Duration(tc.DetachMinutes) * time.Minute, MaxPerOwner: tc.Max, MaxPerMachine: tc.MaxPerMachine,
	})
	d.mscreens = mcpscreen.New(mcpscreen.Options{Engine: d.eng, People: d.screens, Log: d.log, OwnerValid: d.tokens.OwnerValid})
	// Scripts of terminal_script run in a process of their own: the daemon's
	// own program, started again as a worker.
	d.scripts = mcpscript.New(mcpscript.Options{Command: worker.Command, Log: d.log})
	d.tokens.OnRevoke(func(owner string) {
		d.scripts.CancelOwner(owner, "the client's token was revoked")
		d.terms.CloseOwner(owner, "its token was revoked")
		d.mscreens.CloseOwner(owner, "its token was revoked")
	})
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.terms.Watch(baseCtx, d.eng)
	}()
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.webTerms.Watch(baseCtx, d.eng)
	}()
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.mscreens.Watch(baseCtx, d.eng)
	}()
	d.mcp = mcpserver.New(mcpserver.Options{Engine: d.eng, Terminals: d.terms, Screens: d.mscreens, Scripts: d.scripts, OwnerValid: d.tokens.OwnerValid, Log: d.log, Version: product.Version})

	d.feature = newTailnetFeature(d, baseCtx)

	// Uploads in pieces and the inspection of ISOs are shared by every listener.
	d.uploads = uploadsession.New(uploadsession.Options{Store: d.store})
	d.inspector = &isoinspect.Inspector{}
	if o.FakeEngine {
		fakeMu.Lock()
		d.inspector.Run = fakeInspector
		fakeMu.Unlock()
	}
	deps := provision.Deps{
		UploadSessions: d.uploads, Inspector: d.inspector,
		Engine: d.eng, Operations: d.ops, Store: d.store, Auth: auth, Log: d.log,
		ForwardAddress: o.Config.ForwardAddress, ReservedPorts: reserved, Screens: d.screens,
		Terminals: d.terms, WebTerminals: d.webTerms, MCPTokens: d.tokens, MCPScreens: d.mscreens, WebURL: d.UIBaseURL,
	}
	deps.Tailnet = d.feature // the feature answers as an off one while it is off (Active)

	sockDeps := deps
	sockDeps.Kind = provision.Socket
	if d.webLn != nil {
		sockDeps.PublicURLs = origins
	}
	if d.sockLn, err = listenUnix(o.SocketPath, o.SocketGroup, o.SocketGroupExplicit, o.SocketMode, d.log); err != nil {
		return nil, fmt.Errorf("API socket: %w", err)
	}
	// /mcp is served next to the API, not under it. On the socket the file
	// permissions are the authority, and the kernel says who is calling.
	api, mcpSock := provision.New(sockDeps), d.mcp.Handler(mcpserver.SocketAuth)
	d.sockSrv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mcp" {
				mcpSock.ServeHTTP(w, r)
				return
			}
			api.ServeHTTP(w, r)
		}),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if uid, ok := mcpauth.PeerUID(c); ok {
				return mcpserver.WithPeerUID(ctx, uid)
			}
			return ctx
		},
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ErrorLog:          slog.NewLogLogger(d.log.Handler(), slog.LevelWarn),
		ConnState:         d.newConns.ConnState,
	}
	if d.webLn != nil {
		webDeps := deps
		webDeps.Kind = provision.Web
		d.web = webui.New(webui.Options{
			API: provision.New(webDeps), Auth: auth, Files: o.UIFiles, BaseContext: baseCtx, Log: d.log, Origins: origins,
			// Only a token made on the socket opens it, and until one exists
			// the endpoint isn't there.
			MCP: d.mcp.Handler(mcpserver.BearerAuth(d.tokens, d.log)), MCPEnabled: d.tokens.Any,
		})
		d.web.SetListenAddr(d.webLn.Addr().String())
	}
	// Both servers exist before either serves: the socket's login-link
	// endpoint reads d.web.
	d.serve(func() error { return d.sockSrv.Serve(d.sockLn) })
	if d.web != nil {
		d.serve(func() error { return d.web.Serve(d.webLn) })
	}

	if err := d.feature.begin(); err != nil {
		return nil, err
	}
	if err := d.startOSAPI(baseCtx, deps); err != nil {
		return nil, err
	}
	d.startBootstrap(baseCtx)

	d.wg.Add(1)
	go d.collectGarbage()
	go func() { // a cancelled parent context stops the daemon
		select {
		case <-ctx.Done():
			sctx, c := context.WithTimeout(context.Background(), ShutdownTimeout)
			defer c()
			_ = d.Shutdown(sctx)
		case <-d.done:
		}
	}()
	ok = true
	d.log.Info("listening", "socket", o.SocketPath, "ui", d.UIBaseURL())
	return d, nil
}

func (d *Daemon) serve(f func() error) {
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		if err := f(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			d.fail(err)
		}
	}()
}

func (d *Daemon) fail(err error) {
	d.errMu.Lock()
	if d.err == nil {
		d.err = err
	}
	d.errMu.Unlock()
	d.log.Error("server failed", "error", err)
	d.once.Do(func() { close(d.done) })
}

// collectGarbage deletes expired uploads once an hour.
func (d *Daemon) collectGarbage() {
	defer d.wg.Done()
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n := d.uploads.Expire(time.Now()); n > 0 {
			d.log.Info("removed expired upload sessions", "count", n)
		}
		if n, err := d.store.GCUploads(time.Now(), nil); err != nil {
			d.log.Warn("upload cleanup skipped", "error", err)
		} else if n > 0 {
			d.log.Info("removed expired uploads", "count", n)
		}
		select {
		case <-t.C:
		case <-d.stopGC:
			return
		}
	}
}

// Fake returns the in-memory engine so tests can steer it; nil otherwise.
func (d *Daemon) Fake() FakeControl { return d.fake }

// SocketPath returns the API socket's path.
func (d *Daemon) SocketPath() string { return d.opts.SocketPath }

// UIBaseURL returns the web UI's base URL, or "" when it is off.
func (d *Daemon) UIBaseURL() string {
	if d.web == nil {
		return ""
	}
	return d.web.BaseURL()
}

// Wait blocks until the daemon stops, and returns the error that stopped it,
// if any.
func (d *Daemon) Wait() error {
	<-d.done
	d.errMu.Lock()
	defer d.errMu.Unlock()
	return d.err
}

// Done is closed when the daemon has stopped.
func (d *Daemon) Done() <-chan struct{} { return d.done }

// ShutdownTimeout is how long a stopping daemon waits for the operations that
// the next start can't continue (a download, a package, a snapshot being
// taken). The ones it can continue are interrupted at once, so it is rarely
// used up. With the 5 s the operations get to wind down after being told to
// stop, it keeps a stop well inside systemd's TimeoutStopSec.
const ShutdownTimeout = 10 * time.Second

// Shutdown stops the daemon: new connections and operations are refused, open
// streams end, operations that resume at the next start are interrupted at once,
// the others get until ctx ends to finish, and the socket file is removed.
func (d *Daemon) Shutdown(ctx context.Context) error {
	var errs []error
	// First, before anything waits: operations that end because of the
	// shutdown must leave their work as it is, so that they resume after the
	// restart, and the ones that resume have no reason to hold the stop up.
	if d.real != nil {
		d.real.BeginShutdown()
	}
	if d.ops != nil {
		d.ops.BeginShutdown()
	}
	if d.screens != nil {
		d.screens.Close() // ends screens, which http.Server.Shutdown won't
	}
	if d.scripts != nil {
		sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		d.scripts.Shutdown(sctx) // stops the scripts before the terminals they type into
		cancel()
	}
	if d.terms != nil {
		tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		d.terms.Shutdown(tctx) // ends terminals, and tells their watchers why
		cancel()
	}
	if d.webTerms != nil {
		tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		d.webTerms.Shutdown(tctx) // the viewers hear "the daemon is stopping"
		cancel()
	}
	if d.mscreens != nil {
		sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		d.mscreens.Shutdown(sctx)
		cancel()
	}
	d.cancel() // ends event streams and terminals, which http.Server.Shutdown won't
	if d.sockSrv != nil {
		d.newConns.CloseNew()
		if err := d.sockSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
			_ = d.sockSrv.Close()
		}
	}
	if d.feature != nil {
		d.feature.shutdown(5 * time.Second)
	}
	if d.web != nil {
		if err := d.web.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if d.osSrv != nil {
		if err := d.osSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if d.ops != nil {
		if err := d.ops.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	d.teardown()
	d.once.Do(func() { close(d.done) })
	return errors.Join(errs...)
}

func (d *Daemon) teardown() {
	d.cancel()
	if d.osLn != nil {
		_ = d.osLn.Close()
	}
	// Shutdown can be called by the caller and by the parent-context watcher
	// at the same moment.
	d.stopOnce.Do(func() { close(d.stopGC) })
	if d.sockLn != nil {
		_ = d.sockLn.Close()
	}
	if d.webLn != nil {
		_ = d.webLn.Close()
	}
	if d.feature != nil {
		d.feature.closeListener()
	}
	// A listener closed by the http.Server unlinks the socket itself; this
	// covers a start that failed before the server existed.
	if d.opts.SocketPath != "" && d.sockLn != nil {
		if st, err := os.Lstat(d.opts.SocketPath); err == nil && st.Mode()&fs.ModeSocket != 0 {
			_ = os.Remove(d.opts.SocketPath)
		}
	}
	d.wg.Wait()
	if d.real != nil {
		d.real.Close()
		if d.logs != nil {
			_ = d.logs.Close() // after the engine: its followers write to it
		}
	}
}

// DefaultPaths returns the production socket, state directory and config path.
func DefaultPaths() (socket, stateDir, configPath string) {
	return product.SocketPath, product.StateDir, product.ConfigPath
}
