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

// egressState is what a fake guest agent holds of the proxy: the config it was given, and the guest's end of the control
// session (the end that opens the streams). A test drives the guest end the way the real agent's proxy does.
type egressState struct {
	cfg  agentapi.EgressConfig
	sess *mux.Session
	// opens counts the control sessions that were opened.
	opens int
}

func (g *guest) endEgressSession() {
	if g.egress != nil && g.egress.sess != nil {
		_ = g.egress.sess.Close()
		g.egress.sess = nil
	}
}

var _ incus.EgressAgent = (*agentConn)(nil)

func (a *agentConn) egressCheck() error {
	a.w.mu.Lock()
	old := a.w.oldEgress
	a.w.mu.Unlock()
	if old {
		return fmt.Errorf("%w: the agent in the machine has no proxy", host.ErrAgentTooOld)
	}
	return nil
}

// SetEgress implements incus.EgressAgent.
func (a *agentConn) SetEgress(ctx context.Context, cfg agentapi.EgressConfig) (*agentapi.EgressStatus, error) {
	if err := a.egressCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if cfg.Proxy == nil {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: "proxy: required"}
	}
	if err := cfg.Proxy.Validate(); err != nil {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: err.Error()}
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.egress == nil {
		g.egress = &egressState{}
	}
	g.egress.cfg = cfg
	return a.statusLocked(g), nil
}

func (a *agentConn) statusLocked(g *guest) *agentapi.EgressStatus {
	st := &agentapi.EgressStatus{State: agentapi.EgressStateOff}
	if g.egress == nil || g.egress.cfg.Proxy == nil {
		return st
	}
	st.Port = g.egress.cfg.Proxy.Port
	st.Listening = []string{fmt.Sprintf("127.0.0.1:%d", st.Port)}
	st.State = agentapi.EgressStateAway
	if g.egress.sess != nil {
		st.State = agentapi.EgressStateOK
	}
	if a.isWindows() {
		st.Settings = []string{"machine environment (HTTP_PROXY, HTTPS_PROXY, NO_PROXY)", "WinHTTP (machine)", "WinINet (2 user profiles)"}
		return st
	}
	st.Settings = []string{"/etc/environment", "/etc/apt/apt.conf.d/99wei-egress"}
	return st
}

// EgressStatus implements incus.EgressAgent.
func (a *agentConn) EgressStatus(ctx context.Context) (*agentapi.EgressStatus, error) {
	if err := a.egressCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	return a.statusLocked(g), nil
}

// RemoveEgress implements incus.EgressAgent.
func (a *agentConn) RemoveEgress(ctx context.Context) error {
	if err := a.egressCheck(); err != nil {
		return err
	}
	g, err := a.guest()
	if err != nil {
		return err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	g.endEgressSession()
	g.egress = nil
	return nil
}

// DialEgressControl implements incus.EgressAgent. The guest's end is kept for the test (World.EgressGuest).
func (a *agentConn) DialEgressControl(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	if err := a.egressCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	if g.egress == nil || g.egress.cfg.Proxy == nil {
		a.w.mu.Unlock()
		return nil, &host.RemoteError{Status: 409, Code: agentapi.CodeConflict, Message: "the proxy is not set up"}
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
	g.endEgressSession() // a newer stream replaces an older one
	g.egress.sess = r.s
	g.egress.opens++
	a.w.mu.Unlock()
	return hs, nil
}

// EgressGuest is the guest's end of the control session of a machine's proxy: a test opens the streams of connections on it,
// as the agent's proxy does (nil when there is none).
func (w *World) EgressGuest(instance string) *mux.Session {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.egress != nil {
		return g.egress.sess
	}
	return nil
}

// EgressConfig is the proxy the machine's agent was told to run (nil when none).
func (w *World) EgressConfig(instance string) *agentapi.EgressProxy {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.egress != nil {
		return g.egress.cfg.Proxy
	}
	return nil
}

// EgressOpens counts the control sessions that were opened for a machine.
func (w *World) EgressOpens(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.egress != nil {
		return g.egress.opens
	}
	return 0
}
