//go:build !windows

package guest

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// What the agent of the name before wei wrote in a guest is replaced by what this one writes, not added to.

func TestAKeysBlockOfTheOldNameIsReplaced(t *testing.T) {
	old := "ssh-ed25519 mine\n# BEGIN incus-provision managed keys\nssh-ed25519 old\n# END incus-provision managed keys\n"
	got := MergeKeys(old, []string{"ssh-ed25519 new"})
	if strings.Contains(got, "ssh-ed25519 old") || strings.Contains(got, "incus-provision") || !strings.Contains(got, "ssh-ed25519 mine") || !strings.Contains(got, "ssh-ed25519 new") {
		t.Fatalf("%q", got)
	}
	if got := MergeKeys(old, nil); got != "ssh-ed25519 mine\n" {
		t.Fatalf("removing: %q", got)
	}
}

func TestAHostsLineOfTheOldNameIsReplaced(t *testing.T) {
	got := UpdateHosts("127.0.0.1 localhost\n127.0.1.1 box # incus-provision\n", "web.lan")
	if strings.Contains(got, "incus-provision") || strings.Count(got, "127.0.1.1") != 1 || !strings.HasSuffix(strings.TrimSpace(got), "# wei") {
		t.Fatalf("%q", got)
	}
}

type fwFake struct{ rules map[string]bool }

func (f *fwFake) Has(n string) (bool, error)         { return f.rules[n], nil }
func (f *fwFake) Add(n string, _ api.PortRule) error { f.rules[n] = true; return nil }
func (f *fwFake) Remove(n string) error              { delete(f.rules, n); return nil }

func TestAFirewallRuleOfTheOldNameGoesWithTheNewOne(t *testing.T) {
	r := api.PortRule{Protocol: "tcp", Port: 8080}
	fw := &fwFake{rules: map[string]bool{"incus-provision-agent-tcp-8080": true, "incus-provision-agent-tcp-9": true}}
	now, problems := reconcileFirewall(fw, []api.PortRule{r}, []api.PortRule{r, {Protocol: "tcp", Port: 9}})
	if len(problems) != 0 || len(now) != 1 {
		t.Fatal(now, problems)
	}
	if len(fw.rules) != 1 || !fw.rules["wei-agent-tcp-8080"] {
		t.Fatalf("%v", fw.rules)
	}
}
