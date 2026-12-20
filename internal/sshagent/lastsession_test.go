package sshagent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// A machine that forwards, with a session that has no command-line agent (a web terminal, a provisioner) and a daemon with no agent
// of its own, gets no socket: that used to be silent, and the machine now says why.
func TestBeginWithoutSourceSaysWhy(t *testing.T) {
	r := newRig(t, Config{})
	r.svc.global = nil
	r.policy(provapi.SSHAgentPolicy{Confirm: "never"})
	if got := r.svc.Machine("e", "m"); got.LastSession != nil {
		t.Fatalf("last_session before any session: %+v", got.LastSession)
	}
	if s, err := r.svc.Begin(t.Context(), "e", "m", r.user, ""); s != nil || err != nil {
		t.Fatalf("Begin = %v, %v", s, err)
	}
	ls := r.svc.Machine("e", "m").LastSession
	if ls == nil || ls.Socket || ls.Why != provapi.SSHAgentWhyNoAgent || !strings.Contains(ls.Message, "ssh_agent.socket") || ls.At.IsZero() {
		t.Fatalf("last_session = %+v: a session without a source must say why it has no socket", ls)
	}

	// The same for the two machines that pin their source.
	for _, c := range []struct{ source, why string }{
		{provapi.SSHAgentSourceCLI, provapi.SSHAgentWhyNoLease},
		{provapi.SSHAgentSourceDaemon, provapi.SSHAgentWhyNoDaemonAgent},
	} {
		r.policy(provapi.SSHAgentPolicy{Confirm: "never", Source: c.source})
		if got := r.svc.Machine("e", "m"); got.LastSession != nil {
			t.Errorf("source %s: a change of the policy keeps the old session's note: %+v", c.source, got.LastSession)
		}
		if s, err := r.svc.Begin(t.Context(), "e", "m", r.user, ""); s != nil || err != nil {
			t.Fatalf("source %s: Begin = %v, %v", c.source, s, err)
		}
		if ls := r.svc.Machine("e", "m").LastSession; ls == nil || ls.Socket || ls.Why != c.why || ls.Message == "" {
			t.Errorf("source %s: last_session = %+v, want %s", c.source, ls, c.why)
		}
	}
}

func TestBeginWithAgentRecordsASocket(t *testing.T) {
	r := newRig(t, Config{})
	r.policy(provapi.SSHAgentPolicy{Confirm: "never"})
	r.begin(t.Context())
	ls := r.svc.Machine("e", "m").LastSession
	if ls == nil || !ls.Socket || ls.Why != "" || ls.Message != "" {
		t.Fatalf("last_session = %+v", ls)
	}
}

type failingHost struct{ err error }

func (h failingHost) Attach(context.Context, string, string) (*mux.Session, error) { return nil, h.err }
func (h failingHost) OpenSession(context.Context, string, string, string, string) (string, error) {
	return "", h.err
}
func (h failingHost) CloseSession(context.Context, string, string, string) error { return nil }

func TestBeginThatFailsInTheMachineSaysWhy(t *testing.T) {
	r := newRig(t, Config{})
	r.svc.o.Host = failingHost{errors.New("the machine's agent is too old\nfor this")}
	r.policy(provapi.SSHAgentPolicy{Confirm: "never"})
	if s, err := r.svc.Begin(t.Context(), "e", "m", r.user, ""); s != nil || err == nil {
		t.Fatalf("Begin = %v, %v", s, err)
	}
	ls := r.svc.Machine("e", "m").LastSession
	if ls == nil || ls.Socket || ls.Why != provapi.SSHAgentWhyMachineFailed || ls.Message != "the machine's agent is too old for this" {
		t.Fatalf("last_session = %+v", ls)
	}
}

// The daemon's agent is configured and the session gets its socket, but the agent does not answer: the machine says that, in the words of
// the failure, and clears it when the agent answers again.
func TestDaemonAgentThatFailsIsReported(t *testing.T) {
	r := newRig(t, Config{})
	good := r.svc.global
	r.svc.global = SocketUpstream{Path: filepath.Join(t.TempDir(), "gone.sock")}
	r.policy(provapi.SSHAgentPolicy{Confirm: "never"})
	s := r.begin(t.Context())
	ls := r.svc.Machine("e", "m").LastSession
	if ls == nil || !ls.Socket || ls.Why != provapi.SSHAgentWhyAgentDown || ls.Message == "" {
		t.Fatalf("last_session = %+v: the probe found the agent down", ls)
	}
	if got := r.svc.Machine("e", "m").Global; got != "down" {
		t.Errorf("global = %q", got)
	}
	// A program that lists the keys finds out too; the failure is the program's own error.
	keys, _ := dialAgent(t, s.Env["SSH_AUTH_SOCK"]).List()
	if len(keys) != 0 {
		t.Fatalf("keys = %d from a missing agent", len(keys))
	}
	r.svc.mu.Lock()
	r.svc.global, r.svc.probeDone = good, false
	r.svc.mu.Unlock()
	if ls := r.svc.Machine("e", "m").LastSession; ls == nil || ls.Why != provapi.SSHAgentWhyAgentDown || !strings.Contains(ls.Message, "gone.sock") {
		t.Errorf("last_session = %+v: what the connection saw should be kept until a list succeeds", ls)
	}
	keys, _ = dialAgent(t, s.Env["SSH_AUTH_SOCK"]).List()
	if len(keys) == 0 {
		t.Fatal("the agent is back and lists no keys")
	}
	if ls := r.svc.Machine("e", "m").LastSession; ls == nil || ls.Why != "" {
		t.Errorf("last_session = %+v after the agent answered", ls)
	}
}
