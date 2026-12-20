// Package osapi serves the IncusOS-compatible API subset: enough of
// lxc/incus-os's REST API for `incus admin os` and the Incus web UI's
// "Incus OS" pages, backed by what this host can truthfully report.
//
// It listens on /run/incus-os/unix.socket. incusd proxies /os/* there (it
// does so only because /var/lib/incus-os exists when it starts), stripping the
// "/os" prefix and adding X-IncusOS-Proxy. incusd authorises the caller, so
// the socket itself is root-only and does no authentication of its own.
//
// Routing, the response envelope and the shapes of the replies follow
// incus-osd/internal/rest in lxc/incus-os (Apache-2.0). Anything upstream
// serves that this package doesn't is answered 501; paths upstream doesn't
// know are 404. See NOTICE.
package osapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	iosapi "github.com/lxc/incus-os/incus-osd/api"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incusapp"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/system"
)

// Host supplies facts about the machine. *system.Host implements it.
type Host interface {
	Environment(ctx context.Context) system.Environment
	Network() iosapi.SystemNetwork
	Security() iosapi.SystemSecurity
	Storage() iosapi.SystemStorage
	Resources() (*incusapi.Resources, error)
	Journal(ctx context.Context, q system.JournalQuery) ([]map[string]any, error)
	Processes(ctx context.Context) (string, error)
	NeedsReboot() bool
}

// IncusApp is the Incus application. *incusapp.Manager implements it.
type IncusApp interface {
	Installed(ctx context.Context) bool
	Get(ctx context.Context) (iosapi.ApplicationIncus, error)
	UpdateConfig(ctx context.Context, c iosapi.ApplicationIncusConfig) error
	Start(ctx context.Context) error
	Restart(ctx context.Context) error
	CheckUpdate(ctx context.Context) error
	UpdateStatus() (time.Time, string)
}

// Licenses serves license texts. *system.Licenses implements it.
type Licenses interface {
	Names() []string
	Get(name string) (iosapi.License, bool)
}

// Power powers the machine off. *system.Systemctl implements it. Leave it nil
// to answer system/:poweroff with 501.
type Power interface {
	Poweroff(ctx context.Context) error
}

// Options configures a Server.
type Options struct {
	Host     Host
	App      IncusApp
	Licenses Licenses // optional: nil serves an empty list
	Power    Power    // optional
	// Provision, if set, is mounted at /wei/1.0 so that
	// /os/wei/1.0 reaches it through incusd. It receives the request
	// untouched and the original ResponseWriter, so streaming (http.Flusher)
	// and WebSocket upgrades (http.Hijacker) work.
	Provision http.Handler
	// ActDelay is how long to wait between replying and acting on requests that
	// restart Incus (default 1 s), so the reply gets out before the proxy dies.
	ActDelay time.Duration
	// After returns a channel that fires after d. Default time.After; tests
	// replace it to control when deferred actions run.
	After func(d time.Duration) <-chan time.Time
	Log   *slog.Logger
}

// Server is the IncusOS-compatible API.
type Server struct {
	o   Options
	log *slog.Logger
	mux *http.ServeMux

	mu      sync.Mutex
	closing chan struct{}
	pending sync.WaitGroup
	srv     *http.Server
}

// New returns a Server. Host and App are required.
func New(o Options) (*Server, error) {
	if o.Host == nil || o.App == nil {
		return nil, errors.New("osapi: Host and App are required")
	}
	if o.ActDelay <= 0 {
		o.ActDelay = time.Second
	}
	if o.After == nil {
		o.After = time.After
	}
	s := &Server{o: o, log: o.Log, closing: make(chan struct{})}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	s.mux = http.NewServeMux()
	s.routes()
	return s, nil
}

// provisionPrefix is where the provisioning API is mounted. It's the same
// path on every listener (product.APIPrefix) so that clients don't care how
// they got there.
const provisionPrefix = product.APIPrefix

func underPrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if underPrefix(r.URL.Path, provisionPrefix) {
		if s.o.Provision == nil {
			notFound(w)
			return
		}
		// Not wrapped, not trimmed: the handler expects its full path, and
		// wrapping w would hide Flusher and Hijacker.
		s.o.Provision.ServeHTTP(w, r)
		return
	}
	prefix, ok := proxyPrefix(r)
	if !ok {
		badRequest(w, "invalid "+ProxyHeader+" header")
		return
	}
	s.mux.ServeHTTP(w, r.WithContext(withPrefix(r.Context(), prefix)))
}

// Handler returns the server as an http.Handler.
func (s *Server) Handler() http.Handler { return s }

// later runs fn after ActDelay, off the request, and remembers it so that
// Shutdown can wait. The reply has already been written: upstream does the
// same for anything that restarts the application the request came through.
// A Shutdown during the delay runs it at once rather than dropping work the
// client was told succeeded.
func (s *Server) later(delay time.Duration, what string, fn func(ctx context.Context) error) {
	s.pending.Add(1)
	go func() {
		defer s.pending.Done()
		select {
		case <-s.o.After(delay):
		case <-s.closing:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := fn(ctx); err != nil {
			s.log.Error("deferred action failed", "action", what, "error", err)
		}
	}()
}

// Shutdown stops serving and waits for acknowledged actions to finish.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	select {
	case <-s.closing:
	default:
		close(s.closing)
	}
	s.mu.Unlock()
	var err error
	if srv != nil {
		err = srv.Shutdown(ctx)
		if err != nil {
			_ = srv.Close()
		}
	}
	done := make(chan struct{})
	go func() { s.pending.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		err = errors.Join(err, ctx.Err())
	}
	return err
}

// The real implementations must keep satisfying the interfaces.
var (
	_ Host     = (*system.Host)(nil)
	_ IncusApp = (*incusapp.Manager)(nil)
	_ Licenses = (*system.Licenses)(nil)
	_ Power    = system.Systemctl{}
)
