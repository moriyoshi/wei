package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/narrow"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/tailnet"
)

// tailnetEngine is the engine as the feature sees it: the real one (the fake
// manages no machines to offer), or a test's.
func (d *Daemon) tailnetEngine() (narrow.Engine, error) {
	if d.opts.NarrowEngine != nil {
		return d.opts.NarrowEngine, nil
	}
	e, ok := d.eng.(narrow.Engine)
	if !ok {
		return nil, errors.New("tailscale.enabled needs the engine that is backed by Incus (not --fake-engine)")
	}
	return e, nil
}

// reconcileEvery is how often a running feature looks at the host program's service, and starts it if it is not running.
const reconcileEvery = 20 * time.Second

// switchFile is the daemon's record of what a person chose (in its state directory); the configuration file's tailscale.enabled
// overrides it.
const switchFile = "tailnet-feature.json"

// tailnetFeature is the Tailscale feature, which a person turns on and off while the daemon runs (PUT /tailnet), or which the
// configuration file settles. On: the list of machines (the service), the narrow socket, and the host program's units, which the
// daemon starts and keeps started. Off: none of them exists (no file is read, no socket, no goroutine, and no word is logged), and
// the program's service is stopped.
//
// It is the provision.Tailnet of the handlers, and turns each call over to the service that is there; Active says whether one is.
type tailnetFeature struct {
	d       *Daemon
	baseCtx context.Context
	units   tailnet.Units // nil: the program's service is not the daemon's to start

	nmu sync.Mutex // owns ln and srv: the narrow listener and its server
	ln  net.Listener
	srv *http.Server

	// mu makes one change at a time (turning on or off can take a while: the program's service is stopped); current is what the
	// handlers read meanwhile.
	mu      sync.Mutex
	current atomic.Pointer[tailnet.Service]
	closed  bool
	cancel  context.CancelFunc // ends the goroutines of the running feature
	loops   sync.WaitGroup
	kick    chan struct{}
	// unitErr is why the program's service could not be started, in words (guarded by umu).
	umu     sync.Mutex
	unitErr string

	subMu sync.Mutex
	subs  map[chan struct{}]struct{}
}

func newTailnetFeature(d *Daemon, baseCtx context.Context) *tailnetFeature {
	f := &tailnetFeature{d: d, baseCtx: baseCtx, units: d.opts.TailnetUnits, subs: map[chan struct{}]struct{}{}}
	// The feature hears of specs, destroyed machines and deleted environments the way every feature does (Funnel asks, and the rules that end
	// with a machine); while it is off there is nobody to tell.
	d.services.Add(tailnetServices{f})
	return f
}

// tailnetServices is the feature as a service.Service: it passes on to the service that is there, if one is.
type tailnetServices struct{ f *tailnetFeature }

func (tailnetServices) Name() string { return "tailnet" }
func (t tailnetServices) SyncSpec(ctx context.Context, env string, spec *api.EnvironmentSpec) {
	if s := t.f.svc(); s != nil {
		s.SyncSpec(ctx, env, spec)
	}
}
func (t tailnetServices) MachineGone(env, machine string) {
	if s := t.f.svc(); s != nil {
		s.MachineGone(env, machine)
	}
}
func (t tailnetServices) EnvironmentGone(env string) {
	if s := t.f.svc(); s != nil {
		s.EnvironmentGone(env)
	}
}

// lock is what the configuration file settles: "on", "off" or "" (a person decides).
func (f *tailnetFeature) lock() string { return f.d.opts.Config.Tailscale.Lock() }

func (f *tailnetFeature) chosen() bool {
	b, err := os.ReadFile(filepath.Join(f.d.opts.StateDir, switchFile))
	if err != nil {
		return false
	}
	var v struct {
		Enabled bool `json:"enabled"`
	}
	return json.Unmarshal(b, &v) == nil && v.Enabled
}

