package vagrantcli

import (
	"context"
	"io"
	"os"
	"runtime"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/sshagent"
)

// agentOffer is the person's agent as it is offered for one session that this command opens in a machine (`ssh`, `exec`): while it
// lives, the machine's programs can use the agent through the daemon, which applies the machine's policy. It ends with the session.
type agentOffer struct {
	offer  *sshagent.Offer
	relay  *sshagent.Relay
	cancel context.CancelFunc
	// noAgent: a person turned agent forwarding off for the machine, so ssh must not forward the agent either.
	noAgent bool
}

// Lease is the lease to give the terminal, or "".
func (o *agentOffer) Lease() string {
	if o == nil || o.offer == nil {
		return ""
	}
	return o.offer.ID
}

// Env is what to add to the environment of the ssh program, so that the agent it forwards is the relay.
func (o *agentOffer) Env() []string {
	if o == nil || o.relay == nil {
		return nil
	}
	return []string{"SSH_AUTH_SOCK=" + o.relay.Path}
}

// Close ends the offer and removes the relay's socket.
func (o *agentOffer) Close() {
	if o == nil {
		return
	}
	if o.relay != nil {
		o.relay.Close()
	}
	if o.offer != nil {
		_ = o.offer.Close()
	}
	o.cancel()
}

// offerAgent offers this command's own agent ($SSH_AUTH_SOCK) for a session in the machine, when the daemon says the machine forwards
// its agent. relay says that the session is an ssh program, which gets a socket of its own to forward (a machine without sshd gets
// the lease through its terminal instead). It never fails the command: a daemon without the feature, or a machine that does not forward
// its agent, gets what the command did before (ssh -A, when the spec says so).
func (s *session) offerAgent(ctx context.Context, ts *targetSet, machine string, relay bool) *agentOffer {
	if s.cl == nil {
		return nil
	}
	m, err := s.cl.MachineSSHAgent(ctx, ts.Env, machine)
	if err != nil {
		return nil // an older daemon, or the machine is gone: nothing to do
	}
	if !m.Enabled {
		if m.Origin == "person" {
			return &agentOffer{noAgent: true, cancel: func() {}}
		}
		return nil
	}
	dial := sshagent.LocalAgent(s.a.Getenv("SSH_AUTH_SOCK"))
	o := &agentOffer{}
	octx, cancel := context.WithCancel(ctx)
	o.cancel = cancel
	if m.Policy.Source != api.SSHAgentSourceDaemon && dial != nil {
		conn, err := s.cl.DialSSHAgentLease(octx, ts.Env, machine)
		if err == nil {
			o.offer, err = sshagent.OfferAgent(octx, conn, dial)
			if err != nil {
				_ = conn.Close()
			}
		}
		if err != nil {
			s.ui.WarnOnce("ssh-agent-lease:"+machine, machine, "Your SSH agent can't be offered to the daemon ("+err.Error()+"); only the daemon's own agent, if it has one, is used.")
		}
	}
	if relay && runtime.GOOS != "windows" {
		lease := o.Lease()
		r, err := sshagent.NewRelay(octx, func(c context.Context) (io.ReadWriteCloser, error) {
			return s.cl.DialSSHAgentConnect(c, ts.Env, machine, lease)
		})
		if err != nil {
			s.ui.WarnOnce("ssh-agent-relay:"+machine, machine, "The agent socket for ssh can't be made ("+err.Error()+").")
		} else {
			o.relay = r
		}
	}
	if relay && o.relay == nil {
		// The machine's policy can't be applied to what ssh would forward, so it forwards nothing: -A would hand the machine your agent
		// as it is.
		o.noAgent = true
		s.ui.WarnOnce("ssh-agent-noA:"+machine, machine, "The machine's agent policy can't be applied to this ssh program on this computer, so your agent is not forwarded by ssh. The programs of the machine's other sessions (`"+s.a.Prog+" ssh` without an SSH server, the web terminal) still use it.")
	}
	if m.Policy.Confirm != api.SSHAgentConfirmNever {
		s.ui.WarnOnce("ssh-agent-confirm:"+machine, machine, "Signatures with your SSH agent wait for you: run `"+s.a.Prog+" ssh-agent pending -w` in another terminal, or use the web UI.")
	}
	return o
}

// childEnv is the environment of a child that gets the offer's socket.
func childEnv(extra []string) []string {
	if len(extra) == 0 {
		return nil
	}
	return append(os.Environ(), extra...)
}
