package vagrantcli

import (
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

type agentFake interface {
	SetAgentUpdate(env, machine string, st *api.AgentUpdate)
	SetTerminalOpen(env, machine string, open bool)
	AgentUpdates(env, machine string) []bool
}

// `agent status` says one line per machine; `agent update` asks the daemon, refuses a Windows terminal that is open unless
// --force, and says what the daemon answered.
func TestAgentStatusAndUpdate(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	f := r.d.Fake().(agentFake)

	res := p.must("agent", "status")
	contains(t, "current", res.out, "web", "current")

	at := time.Date(2026, 12, 19, 23, 40, 0, 0, time.Local)
	f.SetAgentUpdate(env, "web", &api.AgentUpdate{State: api.AgentUpdateFailed, Reason: api.AgentReasonRolledBack, Detail: "the new agent did not answer", NextTryAt: &at})
	res = p.must("agent")
	contains(t, "failed", res.out, "update failed", "the new agent did not answer", "Next try at 23:40", "agent update")

	f.SetAgentUpdate(env, "web", &api.AgentUpdate{State: api.AgentUpdateWaiting, Reason: api.AgentReasonJobs, Jobs: 2})
	contains(t, "waiting", p.must("agent", "status", "web").out, "waits for 2 job")

	f.SetAgentUpdate(env, "web", &api.AgentUpdate{State: api.AgentUpdateDisabled})
	contains(t, "disabled", p.must("agent", "status").out, "automatic updates are off")

	res = p.must("agent", "update", "web")
	contains(t, "update", res.out, "web", "being updated")
	if got := f.AgentUpdates(env, "web"); len(got) != 1 || got[0] {
		t.Fatalf("%v", got)
	}

	f.SetTerminalOpen(env, "web", true)
	res = p.do("agent", "update", "web")
	if res.code == 0 {
		t.Fatal("a terminal that is open did not stop the update")
	}
	contains(t, "refusal", res.out+res.errOut, "terminal", "--force")
	res = p.must("agent", "update", "web", "--force")
	if got := f.AgentUpdates(env, "web"); len(got) != 2 || !got[1] {
		t.Fatalf("%v", got)
	}
	_ = strings.TrimSpace
}