func (f *tailnetFeature) choose(on bool) error {
	b, _ := json.Marshal(struct {
		Enabled bool `json:"enabled"`
	}{on})
	path := filepath.Join(f.d.opts.StateDir, switchFile)
	tmp, err := os.CreateTemp(f.d.opts.StateDir, ".tailnet-feature-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// begin turns the feature on at the daemon's start when the file or the person's earlier choice says so.
func (f *tailnetFeature) begin() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.lock() {
	case "off":
		f.forgetFunnel()
		return nil
	case "on":
		return f.turnOn()
	}
	if !f.chosen() {
		f.forgetFunnel()
		return nil
	}
	if err := f.turnOn(); err != nil {
		// A choice that can't be kept (this engine has no machines to offer) does not stop the daemon; a configuration file's does.
		f.d.log.Warn("the Tailscale feature was turned on, and can't be started", "error", err)
	}
	return nil
}

// forgetFunnel closes the Funnel rules that a file of an earlier run holds, when the feature starts off: it makes no file and says nothing
// unless a rule was there, and a feature that is turned on later starts with no rule public.
func (f *tailnetFeature) forgetFunnel() {
	n, err := tailnet.ForgetFunnel(filepath.Join(f.d.opts.StateDir, "tailnet.json"), f.d.changes)
	if err != nil {
		f.d.log.Warn("the Funnel rules of the tailnet feature could not be closed", "error", err)
		return
	}
	if n > 0 {
		f.d.log.Info("funnel rules closed: the tailnet feature is off", "rules", n)
	}
}

// Active says whether the feature is on.
func (f *tailnetFeature) Active() bool { return f.current.Load() != nil }

func (f *tailnetFeature) svc() *tailnet.Service { return f.current.Load() }

func offMessage(lock string) string {
	if lock == "off" {
		return "Tailscale is turned off by `tailscale: {enabled: false}` in /etc/wei/config.yaml: remove that line to turn it on with `wei tailnet on` (see docs/tailscale.md)"
	}
	return "Tailscale is turned off: turn it on with `wei tailnet on`, or with the switch on the Tailnet page of the web UI (see docs/tailscale.md)"
}

var errFeatureOff = engine.ConflictCode(api.CodeTailnetOff, "Tailscale is turned off")

// Switch turns the feature on or off and answers with the overview as it is then.
func (f *tailnetFeature) Switch(ctx context.Context, on bool) (api.TailnetOverview, error) {
	f.mu.Lock()
	if l := f.lock(); l != "" {
		f.mu.Unlock()
		return api.TailnetOverview{}, engine.ConflictCode(api.CodeTailnetLocked, "tailscale.enabled in /etc/wei/config.yaml settles this (it is %q); change the file, and restart weid", l)
	}
	if f.closed {
		f.mu.Unlock()
		return api.TailnetOverview{}, engine.Unavailable("the daemon is stopping")
	}
	was := f.current.Load() != nil
	var err error
	switch {
	case on && !was:
		if err = f.turnOn(); err == nil {
			if err = f.choose(true); err != nil {
				f.turnOff()
				err = engine.Unavailable("the choice could not be kept: %v", err)
			}
		} else {
			err = engine.Conflict("%v", err)
		}
	case !on && was:
		if svc := f.current.Load(); svc != nil {
			svc.CloseAllFunnel()
		}
		f.turnOff()
		if cerr := f.choose(false); cerr != nil {
			f.d.log.Warn("the choice to turn Tailscale off could not be kept", "error", cerr)
		}
	case !on && f.chosen():
		_ = f.choose(false)
	}
	f.mu.Unlock()
	f.notify()
	if err != nil {
		return api.TailnetOverview{}, err
	}
	return f.Overview(ctx), nil
}

// turnOn makes the service and the narrow socket, and the goroutines that keep them and the program's units going. f.mu is held.
func (f *tailnetFeature) turnOn() error {
	d := f.d
	o := d.opts
	if f.closed {
		return errors.New("the daemon is stopping")
	}
	eng, err := d.tailnetEngine()
	if err != nil {
		return err
	}
	key := o.Config.Tailscale.AuthKeyFile
	if key == "" {
		key = product.TailscaleAuthKeyFile
	}
	svc, err := tailnet.Open(tailnet.Options{
		Path: filepath.Join(o.StateDir, "tailnet.json"), Engine: machinesWithEnvironments{Engine: eng, envs: d.eng},
		AuthKeyFile: key, Log: d.log.With("feature", "tailscale"), FunnelForbidden: o.Config.Tailscale.FunnelForbidden(), Changes: d.changes,
	})
	if err != nil {
		return fmt.Errorf("tailscale: %w", err)
	}
	// What the Vagrantfiles ask of Funnel: the specs were put before this service was made.
	svc.SyncAll(f.baseCtx, d.eng)
	if err := f.openNarrow(svc, eng); err != nil {
		return err
	}
	d.tailnet = svc
	f.current.Store(svc)
	ctx, cancel := context.WithCancel(f.baseCtx)
	f.cancel = cancel
	f.kick = make(chan struct{}, 1)
	f.setUnitErr(nil)
	f.loops.Add(2)
	go func() { defer f.loops.Done(); svc.Run(ctx) }()
	// An environment's own auth key goes with the environment.
	go func() { defer f.loops.Done(); svc.Watch(ctx, d.eng) }()
	// What the service says is passed on to the feature's own listeners, which outlive it.
	ch, unsub := svc.Subscribe()
	f.loops.Add(1)
	go func() {
		defer f.loops.Done()
		defer unsub()
		for {
			select {
			case <-ch:
				f.notify()
			case <-ctx.Done():
				return
			}
		}
	}()
	if f.units != nil {
		f.loops.Add(1)
		go func() { defer f.loops.Done(); f.keepUnits(ctx, f.kick) }()
		f.kick <- struct{}{}
	}
	d.log.Info("Tailscale is on", "socket", f.narrowPath())
	return nil
}

// turnOff stops the program's units, then closes the narrow socket and ends the service's goroutines. f.mu is held. The devices
// keep their keys (the program's state is not touched), and the list of machines stays in the daemon's file.
func (f *tailnetFeature) turnOff() {
	d := f.d
	if f.cancel != nil {
		f.cancel()
	}
	f.loops.Wait()
	f.cancel = nil
	if f.units != nil {
		ctx, c := context.WithTimeout(context.Background(), 50*time.Second)
		if err := f.units.Stop(ctx); err != nil {
			d.log.Warn("the host program's service could not be stopped", "error", err)
		}
		c()
	}
	f.current.Store(nil)
	f.closeNarrow(3 * time.Second)
	d.tailnet = nil
	f.setUnitErr(nil)
	d.log.Info("Tailscale is off")
}

// shutdown ends the feature with the daemon. The program's service is left running, as it is when the daemon is restarted: its
// devices stay on the network, and the new daemon finds it.
func (f *tailnetFeature) shutdown(wait time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	if f.cancel != nil {
		f.cancel()
	}
	f.loops.Wait()
	f.closeNarrow(wait)
}

// keepUnits starts the program's units, and starts them again when they are found stopped (a restart of the daemon, an upgrade of
// the package, or a person's `systemctl stop`: turning the feature off is how to keep it stopped).
func (f *tailnetFeature) keepUnits(ctx context.Context, kick <-chan struct{}) {
	t := time.NewTicker(reconcileEvery)
	defer t.Stop()
	for {
		if !f.units.Active(ctx) {
			err := f.units.Start(ctx)
			if ctx.Err() != nil {
				return
			}
			f.setUnitErr(err)
		} else {
			f.setUnitErr(nil)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
	}
}

func (f *tailnetFeature) setUnitErr(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	f.umu.Lock()
	changed := f.unitErr != msg
	f.unitErr = msg
	f.umu.Unlock()
	if changed {
		if err != nil {
			f.d.log.Warn("the host program's service could not be started", "error", msg)
		}
		f.notify()
	}
}

func (f *tailnetFeature) notify() {
	f.subMu.Lock()
	defer f.subMu.Unlock()
	for ch := range f.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Subscribe has a value whenever the overview may have changed (also when the feature is turned on or off).
func (f *tailnetFeature) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	f.subMu.Lock()
	f.subs[ch] = struct{}{}
	f.subMu.Unlock()
	return ch, func() {
		f.subMu.Lock()
		delete(f.subs, ch)
		f.subMu.Unlock()
	}
}

// Overview is GET /tailnet: the service's, or an empty one that says how to turn the feature on.
func (f *tailnetFeature) Overview(ctx context.Context) api.TailnetOverview {
	svc := f.current.Load()
	f.umu.Lock()
	unitErr := f.unitErr
	f.umu.Unlock()
	if svc == nil {
		return api.TailnetOverview{Locked: lockedOf(f.lock()), Problems: []string{offMessage(f.lock())}, Machines: []api.TailnetMachine{}, EnvironmentKeys: []api.TailnetEnvKey{}, EnvironmentDefaults: []api.TailnetEnvDefault{}}
	}
	o := svc.Overview(ctx)
	o.Locked = lockedOf(f.lock())
	o.ServiceError = unitErr
	if unitErr != "" {
		o.Problems = append([]string{"The host program's service could not be started: " + unitErr + " (is the package installed completely? see docs/tailscale-troubleshooting.md)"}, o.Problems...)
	}
	return o
}

func lockedOf(l string) string { return l }

func (f *tailnetFeature) Machine(ctx context.Context, env, machine string) (api.TailnetMachine, error) {
	s := f.svc()
	if s == nil {
		return api.TailnetMachine{}, errFeatureOff
	}
	return s.Machine(ctx, env, machine)
}

func (f *tailnetFeature) Enable(ctx context.Context, env, machine string, req api.TailnetRequest) (api.TailnetMachine, error) {
	s := f.svc()
	if s == nil {
		return api.TailnetMachine{}, errFeatureOff
	}
	return s.Enable(ctx, env, machine, req)
}

func (f *tailnetFeature) Disable(ctx context.Context, env, machine string) error {
	s := f.svc()
	if s == nil {
		return nil
	}
	return s.Disable(ctx, env, machine)
}

func (f *tailnetFeature) OpenFunnel(ctx context.Context, env, machine string, public int, req api.TailnetFunnelRequest, by string) (api.TailnetFunnelRule, error) {
	s := f.svc()
	if s == nil {
		return api.TailnetFunnelRule{}, errFeatureOff
	}
	return s.OpenFunnel(ctx, env, machine, public, req, by)
}

func (f *tailnetFeature) CloseFunnel(ctx context.Context, env, machine string, public int, by string) error {
	s := f.svc()
	if s == nil {
		return nil
	}
	return s.CloseFunnel(ctx, env, machine, public, by)
}

func (f *tailnetFeature) DeclineFunnel(ctx context.Context, env, machine string, public int, by string) error {
	s := f.svc()
	if s == nil {
		return errFeatureOff
	}
	return s.DeclineFunnel(ctx, env, machine, public, by)
}

func (f *tailnetFeature) FunnelPort(ctx context.Context, env, machine string, public int) (api.TailnetFunnelPort, error) {
	s := f.svc()
	if s == nil {
		return api.TailnetFunnelPort{}, errFeatureOff
	}
	return s.FunnelPort(ctx, env, machine, public)
}

func (f *tailnetFeature) EnableAll(ctx context.Context, env string, req api.TailnetMembersRequest) (api.TailnetMembersResult, error) {
	s := f.svc()
	if s == nil {
		return api.TailnetMembersResult{}, errFeatureOff
	}
	return s.EnableAll(ctx, env, req)
}

func (f *tailnetFeature) DisableAll(ctx context.Context, env string) (api.TailnetMembersResult, error) {
	s := f.svc()
	if s == nil {
		return api.TailnetMembersResult{Environment: api.Name(env), Results: []api.TailnetMemberResult{}}, nil
	}
	return s.DisableAll(ctx, env)
}

func (f *tailnetFeature) ClearDefault(ctx context.Context, env string) error {
	s := f.svc()
	if s == nil {
		return nil
	}
	return s.ClearDefault(ctx, env)
}

func (f *tailnetFeature) AuthKeySet() bool {
	s := f.svc()
	return s != nil && s.AuthKeySet()
}

func (f *tailnetFeature) SetAuthKey(key string) error {
	s := f.svc()
	if s == nil {
		return errFeatureOff
	}
	return s.SetAuthKey(key)
}

func (f *tailnetFeature) ClearAuthKey() error {
	s := f.svc()
	if s == nil {
		return errFeatureOff
	}
	return s.ClearAuthKey()
}

func (f *tailnetFeature) EnvKey(ctx context.Context, env string) (api.TailnetEnvKey, error) {
	s := f.svc()
	if s == nil {
		return api.TailnetEnvKey{}, errFeatureOff
	}
	return s.EnvKey(ctx, env)
}

func (f *tailnetFeature) SetEnvKey(ctx context.Context, env, key string, ephemeral bool) (api.TailnetEnvKey, error) {
	s := f.svc()
	if s == nil {
		return api.TailnetEnvKey{}, errFeatureOff
	}
	return s.SetEnvKey(ctx, env, key, ephemeral)
}

func (f *tailnetFeature) ClearEnvKey(ctx context.Context, env string) (api.TailnetEnvKey, error) {
	s := f.svc()
	if s == nil {
		return api.TailnetEnvKey{}, errFeatureOff
	}
	return s.ClearEnvKey(ctx, env)
}

// machinesWithEnvironments is what the tailnet service asks of the engine: the machines (the narrow socket's engine, which a test
// may replace) and whether an environment exists.
type machinesWithEnvironments struct {
	narrow.Engine
	envs interface {
		GetEnvironment(ctx context.Context, env string) (api.Environment, error)
	}
}

func (m machinesWithEnvironments) GetEnvironment(ctx context.Context, env string) (api.Environment, error) {
	return m.envs.GetEnvironment(ctx, env)
}

func (f *tailnetFeature) narrowPath() string {
	if p := f.d.opts.NarrowSocket; p != "" {
		return p
	}
	return product.NarrowSocketPath
}

// openNarrow makes the narrow socket and serves it. The machines it enables are the list that people keep through the API; no file
// of a policy exists.
func (f *tailnetFeature) openNarrow(svc *tailnet.Service, eng narrow.Engine) error {
	d := f.d
	o := d.opts
	path := f.narrowPath()
	group := o.NarrowGroup
	if group == "" {
		group = product.TailscaleGroup
	}
	// The socket belongs to the program's own group, never incus-admin (that is root-equivalent). A group that is not there (the
	// package is not installed completely) leaves the socket root's; the program can't use it, and the overview says that the
	// program is not there.
	ln, err := listenUnix(path, group, false, 0o660, d.log)
	if err != nil {
		return fmt.Errorf("narrow socket: %w", err)
	}
	policy := svc.Policy
	if o.NarrowPolicy != nil {
		policy = o.NarrowPolicy
	}
	h := narrow.New(narrow.Options{Engine: eng, Policy: policy, Hooks: svc, Log: d.log.With("socket", "narrow")})
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return f.baseCtx },
		ErrorLog:          slog.NewLogLogger(d.log.Handler(), slog.LevelWarn),
	}
	f.nmu.Lock()
	f.ln, f.srv = ln, srv
	f.nmu.Unlock()
	d.serve(func() error { return srv.Serve(ln) })
	d.log.Info("narrow socket", "socket", path)
	return nil
}

// closeNarrow closes the narrow listener and server, if there are any. The fields have one owner (nmu); they are taken out under the
// lock and closed outside it, so it is safe to call twice, from a switch and from a shutdown at the same time.
func (f *tailnetFeature) closeNarrow(wait time.Duration) {
	f.nmu.Lock()
	ln, srv := f.ln, f.srv
	f.ln, f.srv = nil, nil
	f.nmu.Unlock()
	if srv != nil {
		ctx, c := context.WithTimeout(context.Background(), wait)
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
		c()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

// closeListener closes the listener at once (the daemon's teardown), leaving the server to closeNarrow.
func (f *tailnetFeature) closeListener() {
	f.nmu.Lock()
	ln := f.ln
	f.nmu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
}
