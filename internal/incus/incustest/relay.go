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

// relayState is what a fake guest agent holds of one relay: the user its socket is for (empty: none), and the guest's end of the control
// session.
type relayState struct {
	user  string
	sess  *mux.Session
	opens int
}

func (g *guest) endRelays() {
	for _, r := range g.relays {
		if r.sess != nil {
			_ = r.sess.Close()
		}
	}
	g.relays = nil
}

var _ incus.RelayAgent = (*agentConn)(nil)

// OldRelay makes the agents of this world ones that have no relays (relay/1).
func (w *World) OldRelay(v bool) { w.mu.Lock(); w.oldRelay = v; w.mu.Unlock() }

func (a *agentConn) relayCheck(name string) error {
	if err := agentapi.CheckRelayName(name); err != nil {
		return &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: err.Error()}
	}
	a.w.mu.Lock()
	old := a.w.oldRelay
	a.w.mu.Unlock()
	if old {
		return fmt.Errorf("%w: the agent in the machine has no relay/1", host.ErrAgentTooOld)
	}
	if a.isWindows() {
		return fmt.Errorf("%w: a Windows machine has no relays yet", host.ErrRelayUnsupported)
	}
	return nil
}

// relayLocked finds the state of the named relay of g, making it if need be. w.mu is held.
func (g *guest) relayLocked(name string) *relayState {
	if g.relays == nil {
		g.relays = map[string]*relayState{}
	}
	if g.relays[name] == nil {
		g.relays[name] = &relayState{}
	}
	return g.relays[name]
}

// PutRelay implements incus.RelayAgent.
func (a *agentConn) PutRelay(ctx context.Context, name string, cfg agentapi.RelayConfig) (*agentapi.RelayStatus, error) {
	if err := a.relayCheck(name); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if err := cfg.Check(name); err != nil {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: err.Error()}
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	r := g.relayLocked(name)
	r.user = cfg.User
	return &agentapi.RelayStatus{Name: name, Socket: agentapi.RelaySocket(agentapi.RelayDir(name), name), Connected: r.sess != nil}, nil
}

// DeleteRelay implements incus.RelayAgent.
func (a *agentConn) DeleteRelay(ctx context.Context, name string) error {
	if err := a.relayCheck(name); err != nil {
		return err
	}
	g, err := a.guest()
	if err != nil {
		return err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if r := g.relays[name]; r != nil {
		r.user = ""
	}
	return nil
}

// DialRelayControl implements incus.RelayAgent. The guest's end is kept for the test (World.RelayGuest).
func (a *agentConn) DialRelayControl(ctx context.Context, name string, cfg mux.Config) (*mux.Session, error) {
	if err := a.relayCheck(name); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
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
	rs := g.relayLocked(name)
	if rs.sess != nil {
		_ = rs.sess.Close() // a newer stream replaces an older one
	}
	rs.sess = r.s
	rs.opens++
	a.w.mu.Unlock()
	return hs, nil
}

// RelayGuest is the guest's end of the control session of a machine's relay: a test opens the streams of connections on it (nil when there
// is none).
func (w *World) RelayGuest(instance, name string) *mux.Session {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.relays[name] != nil {
		return g.relays[name].sess
	}
	return nil
}

// RelayUser is the user the machine's relay socket was asked for ("" when it was not asked for or was removed).
func (w *World) RelayUser(instance, name string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.relays[name] != nil {
		return g.relays[name].user
	}
	return ""
}
