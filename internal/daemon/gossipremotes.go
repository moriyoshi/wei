package daemon

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/gossipremote"
	"github.com/moriyoshi/wei/internal/sshagent"
)

// startGossipRemotes starts the environments' Gossip remotes (internal/gossipremote): the registry that makes the egress rule for each remote and has the
// Gossip plugin fetch it. It needs the plugin service (and then the egress service's daemon rules); an engine that can't make plugin instances has none.
func (d *Daemon) startGossipRemotes(ctx context.Context, o Options, lg *slog.Logger) (*gossipremote.Service, error) {
	if d.pluginSvc.Load() == nil {
		return nil, nil
	}
	opt := gossipremote.Options{
		Dir: strings.TrimRight(o.StateDir, "/"),
		Plugins: func() gossipremote.Plugins {
			if ps := d.pluginSvc.Load(); ps != nil {
				return ps
			}
			return nil
		},
		Egress: pluginEgress{d}, Changes: d.changes, Log: lg,
		// The commits of a push are signed by the daemon's own SSH agent (the one it was told about in ssh_agent.socket or ssh_agent.command), never a machine's.
		Signer: func() gossipremote.Signer {
			if d.sshAgent == nil {
				return nil
			}
			return agentSigner{d.sshAgent}
		},
	}
	if o.FakeEngine {
		opt.Poll, opt.FetchPoll = 300*time.Millisecond, 200*time.Millisecond // the fake's scenarios don't wait whole seconds
	}
	svc, err := gossipremote.New(opt)
	if err != nil {
		return nil, err
	}
	d.gossipRemotes.Store(svc)
	svc.Start(ctx)
	return svc, nil
}

// agentSigner has the SSH agent service sign what Gossip publishes.
type agentSigner struct{ s *sshagent.Service }

func (a agentSigner) SigningKeys(ctx context.Context) ([]gossipremote.SigningKey, error) {
	keys, err := a.s.SigningKeys(ctx)
	out := make([]gossipremote.SigningKey, len(keys))
	for i, k := range keys {
		out[i] = gossipremote.SigningKey{Fingerprint: k.Fingerprint, Type: k.Type, Comment: k.Comment}
	}
	return out, err
}

func (a agentSigner) SignSSHSIG(ctx context.Context, fingerprint, namespace string, msg []byte) ([]byte, error) {
	return a.s.SignSSHSIG(ctx, fingerprint, namespace, msg)
}
