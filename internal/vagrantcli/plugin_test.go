package vagrantcli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// `wei plugin` lists the plugins that ship with the daemon, shows a manifest before it turns one on, enables it on the word of the person who saw
// the manifest, calls it as that person, and turns it off keeping its data. Vagrant's own plugin commands still answer with their sentence.
func TestPluginCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)

	res := p.must("plugin")
	contains(t, "the list", res.out, "certs", "Certificate manager", "off")
	res = p.must("plugin", "status", "certs")
	contains(t, "the manifest", res.out, "no network card", "wei-plugin-certs", "endpoint status", "GET /v1/status", "reaches nothing on the network", "manifest ")
	contains(t, "the permissions", res.out, "Permissions certs requires:", "[volume:data]", "[feature:egress-inspection]", "HTTPS inspection uses it")

	// Without the word of the person, nothing is turned on.
	if bad := p.do("plugin", "enable", "certs"); bad.code == 0 {
		t.Fatalf("a plugin was turned on without asking:\n%s", bad.out)
	} else {
		contains(t, "what is asked", bad.out, "Permissions certs requires:", "accept the permissions above?")
	}
	res = p.must("plugin", "enable", "certs", "--yes")
	contains(t, "enabled", res.out, "Plugin certs is on")
	deadline := time.Now().Add(20 * time.Second)
	for {
		pl, err := r.cl.Plugin(context.Background(), env, "certs")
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
	// Its health: the daemon asked right after it started, and `status --probe` asks again.
	res = p.must("plugin", "status", "certs", "--probe")
	contains(t, "its health", res.out, "health: ok", "root", "issuer", "log", "trust", "readable: 0 anchors, 0 pins")
	res = p.must("plugin", "call", "certs", "GET", "/v1/status")
	contains(t, "the answer", res.out, "HTTP 200", `"caller":"person"`)
	if bad := p.do("plugin", "call", "certs", "GET", "/v1/status", "-H", "Wei-Caller: daemon"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "Wei-") {
		t.Errorf("a header that says who calls: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	if bad := p.do("plugin", "call", "certs", "DELETE", "/v1/status"); bad.code == 0 {
		t.Errorf("a method the manifest does not list: %d", bad.code)
	}
	res = p.must("plugin", "disable", "certs")
	contains(t, "disabled", res.out, "is off", "wei-plugin-certs")
	if bad := p.do("plugin", "install", "vagrant-vbguest"); bad.code == 0 || !strings.Contains(bad.errOut, "Vagrant plugins") {
		t.Errorf("Vagrant's plugin install: %d %q", bad.code, bad.errOut)
	}
	if bad := p.do("plugin", "update", "vagrant-vbguest"); bad.code == 0 || !strings.Contains(bad.errOut, "Vagrant plugins") {
		t.Errorf("Vagrant's plugin update: %d %q", bad.code, bad.errOut)
	}
	p.must("plugin", "disable", "certs", "--delete-data", "--yes")
}

// A Vagrantfile that lists a plugin (config.wei.plugins) proposes it: `up` says so and turns nothing on; `plugin` shows it; the person confirms
// with `plugin enable` or says no with `plugin decline`.
func TestAVagrantfileProposesAPlugin(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}, WeiPlugins: []vagrantfile.WeiPlugin{{Name: "certs"}}})
	res := p.must("up")
	contains(t, "up says what waits", res.out, "The Vagrantfile lists the plugin certs, which is off", "plugin enable certs", "plugin decline certs")
	env := envNameOf(t, p)
	if pl, _ := r.cl.Plugin(context.Background(), env, "certs"); pl.Enabled || pl.Proposal != api.PluginProposalPending {
		t.Fatalf("a Vagrantfile turned a plugin on, or did not propose it: %+v", pl)
	}
	contains(t, "the list", p.must("plugin").out, "the Vagrantfile lists it", "plugin enable certs")
	contains(t, "the status", p.must("plugin", "status", "certs").out, "the Vagrantfile lists it: `plugin enable certs`")
	res = p.must("plugin", "decline", "certs")
	contains(t, "declined", res.out, "Declined certs")
	contains(t, "the list", p.must("plugin").out, "you declined")
	if bad := p.do("plugin", "decline", "certs"); bad.code != 0 {
		t.Errorf("declining twice: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	if res := p.must("up"); strings.Contains(res.out, "which is off") {
		t.Errorf("a declined plugin is offered again:\n%s", res.out)
	}
	p.must("plugin", "enable", "certs", "--yes")
	if pl, _ := r.cl.Plugin(context.Background(), env, "certs"); !pl.Enabled || pl.Proposal != "" {
		t.Errorf("%+v", pl)
	}
	if bad := p.do("plugin", "decline", "certs"); bad.code == 0 {
		t.Errorf("declining a plugin that is on")
	}
	p.must("plugin", "disable", "certs", "--delete-data", "--yes")
}

