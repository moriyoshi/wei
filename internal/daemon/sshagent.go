package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/sshagent"
)

// sshAgentHost offers the engine's machines to the ssh-agent service.
type sshAgentHost struct{ e engine.SSHAgenter }

func (h sshAgentHost) Attach(ctx context.Context, env, machine string) (*mux.Session, error) {
	return h.e.SSHAgentAttach(ctx, env, machine)
}

func (h sshAgentHost) OpenSession(ctx context.Context, env, machine, id, user string) (string, error) {
	return h.e.SSHAgentOpenSession(ctx, env, machine, id, user)
}

func (h sshAgentHost) CloseSession(ctx context.Context, env, machine, id string) error {
	err := h.e.SSHAgentCloseSession(ctx, env, machine, id)
	var ee *engine.Error
	if errors.As(err, &ee) && ee.Kind == engine.KindNotFound {
		return nil
	}
	return err
}

func sshAgentConfig(c config.SSHAgent) sshagent.Config {
	kh := c.KnownHosts
	if len(kh) == 0 {
		kh = []string{config.DefaultKnownHosts}
	}
	return sshagent.Config{Enabled: c.On(), Socket: c.Socket, Command: c.Command, KnownHosts: kh,
		ConfirmSeconds: c.ConfirmSeconds, MaxGrantMinutes: c.MaxGrantMinutes, RefuseLeases: c.RefuseLeases}
}

// startSSHAgent starts the ssh-agent service over the engine, when the engine can offer machines to it.
func (d *Daemon) startSSHAgent(o Options, lg *slog.Logger) (*sshagent.Service, error) {
	var host sshagent.Host
	if eg, ok := d.eng.(engine.SSHAgenter); ok {
		host = sshAgentHost{eg}
	}
	svc, err := sshagent.New(sshagent.Options{Dir: strings.TrimRight(o.StateDir, "/"), Config: sshAgentConfig(o.Config.SSHAgent), Host: host, Log: lg})
	if err != nil {
		return nil, err
	}
	d.sshAgentSvc.Store(svc)
	if s, ok := d.eng.(interface{ SetSSHAgentHook(engine.SSHAgentHook) }); ok {
		s.SetSSHAgentHook(d.sshAgentHook)
	}
	return svc, nil
}

// sshAgentHook is what the engine calls for a terminal or a job it is about to start: a socket for it, or none.
func (d *Daemon) sshAgentHook(ctx context.Context, env, machine, user, idHint string) (*engine.SSHAgentSession, error) {
	svc := d.sshAgentSvc.Load()
	if svc == nil {
		return nil, nil
	}
	s, err := svc.Begin(ctx, env, machine, user, idHint)
	if err != nil || s == nil {
		return nil, err
	}
	return &engine.SSHAgentSession{Env: s.Env, Close: s.Close}, nil
}
