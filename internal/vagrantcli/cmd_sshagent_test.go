package vagrantcli

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

// `wei ssh-agent status` says why a machine that forwards has no agent in its web terminals.
func TestSSHAgentSessionWords(t *testing.T) {
	t.Parallel()
	m := api.SSHAgentMachine{Enabled: true, Global: "absent", Policy: api.SSHAgentPolicy{Enabled: true, Source: api.SSHAgentSourceAny}}
	if w := sshAgentSessionWords(m); !strings.Contains(w, "web terminals and provisioners get none") || !strings.Contains(w, "ssh_agent.socket") {
		t.Errorf("no session yet, no daemon agent: %q", w)
	}
	if got := sshAgentLastSessionRecord(m); got != "none" {
		t.Errorf("record = %q", got)
	}
	m.Policy.Source = api.SSHAgentSourceCLI
	if w := sshAgentSessionWords(m); w != "" {
		t.Errorf("source cli with no session yet: %q", w)
	}
	m.LastSession = &api.SSHAgentLastSession{Why: api.SSHAgentWhyNoAgent, Message: "this session carries no command-line agent"}
	if w := sshAgentSessionWords(m); w != "the last session got no socket: this session carries no command-line agent" {
		t.Errorf("no socket: %q", w)
	}
	if got := sshAgentLastSessionRecord(m); got != "no-socket:no_agent" {
		t.Errorf("record = %q", got)
	}
	m.LastSession = &api.SSHAgentLastSession{Socket: true, Why: api.SSHAgentWhyAgentDown, Message: "no such file"}
	if w := sshAgentSessionWords(m); !strings.Contains(w, "does not answer: no such file") {
		t.Errorf("agent down: %q", w)
	}
	if got := sshAgentLastSessionRecord(m); got != "socket:agent_down" {
		t.Errorf("record = %q", got)
	}
	m.LastSession = &api.SSHAgentLastSession{Socket: true}
	if w := sshAgentSessionWords(m); w != "" {
		t.Errorf("all well: %q", w)
	}
}