// Gossip gets its HTTPS certificate from certs. Turning it on while certs is off says so (and what is lost without it); on a terminal it offers
// to turn certs on first, and `--with-certs` does it without the question. Each manifest is accepted as its own, and `-y` alone never turns certs on.
func TestEnablingAPluginThatNeedsAnotherOffersIt(t *testing.T) {
	t.Parallel()
	type outcome struct{ gossip, certs bool }
	setup := func(t *testing.T) (*rig, *run, string) {
		t.Helper()
		r := startRig(t)
		p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
		p.must("up")
		return r, p, envNameOf(t, p)
	}
	state := func(t *testing.T, r *rig, env string) outcome {
		t.Helper()
		var o outcome
		for name, on := range map[string]*bool{"gossip": &o.gossip, "certs": &o.certs} {
			pl, err := r.cl.Plugin(context.Background(), env, name)
			if err != nil {
				t.Fatal(err)
			}
			*on = pl.Enabled
		}
		return o
	}
	const notice = "gets its HTTPS certificate from Certificate manager (certs)"
	const without = "Gossip serves no HTTPS and shows `certificate pending`"

	t.Run("not on a terminal: the notice, and only Gossip is turned on", func(t *testing.T) {
		t.Parallel()
		r, p, env := setup(t)
		p.stdin = "y\n"
		res := p.must("plugin", "enable", "gossip")
		contains(t, "the notice", res.out, "Permissions gossip requires:", notice, without, "`vagrant plugin enable certs`", "--with-certs", "Plugin gossip is on")
		lacks(t, "no question about certs", res.out, "Turn certs on too?", "Permissions certs requires:")
		if got := state(t, r, env); got != (outcome{gossip: true}) {
			t.Errorf("after: %+v", got)
		}
	})

	t.Run("on a terminal, yes: certs' manifest is shown and accepted on its own, then Gossip", func(t *testing.T) {
		t.Parallel()
		r, p, env := setup(t)
		p.tty = true
		p.stdin = "y\ny\ny\n" // turn certs on too / accept certs / accept gossip
		res := p.must("plugin", "enable", "gossip")
		contains(t, "the offer", res.out, notice, without, "Turn certs on too? [y/N]", "Permissions certs requires:", "Turn certs on in environment "+env, "Plugin certs is on", "Plugin gossip is on")
		if i, j := strings.Index(res.out, "Plugin certs is on"), strings.Index(res.out, "Plugin gossip is on"); i < 0 || j < i {
			t.Errorf("certs is turned on before Gossip:\n%s", res.out)
		}
		if got := state(t, r, env); got != (outcome{gossip: true, certs: true}) {
			t.Errorf("after: %+v", got)
		}
	})

	t.Run("on a terminal, yes to the offer and no to certs' own manifest: certs stays off, Gossip goes on", func(t *testing.T) {
		t.Parallel()
		r, p, env := setup(t)
		p.tty = true
		p.stdin = "y\nn\ny\n"
		res := p.must("plugin", "enable", "gossip")
		contains(t, "certs stays off", res.out, "certs stays off", "Plugin gossip is on")
		if got := state(t, r, env); got != (outcome{gossip: true}) {
			t.Errorf("after: %+v", got)
		}
	})

	t.Run("on a terminal, no: only Gossip", func(t *testing.T) {
		t.Parallel()
		r, p, env := setup(t)
		p.tty = true
		p.stdin = "n\ny\n"
		res := p.must("plugin", "enable", "gossip")
		contains(t, "asked once", res.out, "Turn certs on too? [y/N]", "Plugin gossip is on")
		lacks(t, "certs", res.out, "Plugin certs is on")
		if got := state(t, r, env); got != (outcome{gossip: true}) {
			t.Errorf("after: %+v", got)
		}
	})

	t.Run("-y alone, even on a terminal, never turns certs on", func(t *testing.T) {
		t.Parallel()
		r, p, env := setup(t)
		p.tty = true
		res := p.must("plugin", "enable", "gossip", "-y")
		contains(t, "the notice", res.out, notice, without, "Plugin gossip is on")
		lacks(t, "no question", res.out, "Turn certs on too?", "Plugin certs is on")
		if got := state(t, r, env); got != (outcome{gossip: true}) {
			t.Errorf("after: %+v", got)
		}
	})

	t.Run("-y --with-certs turns both on after printing both manifests", func(t *testing.T) {
		t.Parallel()
		r, p, env := setup(t)
		res := p.must("plugin", "enable", "gossip", "-y", "--with-certs")
		contains(t, "both manifests", res.out, "Permissions gossip requires:", "Permissions certs requires:", "Plugin certs is on", "Plugin gossip is on")
		lacks(t, "no question", res.out, "[y/N]")
		if got := state(t, r, env); got != (outcome{gossip: true, certs: true}) {
			t.Errorf("after: %+v", got)
		}
	})

	t.Run("--with-certs without -y asks for each", func(t *testing.T) {
		t.Parallel()
		r, p, env := setup(t)
		p.stdin = "y\nn\n" // certs, then gossip refused
		res := p.do("plugin", "enable", "gossip", "--with-certs")
		if res.code == 0 {
			t.Errorf("Gossip was refused and the command went on:\n%s", res.out)
		}
		contains(t, "two questions", res.out, "Turn certs on in environment", "Turn gossip on in environment", "Plugin certs is on")
		if got := state(t, r, env); got != (outcome{certs: true}) {
			t.Errorf("after: %+v", got)
		}
	})

	t.Run("certs already on: no offer", func(t *testing.T) {
		t.Parallel()
		r, p, env := setup(t)
		p.must("plugin", "enable", "certs", "-y")
		p.tty = true
		res := p.must("plugin", "enable", "gossip", "-y")
		lacks(t, "no offer", res.out, notice, without, "Turn certs on too?", "--with-certs")
		if got := state(t, r, env); got != (outcome{gossip: true, certs: true}) {
			t.Errorf("after: %+v", got)
		}
	})

	t.Run("a plugin that needs nothing: no offer", func(t *testing.T) {
		t.Parallel()
		r, p, env := setup(t)
		p.tty = true
		p.stdin = "y\n"
		res := p.must("plugin", "enable", "certs")
		lacks(t, "no offer", res.out, "gets its HTTPS certificate", "Turn certs on too?", "--with-certs")
		if got := state(t, r, env); got != (outcome{certs: true}) {
			t.Errorf("after: %+v", got)
		}
	})

	t.Run("machine-readable: a plugin-offer line, no prose", func(t *testing.T) {
		t.Parallel()
		_, p, _ := setup(t)
		res := p.must("plugin", "enable", "gossip", "-y", "--machine-readable")
		if !strings.Contains(res.out, ",plugin-offer,certs,off,vagrant plugin enable certs") {
			t.Errorf("no plugin-offer line:\n%s", res.out)
		}
		lacks(t, "no prose", res.out, "gets its HTTPS certificate")
	})
}

