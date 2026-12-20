package vagrantcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/daemon"
	"github.com/moriyoshi/wei/internal/narrow"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// idEngine knows every machine as made and running, with an identity.
type idEngine struct{ narrow.Engine }

func (idEngine) GetMachine(_ context.Context, _, machine string) (api.Machine, error) {
	return api.Machine{Name: api.Name(machine), State: api.StateRunning}, nil
}
func (idEngine) MachineID(_ context.Context, env, machine string) (string, error) {
	return "id-" + env + "-" + machine, nil
}

func tailnetRig(t *testing.T) *rig {
	return startRigWith(t, func(o *daemon.Options) {
		yes := true
		o.Config.Tailscale.Enabled = &yes
		o.Config.Tailscale.AuthKeyFile = filepath.Join(t.TempDir(), "tailscale.authkey")
		o.NarrowSocket = o.SocketPath + ".narrow"
		o.NarrowEngine = idEngine{}
	})
}

func TestTailnetOffSaysSoAndRefusesToEnable(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	contains(t, "tailnet", p.must("tailnet").out, "Tailscale is off", "wei tailnet on")
	res := p.do("tailnet", "enable", "-f", "--no-wait", "web")
	if res.code != 1 || !strings.Contains(res.errOut, "turned off") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	lacks(t, "status", p.must("status").out, "Tailnet:")
}

func TestTailnetEnableAsksAndSaysPlainly(t *testing.T) {
	t.Parallel()
	r := tailnetRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")

	// No terminal, no -f: refused, nothing done.
	res := p.do("tailnet", "enable", "web")
	if res.code != 1 || !strings.Contains(res.errOut, "needs a confirmation") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	// A terminal, an answer of no: nothing done, and the person was told what it does first.
	p.tty, p.stdin = true, "n\n"
	res = p.do("tailnet", "enable", "--ssh", "--incoming-only", "--no-wait", "web")
	if res.code != 1 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "the question", res.out, "will become a device of your Tailscale network", "web-", "access rules",
		"only answers", "port 22 in place of the machine's own sshd", "sftp and scp", "port forwarding does not", "keys stay on this computer", "[y/N]")
	if m, _ := r.cl.Tailnet(context.Background()); len(m.Machines) != 0 {
		t.Fatalf("declined, but enabled: %+v", m)
	}
	// Yes.
	p.stdin = "y\n"
	res = p.do("tailnet", "enable", "--no-wait", "--follow-recreate", "web")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "enable", res.out, "the new machine joins without asking again", "Member of the tailnet")
	p.tty = false
	out := p.must("tailnet").out
	contains(t, "tailnet", out, "Tailscale is on", "web", "host program not running", "both ways", "follows re-creation")
	contains(t, "status", p.must("status").out, "Tailnet: web is a member")
	contains(t, "tailnet status web", p.must("tailnet", "status", "web").out, "device web-", "names")
	mr := p.must("tailnet", "--machine-readable").out
	contains(t, "machine readable", mr, "tailnet-configured,true", "tailnet-state,program_away")

	// Disable.
	res = p.do("tailnet", "disable", "web")
	if res.code != 1 {
		t.Fatalf("disabling without asking: %d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "disable", p.must("tailnet", "disable", "-f", "web").out, "Taken off the tailnet")
	contains(t, "disable again", p.must("tailnet", "disable", "-f", "web").out, "Not a member")
	contains(t, "tailnet", p.must("tailnet").out, "No machine is a member")
}

func TestTailnetDefaultsAreBothWaysWithNames(t *testing.T) {
	t.Parallel()
	r := tailnetRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	p.must("tailnet", "enable", "-f", "--no-wait", "web")
	ov, err := r.cl.Tailnet(context.Background())
	if err != nil || len(ov.Machines) != 1 {
		t.Fatalf("%+v %v", ov, err)
	}
	m := ov.Machines[0]
	if m.IncomingOnly || !m.DNS || m.SSH || m.FollowRecreate {
		t.Fatalf("the defaults are not both ways, names, no SSH, bound to the machine: %+v", m)
	}
	// Turning names off is a choice of its own.
	p.must("tailnet", "enable", "-f", "--no-wait", "--no-dns", "web")
	if m, _ := r.cl.MachineTailnet(context.Background(), string(ov.Machines[0].Environment), "web"); m.DNS {
		t.Fatalf("--no-dns was ignored: %+v", m)
	}
}

// With kong a word after `tailnet` that is no subcommand is a machine name for `status`.
func TestTailnetUnknownWordIsAMachineForStatus(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	if res := p.do("tailnet", "nosuchword"); res.code != 1 || !strings.Contains(res.errOut, "nosuchword") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
}

const cliSentinelKey = "tskey-auth-kSENTINELCLI-0123456789abcdefSENTINELzzzz"

// hostProgram plays the host program on the narrow socket: it asks for the machines (which makes the daemon see it), takes the
// keys that are pending and says that it kept them. It notes what it was given.
func hostProgram(t *testing.T, r *rig) (got func() []narrow.PendingKey) {
	t.Helper()
	c := narrow.NewClient(r.socket + ".narrow")
	var mu sync.Mutex
	var seen []narrow.PendingKey
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		tk := time.NewTicker(10 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				ctx := context.Background()
				if _, err := c.Listing(ctx); err != nil {
					continue
				}
				ps, _ := c.PendingKeys(ctx)
				for _, p := range ps {
					mu.Lock()
					seen = append(seen, p)
					mu.Unlock()
					_ = c.KeyStored(ctx, p.Env, p.ID, "")
				}
			}
		}
	}()
	return func() []narrow.PendingKey {
		mu.Lock()
		defer mu.Unlock()
		return append([]narrow.PendingKey(nil), seen...)
	}
}

