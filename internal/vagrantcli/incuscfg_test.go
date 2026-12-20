package vagrantcli

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func withConfig(name string, cfg map[string]string) vagrantfile.Machine {
	m := machine(name)
	m.IncusConfig = cfg
	return m
}

// A Vagrantfile whose incus_config has keys that are not on the list: `up` warns and makes the machine without them; `incus-config` shows
// each with its reason; allowing is asked for (and said with --yes); a decline stops the asking; a key of the daemon's own is refused.
func TestIncusConfigCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{withConfig("web", map[string]string{"user.note": "x", "raw.lxc": "lxc.cap.drop=", "security.nesting": "true"})}})
	res := p.must("up")
	contains(t, "up warns", res.out+res.errOut, "NOT applied", "raw.lxc", "security.nesting", "incus-config allow web")
	if strings.Contains(res.out+res.errOut, "user.note,") || strings.Contains(res.out+res.errOut, "applied: user.note") {
		t.Errorf("a key on the list is warned about:\n%s", res.out+res.errOut)
	}
	res = p.must("incus-config")
	contains(t, "the list", res.out, "1 applied, 0 allowed by you, 2 held back", "raw.lxc", "raw configuration", "waits for you", "hands Incus's own configuration", "security.nesting", "more privilege")
	// Allowing is asked for.
	if bad := p.do("incus-config", "allow"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "--yes") {
		t.Errorf("allowed with no one to ask: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	res = p.must("incus-config", "allow", "--key", "security.nesting", "--yes")
	contains(t, "allowed", res.out+res.errOut, "security.nesting allowed", "reload")
	res = p.must("incus-config", "list")
	contains(t, "after allowing", res.out, "2 applied, 1 allowed by you, 1 held back", "security.nesting", "allowed by you", "raw.lxc")
	res = p.must("incus-config", "decline")
	contains(t, "declined", res.out+res.errOut, "raw.lxc declined")
	contains(t, "the list", p.must("incus-config").out, "you declined")
	if res := p.must("up"); strings.Contains(res.out+res.errOut, "NOT applied") {
		t.Errorf("a declined key is warned about again:\n%s", res.out+res.errOut)
	}
	res = p.must("incus-config", "revoke", "--key", "security.nesting")
	contains(t, "revoked", res.out+res.errOut, "security.nesting taken back")
	if bad := p.do("incus-config", "revoke", "--key", "security.nesting"); bad.code != 0 {
		t.Errorf("revoking twice is a word, not an error: %d %s", bad.code, bad.errOut)
	}
	contains(t, "the allowlist", p.must("incus-config", "allowlist").out, "Applied without asking", "environment.*", "limits.cpu.priority", "raw.*", "Never on a machine that is isolated", "user.wei.*")
}

func TestAHostileVagrantfileIsRefusedNamingTheKey(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	for _, k := range []string{"user.wei.managed", "volatile.eth0.hwaddr"} {
		p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{withConfig("web", map[string]string{k: "x"})}})
		bad := p.do("up")
		if bad.code == 0 || !strings.Contains(bad.out+bad.errOut, k) || !strings.Contains(bad.out+bad.errOut, "managed by the daemon") {
			t.Errorf("%s: %d %s %s", k, bad.code, bad.out, bad.errOut)
		}
	}
}
