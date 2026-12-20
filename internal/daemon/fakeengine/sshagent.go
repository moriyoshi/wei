package fakeengine

import (
	"context"
	"fmt"
	"io"
	"os/user"
	"sync"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
)

// sshFake is the fake engine with the ssh-agent feature's side: a machine's sockets are made by the real guest agent's code, in this
// process (internal/egress/fakeguest), and the terminal says where its socket is, so that a scenario can act as a program in it.
type sshFake struct {
	*egressFake
	mu   sync.Mutex
	hook engine.SSHAgentHook
}

var (
	_ engine.SSHAgenter = (*sshFake)(nil)
	_ interface {
		SetSSHAgentHook(engine.SSHAgentHook)
	} = (*sshFake)(nil)
)

func newSSHFake(e *egressFake) *sshFake { return &sshFake{egressFake: e} }

// SetSSHAgentHook is how the daemon gives the engine its ssh-agent service.
func (e *sshFake) SetSSHAgentHook(h engine.SSHAgentHook) {
	e.mu.Lock()
	e.hook = h
	e.mu.Unlock()
}

// fakeUser is the account the fake's sockets are for: the real agent here is not root and can make sockets for its own user only.
func fakeUser() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "root"
}

// SSHAgentAttach implements engine.SSHAgenter.
func (e *sshFake) SSHAgentAttach(ctx context.Context, env, name string) (*mux.Session, error) {
	fg, err := e.guestOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return fg.g.AttachSSHAgent(ctx, mux.Config{})
}

// SSHAgentOpenSession implements engine.SSHAgenter.
func (e *sshFake) SSHAgentOpenSession(ctx context.Context, env, name, id, _ string) (string, error) {
	fg, err := e.guestOf(ctx, env, name)
	if err != nil {
		return "", err
	}
	s, err := fg.g.PutSSHAgentSession(ctx, id, fakeUser())
	if err != nil {
		return "", err
	}
	return s.Path, nil
}

// SSHAgentCloseSession implements engine.SSHAgenter.
func (e *sshFake) SSHAgentCloseSession(ctx context.Context, env, name, id string) error {
	e.egressFake.mu.Lock()
	fg := e.guests[env+"/"+name]
	e.egressFake.mu.Unlock()
	if fg == nil {
		return nil
	}
	return fg.g.DeleteSSHAgentSession(ctx, id)
}

// Terminal implements engine.Engine: the echo shell, with the agent socket that the machine's policy gives it (a line says where).
func (e *sshFake) Terminal(ctx context.Context, env, machine string, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (int, error) {
	e.mu.Lock()
	hook := e.hook
	e.mu.Unlock()
	if hook != nil {
		// What the shell's environment would hold: a scenario reads the socket from this line (internal/e2e ssh_agent_probe).
		sock := ""
		sess, err := hook(ctx, env, machine, fakeUser(), "")
		if err == nil && sess != nil {
			defer sess.Close()
			sock = sess.Env["SSH_AUTH_SOCK"]
		}
		fmt.Fprintf(stream, "SSH_AUTH_SOCK=%s\r\n", sock)
	}
	return e.egressFake.Fake.Terminal(ctx, env, machine, size, stream, resize)
}

var _ = agentapi.CapSSHAgent
