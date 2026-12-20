package incusengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"

	iapi "github.com/lxc/incus/v7/shared/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/provisioner"
)

var _ engine.SSHAgenter = (*Engine)(nil)

// sshAgentFor finds the agent of a running machine that can make agent sockets.
func (e *Engine) sshAgentFor(ctx context.Context, env, name string) (incus.SSHAgentAgent, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	inst := e.instanceFor(env, name)
	if inst == nil {
		return nil, engine.NotFound("no machine named %q in environment %q", name, env)
	}
	if inst.StatusCode != iapi.Running {
		return nil, engine.Conflict("machine %q is not running", name)
	}
	a, _, err := e.o.Agents.Ensure(ctx, inst.Name)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, engine.Conflict("the guest agent of the machine can't be reached yet: %v", err)
	}
	sa, ok := a.(incus.SSHAgentAgent)
	if !ok {
		return nil, host.ErrSSHAgentUnsupported
	}
	return sa, nil
}

// SSHAgentAttach implements engine.SSHAgenter.
func (e *Engine) SSHAgentAttach(ctx context.Context, env, name string) (*mux.Session, error) {
	sa, err := e.sshAgentFor(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return sa.DialSSHAgentControl(ctx, mux.Config{})
}

// SSHAgentOpenSession implements engine.SSHAgenter.
func (e *Engine) SSHAgentOpenSession(ctx context.Context, env, name, id, user string) (string, error) {
	sa, err := e.sshAgentFor(ctx, env, name)
	if err != nil {
		return "", err
	}
	s, err := sa.PutSSHAgentSession(ctx, id, user)
	if err != nil {
		return "", err
	}
	return s.Path, nil
}

// SSHAgentCloseSession implements engine.SSHAgenter.
func (e *Engine) SSHAgentCloseSession(ctx context.Context, env, name, id string) error {
	sa, err := e.sshAgentFor(ctx, env, name)
	if err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) || errors.Is(err, host.ErrSSHAgentUnsupported) {
			return nil
		}
		return err
	}
	if err := sa.DeleteSSHAgentSession(ctx, id); err != nil && !errors.Is(err, host.ErrAgentTooOld) && !errors.Is(err, host.ErrSSHAgentUnsupported) {
		return err
	}
	return nil
}

// beginSSHAgent asks the daemon's hook for a socket for something that is about to run in a machine. It never fails what starts: a
// session that can't have a socket starts without, and the daemon says so in its log (and in the machine's ssh-agent state).
func (e *Engine) beginSSHAgent(ctx context.Context, env, name, user, idHint string) *engine.SSHAgentSession {
	hook := e.o.SSHAgent
	if hook == nil {
		return nil
	}
	s, err := hook(ctx, env, name, user, idHint)
	if err != nil {
		e.log.Warn("ssh-agent forwarding is on for the machine but its session has no agent socket", "environment", env, "machine", name, "error", err)
		return nil
	}
	return s
}

// sshAgentJobs gives the jobs of a machine's provisioners an agent socket each, when the machine forwards its agent: the session is
// named after the job (a resumed run starts the same job and finds the same session) and ends when the job is cleaned up.
type sshAgentJobs struct {
	provisioner.Agent
	e         *Engine
	env, name string
	user      string
	mu        sync.Mutex
	sess      map[string]*engine.SSHAgentSession
}

func newSSHAgentJobs(e *Engine, a provisioner.Agent, env, name, user string) provisioner.Agent {
	if e.o.SSHAgent == nil {
		return a
	}
	return &sshAgentJobs{Agent: a, e: e, env: env, name: name, user: user, sess: map[string]*engine.SSHAgentSession{}}
}

func jobSession(id string) string {
	h := sha256.Sum256([]byte("wei ssh-agent job " + id))
	return "j" + hex.EncodeToString(h[:12])
}

func (s *sshAgentJobs) StartJob(ctx context.Context, id string, spec agentapi.JobSpec) (*agentapi.Job, error) {
	if spec.Interpreter == "" { // a Windows machine has no socket yet
		user := spec.User
		if user == "" {
			user = "root"
		}
		if sess := s.e.beginSSHAgent(ctx, s.env, s.name, user, jobSession(id)); sess != nil {
			env := map[string]string{}
			for k, v := range spec.Env {
				env[k] = v
			}
			for k, v := range sess.Env {
				env[k] = v
			}
			spec.Env = env
			s.mu.Lock()
			s.sess[id] = sess
			s.mu.Unlock()
		}
	}
	return s.Agent.StartJob(ctx, id, spec)
}

func (s *sshAgentJobs) RemoveJob(ctx context.Context, id string) error {
	s.mu.Lock()
	sess := s.sess[id]
	delete(s.sess, id)
	s.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
	return s.Agent.RemoveJob(ctx, id)
}
