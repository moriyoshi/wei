package vagrantcli

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// `wei gossip` reads the environment's repository as a person: with the plugin off it says how to turn it on; with it on and no certificate manager it
// says the certificate is pending (and that is not an error of the repository); a ref that is not there is said so.
func TestGossipCommands(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed: the plugin runs the real one")
	}
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)

	if bad := p.do("gossip"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "not enabled") {
		t.Fatalf("with the plugin off: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	p.must("plugin", "enable", "gossip", "--yes")
	deadline := time.Now().Add(30 * time.Second)
	for {
		pl, err := r.cl.Plugin(context.Background(), env, "gossip")
		if err != nil {
			t.Fatal(err)
		}
		if pl.State == api.PluginRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the plugin is %s (%s)", pl.State, pl.Reason)
		}
		time.Sleep(100 * time.Millisecond)
	}
	res := p.must("gossip")
	contains(t, "status", res.out, "gossip.", "certificate pending", "0 refs")
	// The first lines are the Git URLs the machines use: the zone's name, the default port, the two repositories.
	zone := strings.SplitN(res.out, "\n", 4)
	if len(zone) < 3 || !strings.HasPrefix(zone[0], "Git URLs, for the machines") ||
		!strings.HasPrefix(zone[1], "  fetch  https://gossip.") || !strings.HasSuffix(zone[1], ".wei.internal:8418/all.git") ||
		!strings.HasPrefix(zone[2], "  push   https://gossip.") || !strings.HasSuffix(zone[2], ".wei.internal:8418/me.git") {
		t.Errorf("the first lines are not the machines' URLs:\n%s", res.out)
	}
	// The port setting changes them (the daemon says the port: the plugin does not hold the setting).
	pl, err := r.cl.Plugin(context.Background(), env, "gossip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.cl.SetPlugin(context.Background(), env, "gossip", api.PluginSetRequest{Enabled: true, Accept: pl.Manifest.Hash, Config: map[string]string{"port": "8419"}}); err != nil {
		t.Fatal(err)
	}
	contains(t, "status after the port changed", p.must("gossip").out, ":8419/all.git", ":8419/me.git")
	res = p.must("gossip", "status")
	contains(t, "status", res.out, "certificate pending")
	if bad := p.do("gossip", "log", "web"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "no such ref") {
		t.Errorf("a ref that is not there: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	if bad := p.do("gossip", "log", "web", "refs/namespaces/x"); bad.code == 0 {
		t.Errorf("a ref outside the places: %d %s", bad.code, bad.out)
	}
	if bad := p.do("gossip", "diff", "web", "main", "--against", ":x"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "--against") {
		t.Errorf("a bad --against: %d %s %s", bad.code, bad.out, bad.errOut)
	}
}

func TestFullRef(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"main": "refs/heads/main", "refs/tags/v1": "refs/tags/v1", "feature/x": "refs/heads/feature/x"} {
		if got := fullRef(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
