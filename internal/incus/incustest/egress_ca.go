package incustest

import (
	"context"
	"fmt"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
)

func (a *agentConn) egressCACheck() error {
	a.w.mu.Lock()
	old := a.w.oldEgress || a.w.oldEgressCA
	a.w.mu.Unlock()
	if old {
		return fmt.Errorf("%w: the agent in the machine has no egress-ca/1", host.ErrAgentTooOld)
	}
	return nil
}

// slot is where the machine keeps the CA of a kind.
func (g *guest) slot(kind string) **agentapi.EgressCAConfig {
	if kind == agentapi.EgressCAEnvironment {
		return &g.egressEnvCA
	}
	return &g.egressCA
}

// SetEgressCA implements incus.EgressAgent.
func (a *agentConn) SetEgressCA(ctx context.Context, kind string, cfg agentapi.EgressCAConfig) (*agentapi.EgressCAStatus, error) {
	if err := a.egressCACheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	slot := g.slot(kind)
	if *slot != nil && (*slot).Environment != cfg.Environment {
		return nil, &host.RemoteError{Status: 409, Code: agentapi.CodeConflict, Message: "this machine trusts the CA of another environment (" + (*slot).Environment + "): take it out first"}
	}
	c := cfg
	*slot = &c
	return &agentapi.EgressCAStatus{Installed: true, Kind: kind, Environment: cfg.Environment, Stores: []string{"fake trust store"}}, nil
}

// RemoveEgressCA implements incus.EgressAgent.
func (a *agentConn) RemoveEgressCA(ctx context.Context, kind string) error {
	if err := a.egressCACheck(); err != nil {
		return err
	}
	g, err := a.guest()
	if err != nil {
		return err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	*g.slot(kind) = nil
	return nil
}

// EgressCA is the inspection CA certificate the machine's agent has in its trust store (nil when none).
func (w *World) EgressCA(instance string) *agentapi.EgressCAConfig {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		return g.egressCA
	}
	return nil
}

// EgressEnvCA is the environment CA certificate the machine's agent has in its trust store (nil when none).
func (w *World) EgressEnvCA(instance string) *agentapi.EgressCAConfig {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		return g.egressEnvCA
	}
	return nil
}