func envOf(t *testing.T, r *rig) string {
	t.Helper()
	envs, err := r.cl.ListEnvironments(context.Background())
	if err != nil || len(envs) != 1 {
		t.Fatalf("%v %v", envs, err)
	}
	return string(envs[0].Name)
}

func TestTailnetKeyIsNeverAnArgumentAndIsNotShownBack(t *testing.T) {
	t.Parallel()
	r := tailnetRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envOf(t, r)
	got := hostProgram(t, r)

	// As an argument: refused, naming the option, and the key is not repeated.
	for _, args := range [][]string{
		{"tailnet", "key", "set", "--auth-key", cliSentinelKey},
		{"tailnet", "key", "set", "--env", env, "--auth-key", cliSentinelKey},
		{"tailnet", "key", "set", "--auth-key=" + cliSentinelKey},
	} {
		res := p.do(args...)
		if res.code == 0 || !strings.Contains(res.errOut, "--auth-key") || strings.Contains(res.out+res.errOut, "SENTINEL") {
			t.Fatalf("%v: %d %s%s", args, res.code, res.out, res.errOut)
		}
	}
	if len(got()) != 0 {
		t.Fatal("a key given as an argument was sent")
	}

	// From standard input, for an environment: kept by the program; nothing says the key back.
	p.stdin = cliSentinelKey + "\n"
	res := p.do("tailnet", "key", "set", "--env", env, "--ephemeral", "--auth-key", "-")
	if res.code != 0 || strings.Contains(res.out+res.errOut, "SENTINEL") || !strings.Contains(res.out, "kept by the host program") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	if g := got(); len(g) != 1 || g[0].Env != env || g[0].Key != cliSentinelKey || !g[0].Ephemeral {
		t.Fatalf("the program was given %+v", g)
	}
	st := p.must("tailnet", "key", "status")
	contains(t, "status", st.out, "Host-wide auth key: none", "Environment "+env+": has a key of its own", "ephemeral")
	lacks(t, "status", st.out, "SENTINEL")
	one := p.must("tailnet", "key", "status", "--env", env)
	contains(t, "status --env", one.out, "has a key of its own")

	// From a file; for the host.
	file := filepath.Join(t.TempDir(), "k")
	if err := os.WriteFile(file, []byte(cliSentinelKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res = p.do("tailnet", "key", "set", "--auth-key-file", file)
	if res.code != 0 || strings.Contains(res.out+res.errOut, "SENTINEL") || !strings.Contains(res.out, "host-wide auth key is kept") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "host status", p.must("tailnet", "key", "status").out, "Host-wide auth key: kept")

	// From a terminal, which does not echo it.
	p.tty, p.stdin = true, ""
	p.tweak = func(a *App) { a.ReadSecret = func(any) (string, error) { return cliSentinelKey + "\n", nil } }
	res = p.do("tailnet", "key", "set", "--env", env)
	if res.code != 0 || strings.Contains(res.out+res.errOut, "SENTINEL") || !strings.Contains(res.out, "Auth key (not shown)") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	p.tty, p.tweak = false, nil

	// No way to ask: refused, naming the options.
	res = p.do("tailnet", "key", "set", "--env", env)
	if res.code == 0 || !strings.Contains(res.errOut, "--auth-key-file") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	// A key of another form: refused by the daemon naming the field, not repeated.
	p.stdin = "not-a-key " + cliSentinelKey
	res = p.do("tailnet", "key", "set", "--env", env, "--auth-key", "-")
	if res.code == 0 || strings.Contains(res.out+res.errOut, "SENTINEL") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}

	// Remove.
	contains(t, "remove env", p.must("tailnet", "key", "remove", "--env", env).out, "removed", "host-wide key when they join")
	contains(t, "remove host", p.must("tailnet", "key", "remove").out, "host-wide auth key is removed")
	contains(t, "status after", p.must("tailnet", "key", "status").out, "Host-wide auth key: none", "No environment has a key of its own")
	if res = p.do("tailnet", "key", "status", "--env", "nope"); res.code == 0 {
		t.Fatalf("an environment that does not exist: %s%s", res.out, res.errOut)
	}
}