// `up --enable-plugin NAME` turns a built-in plugin on before the machines start, after the same words as `plugin enable`. The manifest is shown
// and accepted before anything is made: a no, or a name that is not a built-in, leaves nothing behind. What a plugin needs is offered, never
// turned on by itself.
func TestUpEnablesPlugins(t *testing.T) {
	t.Parallel()
	newRig := func(t *testing.T) (*rig, *run, string) {
		t.Helper()
		r := startRig(t)
		p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
		return r, p, ""
	}
	// plug says whether a plugin is on in the environment; an environment that is not there has none.
	plug := func(t *testing.T, r *rig, p *run, name string) bool {
		t.Helper()
		env := envNameOf(t, p)
		pl, err := r.cl.Plugin(context.Background(), env, name)
		return err == nil && pl.Enabled
	}
	made := func(t *testing.T, r *rig, p *run) bool {
		t.Helper()
		_, err := r.cl.GetMachine(context.Background(), envNameOf(t, p), "web")
		return err == nil
	}

	t.Run("asks first, then turns it on before the machine starts", func(t *testing.T) {
		t.Parallel()
		r, p, _ := newRig(t)
		p.stdin = "y\n"
		res := p.must("up", "--enable-plugin", "certs")
		contains(t, "the words", res.out, "Permissions certs requires:", "accept the permissions above?", "Plugin certs is on", "Bringing machine 'web' up")
		if !plug(t, r, p, "certs") {
			t.Fatalf("certs is not on:\n%s", res.out)
		}
		pl, err := r.cl.Plugin(context.Background(), envNameOf(t, p), "certs")
		if err != nil || !strings.HasPrefix(pl.AcceptedHash, pl.Manifest.Hash) || pl.AcceptedHash == "" {
			t.Errorf("what was accepted is not the manifest that was shown: %+v %v", pl, err)
		}
	})

	t.Run("a no makes nothing", func(t *testing.T) {
		t.Parallel()
		r, p, _ := newRig(t)
		p.stdin = "n\n"
		bad := p.do("up", "--enable-plugin", "certs")
		if bad.code == 0 {
			t.Fatalf("up went on after a no:\n%s", bad.out)
		}
		contains(t, "the refusal", bad.out+bad.errOut, "Permissions certs requires:", "certs is not turned on, so nothing was made")
		if made(t, r, p) || plug(t, r, p, "certs") {
			t.Errorf("something was made after a no")
		}
	})

	t.Run("no terminal and no -y is a no too", func(t *testing.T) {
		t.Parallel()
		r, p, _ := newRig(t)
		if bad := p.do("up", "--enable-plugin", "certs"); bad.code == 0 || made(t, r, p) {
			t.Fatalf("up went on without an answer: %d\n%s", bad.code, bad.out)
		}
	})

	t.Run("-y accepts what it printed", func(t *testing.T) {
		t.Parallel()
		r, p, _ := newRig(t)
		res := p.must("up", "--enable-plugin", "certs", "-y")
		contains(t, "the words", res.out, "Plugin certs is on")
		if !plug(t, r, p, "certs") {
			t.Fatalf("certs is not on")
		}
		// Again: it is on already, and said so, not asked again.
		res = p.must("up", "--enable-plugin", "certs", "-y")
		contains(t, "on already", res.out, "Plugin certs is on in environment", "already", "leaves it as it is")
	})

	t.Run("a name that is not a built-in is refused naming the flag, before anything is made", func(t *testing.T) {
		t.Parallel()
		r, p, _ := newRig(t)
		bad := p.do("up", "--enable-plugin", "nonesuch", "-y")
		if bad.code == 0 || made(t, r, p) {
			t.Fatalf("up went on with an unknown plugin: %d %s", bad.code, bad.out)
		}
		contains(t, "names the flag", bad.out+bad.errOut, "--enable-plugin nonesuch", "no plugin of that name ships with this daemon", "plugin enable nonesuch --machines")
		bad = p.do("up", "--enable-plugin", "certs", "--enable-plugin", "certs", "-y")
		if bad.code == 0 || made(t, r, p) {
			t.Fatalf("up went on with a plugin listed twice: %d", bad.code)
		}
		contains(t, "twice", bad.out+bad.errOut, "--enable-plugin certs", "listed twice")
	})

	t.Run("gossip needs certs: offered, never turned on by itself", func(t *testing.T) {
		t.Parallel()
		r, p, _ := newRig(t)
		res := p.must("up", "--enable-plugin", "gossip", "-y")
		contains(t, "the offer", res.out, "gets its HTTPS certificate from Certificate manager (certs)", "Add --enable-plugin certs", "Plugin gossip is on")
		if !plug(t, r, p, "gossip") || plug(t, r, p, "certs") {
			t.Errorf("gossip %v, certs %v", plug(t, r, p, "gossip"), plug(t, r, p, "certs"))
		}
	})

	t.Run("gossip and certs together: certs first, each with its own manifest", func(t *testing.T) {
		t.Parallel()
		r, p, _ := newRig(t)
		p.stdin = "y\ny\n"
		res := p.must("up", "--enable-plugin", "gossip", "--enable-plugin", "certs")
		if strings.Index(res.out, "Permissions certs requires:") > strings.Index(res.out, "Permissions gossip requires:") {
			t.Errorf("certs is shown after the plugin that needs it:\n%s", res.out)
		}
		contains(t, "both", res.out, "Permissions gossip requires:", "Permissions certs requires:", "Plugin certs is on", "Plugin gossip is on")
		lacks(t, "no offer: certs is chosen", res.out, "Add --enable-plugin certs")
		if strings.Index(res.out, "Plugin certs is on") > strings.Index(res.out, "Plugin gossip is on") {
			t.Errorf("certs is turned on after the plugin that needs it:\n%s", res.out)
		}
		if !plug(t, r, p, "gossip") || !plug(t, r, p, "certs") {
			t.Errorf("not both on")
		}
	})
}
