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

// sshAgentState is what a fake guest agent holds of ssh-agent forwarding: the sockets it was asked for (name to user), and the guest's
// end of the control session.
type sshAgentState struct {
	sessions map[string]string
	sess     *mux.Session
	opens    int
}

func (g *guest) endSSHAgent() {
	if g.sshAgent != nil && g.sshAgent.sess != nil {
		_ = g.sshAgent.sess.Close()
		g.sshAgent.sess = nil
	}
	g.sshAgent = nil
}

var _ incus.SSHAgentAgent = (*agentConn)(nil)

// OldSSHAgent makes the agents of this world ones that make no ssh-agent sockets.
func (w *World) OldSSHAgent(v bool) { w.mu.Lock(); w.oldSSHAgent = v; w.mu.Unlock() }

func (a *agentConn) sshAgentCheck() error {
	a.w.mu.Lock()
	old := a.w.oldSSHAgent
	a.w.mu.Unlock()
	if old {
		return fmt.Errorf("%w: the agent in the machine has no ssh-agent/1", host.ErrAgentTooOld)
	}
	if a.isWindows() {
		return fmt.Errorf("%w: a Windows machine has no agent socket yet", host.ErrSSHAgentUnsupported)
	}
	return nil
}

// PutSSHAgentSession implements incus.SSHAgentAgent.
func (a *agentConn) PutSSHAgentSession(ctx context.Context, id, user string) (*agentapi.SSHAgentSession, error) {
	if err := a.sshAgentCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if !agentapi.ValidSSHAgentSessionID(id) || user == "" {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: "bad session or user"}
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.sshAgent == nil {
		g.sshAgent = &sshAgentState{sessions: map[string]string{}}
	}
	if u, ok := g.sshAgent.sessions[id]; ok && u != user {
		return nil, &host.RemoteError{Status: 409, Code: agentapi.CodeConflict, Message: "the session belongs to another user"}
	}
	g.sshAgent.sessions[id] = user
	return &agentapi.SSHAgentSession{ID: id, Path: "/run/wei-agent-ssh/" + id + "/agent.sock"}, nil
}

// DeleteSSHAgentSession implements incus.SSHAgentAgent.
func (a *agentConn) DeleteSSHAgentSession(ctx context.Context, id string) error {
	if err := a.sshAgentCheck(); err != nil {
		return err
	}
	g, err := a.guest()
	if err != nil {
		return err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.sshAgent != nil {
		delete(g.sshAgent.sessions, id)
	}
	return nil
}

// DialSSHAgentControl implements incus.SSHAgentAgent. The guest's end is kept for the test (World.SSHAgentGuest).
func (a *agentConn) DialSSHAgentControl(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	if err := a.sshAgentCheck(); err != nil {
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
	if g.sshAgent == nil {
		g.sshAgent = &sshAgentState{sessions: map[string]string{}}
	}
	if g.sshAgent.sess != nil {
		_ = g.sshAgent.sess.Close() // a newer stream replaces an older one
	}
	g.sshAgent.sess = r.s
	g.sshAgent.opens++
	a.w.mu.Unlock()
	return hs, nil
}

// SSHAgentGuest is the guest's end of the control session of a machine's agent sockets: a test opens the streams of connections on it
// (nil when there is none).
func (w *World) SSHAgentGuest(instance string) *mux.Session {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.sshAgent != nil {
		return g.sshAgent.sess
	}
	return nil
}

// SSHAgentSessions is the sockets the machine's agent was asked for: name to user.
func (w *World) SSHAgentSessions(instance string) map[string]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]string{}
	if g := w.guests[instance]; g != nil && g.sshAgent != nil {
		for k, v := range g.sshAgent.sessions {
			out[k] = v
		}
	}
	return out
}