func TestTailnetKeyOffAndEphemeralNeedsAnEnvironment(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	p.stdin = cliSentinelKey
	res := p.do("tailnet", "key", "set", "--auth-key", "-")
	if res.code == 0 || !strings.Contains(res.errOut, "turned off") || strings.Contains(res.out+res.errOut, "SENTINEL") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	res = p.do("tailnet", "key", "set", "--ephemeral", "--auth-key", "-")
	if res.code == 0 || !strings.Contains(res.errOut, "--env") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
}

// A person turns the feature on and off with the command, and is asked before it goes off.
func TestTailnetOnAndOff(t *testing.T) {
	t.Parallel()
	r := startRigWith(t, func(o *daemon.Options) {
		o.Config.Tailscale.AuthKeyFile = filepath.Join(t.TempDir(), "tailscale.authkey")
		o.NarrowSocket = o.SocketPath + ".narrow"
		o.NarrowEngine = idEngine{}
	})
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	contains(t, "on", p.must("tailnet", "on").out, "Tailscale is on", "tailnet key set")
	contains(t, "status", p.must("tailnet").out, "Tailscale is on")
	res := p.do("tailnet", "off")
	if res.code != 1 || !strings.Contains(res.errOut, "needs a confirmation") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	p.tty, p.stdin = true, "n\n"
	if res = p.do("tailnet", "off"); res.code != 1 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	if ov, _ := r.cl.Tailnet(context.Background()); !ov.Configured {
		t.Fatal("declined, but off")
	}
	p.stdin = "y\n"
	contains(t, "off", p.must("tailnet", "off").out, "Tailscale is off", "keep their keys")
	if ov, _ := r.cl.Tailnet(context.Background()); ov.Configured {
		t.Fatal("still on")
	}
}

func TestTailnetEnableAllDisableAllAndTheDefault(t *testing.T) {
	t.Parallel()
	r := tailnetRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web"), machine("db")}})
	p.must("up")
	ctx := context.Background()
	// Asks first, and says what the default means.
	if res := p.do("tailnet", "enable", "--all"); res.code != 1 || !strings.Contains(res.errOut, "needs a confirmation") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	if res := p.do("tailnet", "enable", "--all", "-f", "web"); res.code == 0 {
		t.Fatal("names with --all")
	}
	out := p.must("tailnet", "enable", "--all", "-f", "--ssh", "--future").out
	contains(t, "enable --all", out, "web", "db", "Member of the tailnet", "later join with these settings")
	ov, _ := r.cl.Tailnet(ctx)
	if len(ov.Machines) != 2 || !ov.Machines[0].SSH || !ov.Machines[1].SSH || len(ov.EnvironmentDefaults) != 1 || !ov.EnvironmentDefaults[0].Settings.SSH {
		t.Fatalf("%+v", ov)
	}
	// The status says what keys there are and the default; never a key.
	st := p.must("tailnet").out
	contains(t, "status", st, "Host-wide auth key: none", "Environments with a key of their own: none", "added or made again later on the tailnet: ")
	// Only the default ends.
	contains(t, "disable --future", p.must("tailnet", "disable", "--future").out, "no longer join")
	if ov, _ = r.cl.Tailnet(ctx); len(ov.Machines) != 2 || len(ov.EnvironmentDefaults) != 0 {
		t.Fatalf("%+v", ov)
	}
	contains(t, "status", p.must("tailnet").out, "added later on the tailnet: none")
	// Everyone off.
	if res := p.do("tailnet", "disable", "--all"); res.code != 1 {
		t.Fatalf("%d", res.code)
	}
	contains(t, "disable --all", p.must("tailnet", "disable", "--all", "-f").out, "Taken off the tailnet")
	if ov, _ = r.cl.Tailnet(ctx); len(ov.Machines) != 0 {
		t.Fatalf("%+v", ov)
	}
}
