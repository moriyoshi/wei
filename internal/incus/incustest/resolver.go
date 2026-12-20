package incustest

import (
	"context"
	"fmt"
	"net"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/incus"
)

// resolverState is what a fake guest agent holds of its resolver: the configuration it was given, and how many times it was set.
type resolverState struct {
	cfg   agentapi.ResolverConfig
	at    time.Time
	sets  int
	fault string
	// sess is the guest's end of the control session (the end that opens the streams); opens counts the sessions that were opened.
	sess  *mux.Session
	opens int
}

var _ incus.ResolverAgent = (*agentConn)(nil)

// OldResolver makes the Linux agents of this world ones that have no resolver (resolver/1).
func (w *World) OldResolver(v bool) { w.mu.Lock(); w.oldResolver = v; w.mu.Unlock() }

// ResolverOf says what the resolver of an instance was last told, and how many times it was set (ok false: it has none).
func (w *World) ResolverOf(instance string) (cfg agentapi.ResolverConfig, sets int, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	g := w.guests[instance]
	if g == nil || g.resolver == nil {
		return agentapi.ResolverConfig{}, 0, false
	}
	return g.resolver.cfg, g.resolver.sets, true
}

// FailResolver makes the next calls to the resolver of an instance fail with msg ("" mends it).
func (w *World) FailResolver(instance, msg string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		if g.resolver == nil {
			g.resolver = &resolverState{}
		}
		g.resolver.fault = msg
	}
}

func (a *agentConn) resolverCheck() error {
	a.w.mu.Lock()
	old := a.w.oldResolver
	a.w.mu.Unlock()
	if old {
		return fmt.Errorf("%w: the agent in the machine has no resolver/1", host.ErrAgentTooOld)
	}
	return nil
}

// resolverRefuses is what the Windows agent refuses (phase 5a): a configuration for a machine that is not isolated, which needs NRPT (phase 5b).
func (a *agentConn) resolverRefuses(cfg agentapi.ResolverConfig) error {
	if a.isWindows() && cfg.Mode != agentapi.ResolverModeAll {
		return fmt.Errorf("%w: mode: a Windows machine that is not isolated (mode %q) can't have the resolver yet: it needs a name resolution policy rule (NRPT)", host.ErrResolverUnsupported, cfg.Mode)
	}
	return nil
}

// resolverStatusLocked is what the real agent says: ok once it is set (the fake's machine is pointed at it and the probe passes), with the records
// and the generation it was given.
func resolverStatusLocked(g *guest, windows bool) *agentapi.ResolverStatus {
	st := &agentapi.ResolverStatus{State: agentapi.ResolverStateOff}
	if g.resolver == nil || g.resolver.sets == 0 {
		return st
	}
	c := g.resolver.cfg
	pointed := agentapi.ResolverPointedFile
	if windows {
		pointed = agentapi.ResolverPointedNetsh // the interfaces' DNS servers (phase 5a)
	}
	if c.Mode == agentapi.ResolverModeZone {
		pointed = agentapi.ResolverPointedHosts
		st.State = agentapi.ResolverStateFallback
	} else {
		st.State, st.Verified = agentapi.ResolverStateOK, true
	}
	st.Listen, st.Mode, st.Generation, st.Records, st.Pointed = c.Listen+":53", c.Mode, c.Generation, len(c.Records), pointed
	return st
}

// SetResolver implements incus.ResolverAgent. It refuses what the real agent refuses, naming the field.
func (a *agentConn) SetResolver(ctx context.Context, cfg agentapi.ResolverConfig) (*agentapi.ResolverStatus, error) {
	if err := a.resolverCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: err.Error()}
	}
	if err := a.resolverRefuses(cfg); err != nil {
		// as the real agent: what an earlier configuration set up is taken away
		a.w.mu.Lock()
		if g.resolver != nil && g.resolver.sess != nil {
			_ = g.resolver.sess.Close()
		}
		g.resolver = nil
		a.w.mu.Unlock()
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.resolver != nil && g.resolver.fault != "" {
		return nil, &host.RemoteError{Status: 500, Message: g.resolver.fault}
	}
	if g.resolver == nil {
		g.resolver = &resolverState{}
	}
	g.resolver.cfg, g.resolver.at = cfg, time.Now()
	g.resolver.sets++
	return resolverStatusLocked(g, a.isWindows()), nil
}

// ResolverStatus implements incus.ResolverAgent.
func (a *agentConn) ResolverStatus(ctx context.Context) (*agentapi.ResolverStatus, error) {
	if err := a.resolverCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.resolver != nil && g.resolver.fault != "" {
		return nil, &host.RemoteError{Status: 500, Message: g.resolver.fault}
	}
	return resolverStatusLocked(g, a.isWindows()), nil
}

// RemoveResolver implements incus.ResolverAgent.
func (a *agentConn) RemoveResolver(ctx context.Context) error {
	if err := a.resolverCheck(); err != nil {
		return err
	}
	g, err := a.guest()
	if err != nil {
		return err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.resolver != nil && g.resolver.sess != nil {
		_ = g.resolver.sess.Close()
	}
	g.resolver = nil
	return nil
}

// DialResolverControl implements incus.ResolverAgent. The guest's end is kept for the test (World.ResolverGuest).
func (a *agentConn) DialResolverControl(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	if err := a.resolverCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	if g.resolver == nil || g.resolver.sets == 0 {
		a.w.mu.Unlock()
		return nil, &host.RemoteError{Status: 409, Code: agentapi.CodeConflict, Message: "the resolver is not set up"}
	}
	a.w.mu.Unlock()
	hc, gc := net.Pipe()
	type res struct {
		s   *mux.Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := mux.Client(gc, gc, gc, mux.Config{Agent: "fake-guest", MaxStreams: 256})
		ch <- res{s, err}
	}()
	cfg.Agent = "wei"
	hs, err := mux.Server(hc, hc, hc, cfg)
	if err != nil {
		hc.Close()
		gc.Close()
		return nil, err
	}
	var r res
	select {
	case r = <-ch:
	case <-time.After(10 * time.Second):
		_ = hs.Close()
		return nil, fmt.Errorf("%w: the fake guest did not answer", host.ErrUnreachable)
	}
	if r.err != nil {
		_ = hs.Close()
		return nil, r.err
	}
	a.w.mu.Lock()
	if g.resolver != nil {
		if g.resolver.sess != nil {
			_ = g.resolver.sess.Close() // a newer session replaces an older one
		}
		g.resolver.sess = r.s
		g.resolver.opens++
	}
	a.w.mu.Unlock()
	return hs, nil
}

// ResolverGuest is the guest's end of the control session of a machine's resolver: a test opens the streams of questions on it, as the agent does
// (nil when there is none).
func (w *World) ResolverGuest(instance string) *mux.Session {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.resolver != nil {
		return g.resolver.sess
	}
	return nil
}

// ResolverOpens counts the control sessions that were opened for a machine's resolver.
func (w *World) ResolverOpens(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.resolver != nil {
		return g.resolver.opens
	}
	return 0
}
