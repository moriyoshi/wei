package vagrantcli

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// The commands for the machines' own certificates refuse what is plainly wrong before they ask the daemon, and say so when the plugin is off.
func TestCertsCommandsRefuseWhatIsWrongAndSayWhenThePluginIsOff(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"certs", "list", "--revoked", "--live"}, "exclude each other"},
		{[]string{"certs", "grant", "web", "api", "--adopt"}, "each alone"},
		{[]string{"certs", "grant", "web", "--adopt", "--revoke"}, "each alone"},
		{[]string{"certs", "issue", "web"}, "--out"},
		{[]string{"certs", "ca", "--environment", "--inspection"}, "exclude each other"},
		{[]string{"certs", "ca", "rotate", "bogus"}, "environment"},
		{[]string{"certs", "ca", "rotate"}, "<kind>"},
	} {
		res := p.do(c.args...)
		if res.code == 0 || !strings.Contains(res.errOut+res.out, c.want) {
			t.Errorf("%v: %d %s%s", c.args, res.code, res.out, res.errOut)
		}
	}
	// The plugin is off: every one of them says so, none of them makes anything.
	for _, args := range [][]string{
		{"certs", "list"}, {"certs", "grants"}, {"certs", "grant", "web"}, {"certs", "revoke", "ab"},
		{"certs", "policy"}, {"certs", "policy", "30"}, {"certs", "issue", "web", "--out", t.TempDir() + "/x"},
		{"certs", "ca"}, {"certs", "ca", "--inspection", "--pem"}, {"certs", "ca", "rotate", "environment"},
	} {
		res := p.do(args...)
		if res.code == 0 || !strings.Contains(strings.ToLower(res.errOut+res.out), "plugin") {
			t.Errorf("%v: %d %s%s", args, res.code, res.out, res.errOut)
		}
	}
}

// The opt-out of serving cached certificates is shown, set and set back by the command, and the two flags exclude each other.
func TestCertsOutageShowsAndSetsWhatInspectedConnectionsDoWhilePluginIsDown(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	if out := p.must("certs", "outage").out; !strings.Contains(out, "still valid") || strings.Contains(out, "is refused, the names") {
		t.Fatalf("the default serves the cache: %q", out)
	}
	if out := p.must("certs", "outage", "--strict").out; !strings.Contains(out, "strict") {
		t.Fatalf("%q", out)
	}
	if out := p.must("certs", "outage").out; !strings.Contains(out, "strict") {
		t.Fatalf("it was not kept: %q", out)
	}
	if out := p.must("certs", "outage", "--serve-cached").out; !strings.Contains(out, "still valid") {
		t.Fatalf("%q", out)
	}
	if res := p.do("certs", "outage", "--strict", "--serve-cached"); res.code == 0 {
		t.Fatalf("both flags: %s%s", res.out, res.errOut)
	}
}
