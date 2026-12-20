package incusengine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/isolate/isolatetest"
	"github.com/moriyoshi/wei/internal/machine"
)

func withIsolator(f *isolatetest.Fake) rigOpt { return func(o *Options) { o.Isolator = f } }

func isolated(level api.Isolation, mut ...func(*api.MachineSpec)) func(string) api.MachineSpec {
	return func(n string) api.MachineSpec {
		return machineSpec(n, append([]func(*api.MachineSpec){func(m *api.MachineSpec) { m.Egress = &api.EgressSpec{Isolation: level} }}, mut...)...)
	}
}

// An agent with no resolver (an older one) is told its peers as lines of the hosts file; the next test has the resolver, which is told by the egress service.
func TestPeersShareOneIsolatedNetworkAndKnowEachOther(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	r.world.OldResolver(true)
	ctx := context.Background()
	mk := isolated(api.IsolationPeers)
	r.put("shop", mk("web"), mk("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))

	nets := r.inc.NetworkNames()
	br := machine.IsolatedBridgeName("shop")
	if len(nets) != 1 || nets[0] != br {
		t.Fatalf("networks %v, want only %s", nets, br)
	}
	n, _ := r.inc.GetNetwork(ctx, br)
	if !machine.IsolatedConfigCurrent(n.Config, "shop") || n.Config["ipv4.address"] != machine.IsolatedGateway("shop").String()+"/24" || n.Config["ipv4.dhcp"] != "false" || n.Config["ipv4.nat"] != "false" || n.Config["dns.mode"] != "none" || n.Config["ipv6.address"] != "none" || n.Config[machine.KeyIsolated] != "shop" || n.Config[machine.KeyManaged] != "true" {
		t.Errorf("the network: %v", n.Config)
	}
	if got := fw.Bridges(); len(got) != 1 || got[0] != br {
		t.Errorf("the host's table: %v", got)
	}
	if calls := fw.Calls(); len(calls) == 0 || calls[0] != "add "+br {
		t.Errorf("the table was not asked first: %v", calls)
	}

	addrs := map[string]string{}
	for _, name := range []string{"web", "db"} {
		inst, _ := r.inc.Instance(r.machine("shop", name).Instance)
		if inst.Devices["eth0"]["type"] != "none" {
			t.Errorf("%s: the profile's card is not hidden: %v", name, inst.Devices["eth0"])
		}
		d := inst.Devices[machine.DevIso]
		if d["type"] != "nic" || d["network"] != br || d["hwaddr"] == "" || d["name"] != "eth0" || d["ipv4.address"] != "" {
			t.Errorf("%s: the isolated card: %v", name, d)
		}
		if inst.ExpandedDevices["eth0"]["type"] != "none" {
			t.Errorf("%s: expanded: %v", name, inst.ExpandedDevices["eth0"])
		}
		var rec machine.EgressRecord
		if !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation != "peers" || rec.Bridge != br || rec.Address == "" || rec.Forced {
			t.Errorf("%s: the record: %+v", name, rec)
		}
		addrs[name] = rec.Address
		cfg := r.world.Network(inst.Name)
		if !cfg.Isolated || len(cfg.Interfaces) != 1 || cfg.Interfaces[0].MAC != d["hwaddr"] || cfg.Interfaces[0].Addresses[0] != rec.Address+"/24" {
			t.Errorf("%s: the agent was told %+v", name, cfg)
		}
	}
	if addrs["web"] == addrs["db"] || !strings.HasPrefix(addrs["web"], "10.99.") {
		t.Errorf("addresses %v", addrs)
	}
	// Each knows the other by name, once both are up (the second to come tells the first).
	for _, c := range [][2]string{{"web", "db"}, {"db", "web"}} {
		inst, _ := r.inc.Instance(r.machine("shop", c[0]).Instance)
		hosts := r.world.Network(inst.Name).Hosts
		if len(hosts) != 1 || hosts[0].Address != addrs[c[1]] || !contains(hosts[0].Names, c[1]) {
			t.Errorf("%s was told %+v of %s", c[0], hosts, c[1])
		}
	}
	// The addresses are the same the next time.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	for _, name := range []string{"web", "db"} {
		inst, _ := r.inc.Instance(r.machine("shop", name).Instance)
		var rec machine.EgressRecord
		machine.Decode(inst.Config, machine.KeyEgress, &rec)
		if rec.Address != addrs[name] {
			t.Errorf("%s moved from %s to %s", name, addrs[name], rec.Address)
		}
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestAloneHasNoCardAndNoNetwork(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("lab", isolated(api.IsolationAlone)("one"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	inst, _ := r.inc.Instance(r.machine("lab", "one").Instance)
	if inst.Devices["eth0"]["type"] != "none" {
		t.Errorf("the profile's card is not hidden: %v", inst.Devices)
	}
	for n, d := range inst.Devices {
		if d["type"] == "nic" {
			t.Errorf("a card: %s %v", n, d)
		}
	}
	if len(r.inc.NetworkNames()) != 0 || len(fw.Calls()) != 0 {
		t.Errorf("networks %v, firewall calls %v: alone needs neither", r.inc.NetworkNames(), fw.Calls())
	}
	cfg := r.world.Network(inst.Name)
	if !cfg.Isolated || len(cfg.Interfaces) != 0 || len(cfg.Hosts) != 0 {
		t.Errorf("the agent was told %+v", cfg)
	}
	m := r.machine("lab", "one")
	if m.State != api.StateRunning || m.SpecPending {
		t.Errorf("state %s, pending %v", m.State, m.SpecPending)
	}
	if m.Isolation != api.IsolationAlone || m.EgressVia != api.EgressProxy {
		t.Errorf("the machine says %q, %q: a page needs it to show the machine as isolated", m.Isolation, m.EgressVia)
	}
}

func TestDestroyLeavesNothingOfIsolation(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	mk := isolated(api.IsolationPeers)
	r.put("shop", mk("web"), mk("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Destroy(ctx, "shop", api.StoppingRequest{Parallel: true, Machines: []api.Name{"web"}}))
	if len(r.inc.NetworkNames()) != 1 || len(fw.Bridges()) != 1 {
		t.Fatalf("the network went while db still uses it: %v %v", r.inc.NetworkNames(), fw.Bridges())
	}
	r.ok(r.eng.Destroy(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if n := r.inc.NetworkNames(); len(n) != 0 {
		t.Errorf("networks left: %v", n)
	}
	if b := fw.Bridges(); len(b) != 0 {
		t.Errorf("bridges left in the host's table: %v", b)
	}
	if names := r.inc.Names(); len(names) != 0 {
		t.Errorf("instances left: %v", names)
	}
}

func TestIsolationRefusesWithoutTheHostTable(t *testing.T) {
	ctx := context.Background()
	t.Run("the program is away", func(t *testing.T) {
		fw := isolatetest.New()
		fw.SetDown(errors.New("the program that isolates networks (wei-isolate) can't be reached at /run/wei-isolate/isolate.sock"))
		r := newRig(t, withIsolator(fw))
		r.put("shop", isolated(api.IsolationPeers)("web"))
		op := r.wait(r.eng.Up(ctx, "shop", upReq()))
		if op.Status != api.OpFailed || !strings.Contains(op.Error, "wei-isolate") {
			t.Fatalf("%s %q", op.Status, op.Error)
		}
		if len(r.inc.Names()) != 0 || len(r.inc.NetworkNames()) != 0 {
			t.Errorf("something was made: %v %v", r.inc.Names(), r.inc.NetworkNames())
		}
	})
	t.Run("no program in this daemon", func(t *testing.T) {
		r := newRig(t)
		r.put("shop", isolated(api.IsolationPeers)("web"))
		op := r.wait(r.eng.Up(ctx, "shop", upReq()))
		if op.Status != api.OpFailed || !strings.Contains(op.Error, "alone") {
			t.Fatalf("%s %q", op.Status, op.Error)
		}
		// alone needs none
		r.put("lab", isolated(api.IsolationAlone)("one"))
		r.ok(r.eng.Up(ctx, "lab", upReq()))
	})
	t.Run("the table is not in force at a start", func(t *testing.T) {
		fw := isolatetest.New()
		r := newRig(t, withIsolator(fw))
		r.put("shop", isolated(api.IsolationPeers)("web"))
		r.ok(r.eng.Up(ctx, "shop", upReq()))
		r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
		fw.SetWeak(true)
		op := r.wait(r.eng.Up(ctx, "shop", upReq()))
		if op.Status != api.OpFailed || !strings.Contains(op.Error, "not isolated on the host") {
			t.Fatalf("%s %q", op.Status, op.Error)
		}
		if st := r.machine("shop", "web").State; st == api.StateRunning {
			t.Error("the machine was started")
		}
		fw.SetWeak(false)
		r.ok(r.eng.Up(ctx, "shop", upReq()))
	})
	t.Run("a network of that name that is not ours", func(t *testing.T) {
		fw := isolatetest.New()
		r := newRig(t, withIsolator(fw))
		r.inc.SeedNetwork(machine.IsolatedBridgeName("shop"), map[string]string{"ipv4.address": "192.168.50.1/24"}, false)
		r.put("shop", isolated(api.IsolationPeers)("web"))
		op := r.wait(r.eng.Up(ctx, "shop", upReq()))
		if op.Status != api.OpFailed || !strings.Contains(op.Error, "didn't create") {
			t.Fatalf("%s %q", op.Status, op.Error)
		}
		if len(fw.Calls()) != 0 {
			t.Errorf("the host's table was asked about a network that is not ours: %v", fw.Calls())
		}
	})
}

func TestTheDaemonRaisesIsolationAndSaysSo(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw), func(o *Options) { o.Config.Egress.ForceIsolation = "peers" })
	ctx := context.Background()
	r.put("shop", machineSpec("web"), isolated(api.IsolationAlone)("lab"))
	// Before it is made, the machine already says what the daemon will make of it.
	if w := r.machine("shop", "web"); w.Isolation != api.IsolationPeers || w.EgressVia != api.EgressTransparent {
		t.Errorf("not made yet: %q, %q", w.Isolation, w.EgressVia)
	}
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	var rec machine.EgressRecord
	web, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	if !machine.Decode(web.Config, machine.KeyEgress, &rec) || rec.Isolation != "peers" || !rec.Forced {
		t.Errorf("web: %+v", rec)
	}
	lab, _ := r.inc.Instance(r.machine("shop", "lab").Instance)
	rec = machine.EgressRecord{}
	if !machine.Decode(lab.Config, machine.KeyEgress, &rec) || rec.Isolation != "alone" || rec.Forced {
		t.Errorf("lab asked for more than the daemon forces: %+v", rec)
	}
	if r.machine("shop", "web").SpecPending {
		t.Error("a machine that is what the configuration makes of its spec is outdated")
	}
	if w, l := r.machine("shop", "web"), r.machine("shop", "lab"); w.Isolation != api.IsolationPeers || l.Isolation != api.IsolationAlone || l.EgressVia != api.EgressProxy {
		t.Errorf("made: web %q, lab %q %q", w.Isolation, l.Isolation, l.EgressVia)
	}
	// A private network is not compatible with it, and the message says whose doing it is.
	r.put("two", machineSpec("x", func(m *api.MachineSpec) {
		pn := api.NewPrivateNetwork("192.168.77.10")
		m.Networks = []api.NetworkSpec{{Private: &pn}}
	}))
	op := r.wait(r.eng.Up(ctx, "two", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "egress.force_isolation") || !strings.Contains(op.Error, "private_network") {
		t.Errorf("%s %q", op.Status, op.Error)
	}
}

func TestAMachineMadeBeforeForcedIsolationIsNotStartedUntilItIsIsolated(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if r.machine("shop", "web").SpecPending {
		t.Fatal("pending before the configuration changed")
	}
	r.restart(func(o *Options) { o.Isolator = fw; o.Config.Egress.ForceIsolation = "peers" })
	if !r.machine("shop", "web").SpecPending {
		t.Error("the machine does not say that it is outdated")
	}
	// Up applies the configuration and starts it isolated.
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	inst, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	if inst.Devices["eth0"]["type"] != "none" || inst.Devices[machine.DevIso]["type"] != "nic" {
		t.Errorf("devices: %v", inst.Devices)
	}
	// An isolated machine is started by anything that starts it, with the table in force; with it not, nothing starts it.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	m := r.eng.newMC("shop", "web", nil, false)
	fw.SetWeak(true)
	if err := m.state(ctx, iapi.InstanceStatePut{Action: "start"}); err == nil || !strings.Contains(err.Error(), "not isolated on the host") {
		t.Fatalf("started with the table gone: %v", err)
	}
	fw.SetWeak(false)
	if err := m.state(ctx, iapi.InstanceStatePut{Action: "start"}); err != nil {
		t.Fatalf("an isolated machine is refused: %v", err)
	}
}

func TestAMachineMadeBeforeForcedIsolationIsRefusedAStartWithoutIt(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.restart(func(o *Options) { o.Isolator = fw; o.Config.Egress.ForceIsolation = "alone" })
	m := r.eng.newMC("shop", "web", nil, false)
	if err := m.state(ctx, iapi.InstanceStatePut{Action: "start"}); err == nil || !strings.Contains(err.Error(), "egress.force_isolation") {
		t.Fatalf("a machine that is not isolated started although the configuration forces it: %v", err)
	}
}

func TestTurningIsolationOffRestoresTheProfileCardAndRemovesTheNetwork(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", isolated(api.IsolationPeers)("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	inst, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	if _, ok := inst.Devices["eth0"]; ok {
		t.Errorf("the mask stayed: %v", inst.Devices)
	}
	if _, ok := inst.Devices[machine.DevIso]; ok {
		t.Errorf("the isolated card stayed: %v", inst.Devices)
	}
	if inst.Config[machine.KeyEgress] != "" || inst.Config[machine.KeyMasks] != "" {
		t.Errorf("records stayed: %v %v", inst.Config[machine.KeyEgress], inst.Config[machine.KeyMasks])
	}
	if len(r.inc.NetworkNames()) != 0 || len(fw.Bridges()) != 0 {
		t.Errorf("the network stayed: %v %v", r.inc.NetworkNames(), fw.Bridges())
	}
	if cfg := r.world.Network(inst.Name); cfg.Isolated || len(cfg.Hosts) != 0 {
		t.Errorf("the agent still thinks it is isolated: %+v", cfg)
	}
}

func TestAnOldAgentIsNotToldWhatItDoesNotKnow(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	r.world.OldHosts(true)
	ctx := context.Background()
	r.put("shop", isolated(api.IsolationPeers)("web"))
	op := r.ok(r.eng.Up(ctx, "shop", upReq()))
	inst, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	cfg := r.world.Network(inst.Name)
	if cfg.Isolated || len(cfg.Hosts) != 0 || len(cfg.Interfaces) != 1 {
		t.Errorf("%+v", cfg)
	}
	if s := r.steps(op.ID); !strings.Contains(s, "too old") {
		t.Errorf("no word about it: %s", s)
	}
}

func TestAnIsolatedMachineIsRefusedAForeignCard(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.inc.SeedNetwork("other", map[string]string{"ipv4.address": "192.168.60.1/24"}, false)
	name := r.machine("shop", "web").Instance
	in, etag, _ := r.inc.GetInstance(ctx, name)
	put := in.Writable()
	put.Devices["extra"] = map[string]string{"type": "nic", "network": "other"}
	if err := r.inc.UpdateInstance(ctx, name, put, etag); err != nil {
		t.Fatal(err)
	}
	r.put("shop", isolated(api.IsolationAlone)("web"))
	op := r.wait(r.eng.Up(ctx, "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "extra") || !strings.Contains(op.Error, "didn't add") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
}

// The first boot of an isolated machine waits two minutes for a network, and the guest agent cannot start before that ends
// (its start is ordered after what waits). The daemon ends the wait itself, with Incus's exec, as long as the boot has not
// finished, and never touches a machine that is not isolated.
func TestTheFirstBootOfAnIsolatedMachineIsNotLeftWaitingForANetwork(t *testing.T) {
	for _, tc := range []struct {
		name  string
		level api.Isolation
		want  bool
	}{{"peers", api.IsolationPeers, true}, {"alone", api.IsolationAlone, true}, {"none", api.IsolationNone, false}} {
		t.Run(tc.name, func(t *testing.T) {
			fw := isolatetest.New()
			r := newRig(t, withIsolator(fw))
			var mu sync.Mutex
			var ran []string
			starting := true
			r.inc.SetExecHandler(func(ctx context.Context, name string, spec incus.ExecSpec, io incus.ExecIO) (int, error) {
				mu.Lock()
				defer mu.Unlock()
				cmd := strings.Join(spec.Argv, " ")
				ran = append(ran, cmd)
				switch {
				case cmd == "systemctl is-system-running":
					if starting {
						io.Stdout.Write([]byte("initializing\n")) // what systemd says while basic.target is held up
					} else {
						io.Stdout.Write([]byte("running\n"))
					}
				case strings.HasPrefix(cmd, "systemctl --no-block stop systemd-networkd-wait-online"):
					starting = false // what the stop does to the boot
				}
				return 0, nil
			})
			ctx := context.Background()
			r.put("lab", isolated(tc.level)("one"))
			r.ok(r.eng.Up(ctx, "lab", upReq()))
			mu.Lock()
			defer mu.Unlock()
			stopped := false
			for _, c := range ran {
				stopped = stopped || strings.Contains(c, "--no-block stop systemd-networkd-wait-online.service")
			}
			if stopped != tc.want {
				t.Errorf("stopped %v, want %v (%v)", stopped, tc.want, ran)
			}
		})
	}
}

// A machine whose agent has the resolver is told no hosts block (its resolver has the peers' names, from the egress service) and no DNS server: the agent's own
// resolver is the machine's, and the gateway's DNS is not used (agent-resolver.md, phase 2).
func TestPeersWithAResolverAreToldNeitherHostsNorTheGatewayAsResolver(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	mk := isolated(api.IsolationPeers)
	r.put("shop", mk("web"), mk("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	gw := machine.IsolatedGateway("shop").String()
	for _, name := range []string{"web", "db"} {
		inst, _ := r.inc.Instance(r.machine("shop", name).Instance)
		cfg := r.world.Network(inst.Name)
		if len(cfg.Interfaces) != 1 || cfg.Interfaces[0].Gateway != gw || len(cfg.DNS) != 0 || len(cfg.Hosts) != 0 || !cfg.Isolated {
			t.Errorf("%s: the agent was told %+v", name, cfg)
		}
	}
}

// The transparent way out, the default of peers: the machines' cards are sent to the host's firewall before a machine starts,
// and the agent is told the gateway as its route and, when it has no resolver of its own, as its resolver.
func TestPeersGetTheTransparentWayOutByDefault(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	r.world.OldResolver(true)
	ctx := context.Background()
	mk := isolated(api.IsolationPeers)
	r.put("shop", mk("web"), mk("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	br := machine.IsolatedBridgeName("shop")
	gw := machine.IsolatedGateway("shop").String()
	tr, ok := fw.TransparentOf(br)
	if !ok || tr.Gateway != gw || tr.Port != 3129 || tr.DNSPort != 5300 || len(tr.Cards) != 2 {
		t.Fatalf("the firewall was given %+v (%v)", tr, ok)
	}
	for _, name := range []string{"web", "db"} {
		inst, _ := r.inc.Instance(r.machine("shop", name).Instance)
		var rec machine.EgressRecord
		machine.Decode(inst.Config, machine.KeyEgress, &rec)
		if rec.Via != "transparent" || !rec.ViaDefault {
			t.Errorf("%s: %+v", name, rec)
		}
		card := isolate.Card{MAC: strings.ToLower(inst.Devices[machine.DevIso]["hwaddr"]), Address: rec.Address}
		if !slices.Contains(tr.Cards, card) {
			t.Errorf("%s: its card %+v is not in %+v", name, card, tr.Cards)
		}
		cfg := r.world.Network(inst.Name)
		if len(cfg.Interfaces) != 1 || cfg.Interfaces[0].Gateway != gw || len(cfg.DNS) != 1 || cfg.DNS[0] != gw {
			t.Errorf("%s: the agent was told %+v", name, cfg)
		}
	}
	// The way out is made in the firewall before a machine starts: the first Transparent call comes before the first start.
	calls := fw.Calls()
	i := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "transparent "+br) })
	if i < 0 {
		t.Errorf("no call: %v", calls)
	}
	// Machines that say via none have none, and nothing of it in the agent.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	none := isolated(api.IsolationPeers, func(m *api.MachineSpec) { m.Egress.Via = api.EgressNone })
	r.put("shop", none("web"), none("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if _, ok := fw.TransparentOf(br); ok {
		t.Error("the way out stayed in the firewall after no machine has it")
	}
	inst, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	if cfg := r.world.Network(inst.Name); cfg.Interfaces[0].Gateway != "" || len(cfg.DNS) != 0 {
		t.Errorf("%+v", cfg)
	}
}

func TestTransparentIsRefusedNamingTheMissingPartOfTheKernel(t *testing.T) {
	fw := isolatetest.New()
	fw.SetMissing("nft_redir (nat redirect)")
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", isolated(api.IsolationPeers)("web"))
	op := r.wait(r.eng.Up(ctx, "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "nft_redir") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	if why := r.eng.TransparentUnavailable(ctx); !strings.Contains(why, "nft_redir") {
		t.Errorf("%q", why)
	}
	// A machine that does not use the way out does not need the part.
	none := isolated(api.IsolationPeers, func(m *api.MachineSpec) { m.Egress.Via = api.EgressNone })
	r.put("shop", none("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	fw.SetMissing()
	if why := r.eng.TransparentUnavailable(ctx); why != "" {
		t.Errorf("%q", why)
	}
}

func TestAnAgentThatCannotSetTheRouteLeavesTheMachineWithNoWayOut(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	r.world.OldGateway(true)
	ctx := context.Background()
	r.put("shop", isolated(api.IsolationPeers)("web"))
	op := r.ok(r.eng.Up(ctx, "shop", upReq()))
	inst, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	cfg := r.world.Network(inst.Name)
	if cfg.Interfaces[0].Gateway != "" || len(cfg.DNS) != 0 {
		t.Errorf("an old agent was told what it does not know: %+v", cfg)
	}
	if s := r.steps(op.ID); !strings.Contains(s, "too old") || !strings.Contains(s, "no way out") {
		t.Errorf("no word about it: %s", s)
	}
	if _, err := r.eng.EgressTransparent(ctx, "shop", "web"); !errors.Is(err, host.ErrAgentTooOld) {
		t.Errorf("%v", err)
	}
}

// A network that an earlier version made has no address: it is given the gateway at the next up, and the other things Incus must
// not do with it.
func TestAnIsolatedNetworkOfTheFirstVersionIsGivenTheGateway(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	br := machine.IsolatedBridgeName("shop")
	old := map[string]string{machine.KeyManaged: "true", machine.KeyIsolated: "shop", "ipv4.address": "none", "ipv6.address": "none"}
	r.inc.SeedNetwork(br, old, true)
	r.put("shop", isolated(api.IsolationPeers)("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	n, _ := r.inc.GetNetwork(ctx, br)
	if !machine.IsolatedConfigCurrent(n.Config, "shop") {
		t.Errorf("%v", n.Config)
	}
}

// ---- filtered peers (.agents/docs/design/peers-isolation.md, P1) ----

func peersOf(level api.PeerNetwork) func(string) api.MachineSpec {
	return func(n string) api.MachineSpec {
		return machineSpec(n, func(m *api.MachineSpec) {
			m.Egress = &api.EgressSpec{Isolation: api.IsolationPeers, PeerNetwork: level}
		})
	}
}

func recordOf(t *testing.T, r *rig, env, name string) (machine.EgressRecord, iapi.InstanceFull) {
	t.Helper()
	inst, _ := r.inc.Instance(r.machine(env, name).Instance)
	var rec machine.EgressRecord
	machine.Decode(inst.Config, machine.KeyEgress, &rec)
	return rec, inst
}

func TestFilteredPeersAreTheDefaultAndTheHostHoldsTheirPorts(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	mk := isolated(api.IsolationPeers) // says nothing of peer_network
	r.put("shop", mk("web"), mk("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	br := machine.IsolatedBridgeName("shop")
	var want []isolate.Port
	for _, n := range []string{"web", "db"} {
		rec, inst := recordOf(t, r, "shop", n)
		if rec.PeerNetwork != "filtered" || rec.PeerNetworkOf() != api.PeerFiltered {
			t.Errorf("%s: record %+v", n, rec)
		}
		d := inst.Devices[machine.DevIso]
		if d["host_name"] != machine.HostPort(inst.Name) || !isolate.ValidPort(d["host_name"]) {
			t.Errorf("%s: card %v has no host-side name for the filter", n, d)
		}
		want = append(want, isolate.Port{Name: d["host_name"], MAC: d["hwaddr"], Address: rec.Address})
		if m := r.machine("shop", n); m.PeerNetwork != api.PeerFiltered {
			t.Errorf("%s: the machine says %q", n, m.PeerNetwork)
		}
	}
	got := fw.PortsOf(br)
	if len(got) != 2 {
		t.Fatalf("the host holds %v, want %v", got, want)
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("the host does not hold %v: %v", w, got)
		}
	}
	// The order that matters: the ports are sent before a machine starts, and looked at after it.
	calls := strings.Join(fw.Calls(), "\n")
	if !strings.Contains(calls, "ports "+br) || strings.Index(calls, "verifyport "+br) < strings.Index(calls, "ports "+br) {
		t.Errorf("calls:\n%s", calls)
	}
	// What the guest is told is its own card; the filter is the host's.
	// A restart keeps it, and the ports are the same.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if again := fw.PortsOf(br); len(again) != 2 {
		t.Errorf("after a restart: %v", again)
	}
}

func TestOpenPeersAreWhatTheyWereAndTheHostHoldsNoPorts(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	mk := peersOf(api.PeerOpen)
	r.put("shop", mk("web"), mk("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	for _, n := range []string{"web", "db"} {
		rec, inst := recordOf(t, r, "shop", n)
		if rec.PeerNetworkOf() != api.PeerOpen {
			t.Errorf("%s: %+v", n, rec)
		}
		if d := inst.Devices[machine.DevIso]; d["host_name"] != "" || len(d) != 4 {
			t.Errorf("%s: an open card is what it was: %v", n, d)
		}
		if m := r.machine("shop", n); m.PeerNetwork != api.PeerOpen {
			t.Errorf("%s: %q", n, m.PeerNetwork)
		}
	}
	if got := fw.PortsOf(machine.IsolatedBridgeName("shop")); len(got) != 0 {
		t.Errorf("an open network has no ports to hold: %v", got)
	}
	for _, c := range fw.Calls() {
		if strings.HasPrefix(c, "verifyport ") {
			t.Errorf("an open network has no chain to look at: %v", fw.Calls())
		}
	}
}

func TestRoutedPeersHaveAnIsolatedCardAndTheHostRoutesBetweenThem(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	mk := peersOf(api.PeerRouted)
	r.put("shop", mk("web"), mk("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	br := machine.IsolatedBridgeName("shop")
	for _, n := range []string{"web", "db"} {
		rec, inst := recordOf(t, r, "shop", n)
		if rec.PeerNetwork != "routed" || rec.PeerNetworkOf() != api.PeerRouted {
			t.Errorf("%s: record %+v", n, rec)
		}
		d := inst.Devices[machine.DevIso]
		// What filtered has, and the isolated port: Incus sets the kernel's flag from this key (and the fake refuses a key an old Incus does not know).
		if d["host_name"] != machine.HostPort(inst.Name) || d["security.port_isolation"] != "true" {
			t.Errorf("%s: card %v", n, d)
		}
		if m := r.machine("shop", n); m.PeerNetwork != api.PeerRouted {
			t.Errorf("%s: the machine says %q", n, m.PeerNetwork)
		}
		// The agent is told a /32, the on-link route to the host and the way to the network of the peers: and no more than that.
		cfg := r.world.Network(inst.Name)
		ic := cfg.Interfaces[0]
		if len(ic.Addresses) != 1 || ic.Addresses[0] != rec.Address+"/32" {
			t.Errorf("%s: addresses %v, want %s/32", n, ic.Addresses, rec.Address)
		}
		if ic.PeerRoute == nil || ic.PeerRoute.Network != machine.IsolatedSubnet("shop").String() || ic.PeerRoute.Via != machine.IsolatedGateway("shop").String() {
			t.Errorf("%s: peer route %+v", n, ic.PeerRoute)
		}
		if ic.Gateway != machine.IsolatedGateway("shop").String() {
			// transparent is the default of peers: the default route is through the same address
			t.Errorf("%s: gateway %q", n, ic.Gateway)
		}
	}
	if got := fw.PortsOf(br); len(got) != 2 {
		t.Errorf("the host holds %v", got)
	}
	if rt, ok := fw.RoutedOf(br); !ok || rt.Only || len(rt.Rules) != 0 {
		t.Errorf("routed peers of the bridge: %+v %v (every peer to every port is the default)", rt, ok)
	}
	// The order that matters: the host routes, and holds the ports, before a machine starts; the port is looked at (flag and chain) after.
	calls := strings.Join(fw.Calls(), "\n")
	if i, j := strings.Index(calls, "routed "+br), strings.Index(calls, "verifyport "+br); i < 0 || j < i {
		t.Errorf("calls:\n%s", calls)
	}
	// Filtered peers take the routing away again (a level that changes at the next up), and the machines are made again.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.put("shop", peersOf(api.PeerFiltered)("web"), peersOf(api.PeerFiltered)("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if _, ok := fw.RoutedOf(br); ok {
		t.Error("the bridge is still routed after the environment became filtered")
	}
	_, inst := recordOf(t, r, "shop", "web")
	if _, has := inst.Devices[machine.DevIso]["security.port_isolation"]; has {
		t.Errorf("a filtered card keeps the isolated port: %v", inst.Devices[machine.DevIso])
	}
	if ic := r.world.Network(inst.Name).Interfaces[0]; ic.PeerRoute != nil || !strings.HasSuffix(ic.Addresses[0], "/24") {
		t.Errorf("filtered peers are on the segment: %+v", ic)
	}
}

func TestRoutedPeersAreRefusedNamingWhatThisComputerLacks(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", peersOf(api.PeerFiltered)("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	// The host can't write the forwarding setting (the unit of the program is read-only for /proc/sys), then Incus lacks the key, then it works.
	fw.SetRoutedMissing("ipv4_forwarding_sysctl (the forwarding switch of the network's bridge: read-only file system)")
	if why := r.eng.PeerRoutedUnavailable(ctx); !strings.Contains(why, "ipv4_forwarding_sysctl") {
		t.Errorf("the reason: %q", why)
	}
	if why := r.eng.PeerFilterUnavailable(ctx); why != "" {
		t.Errorf("filtered peers need none of it: %q", why)
	}
	r.put("shop", peersOf(api.PeerRouted)("web"))
	op := r.wait(r.eng.Up(ctx, "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "peer_network") || !strings.Contains(op.Error, "ipv4_forwarding_sysctl") || !strings.Contains(op.Error, "filtered") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	if st := r.machine("shop", "web").State; st == api.StateRunning {
		t.Error("the machine started")
	}
	fw.SetRoutedMissing()
	r.inc.LackExtension(incus.ExtPortIsolation, true)
	if why := r.eng.PeerRoutedUnavailable(ctx); !strings.Contains(why, "instance_nic_bridged_port_isolation") {
		t.Errorf("the reason: %q", why)
	}
	// Filtering is not missing the extension: only routed is refused.
	if why := r.eng.PeerFilterUnavailable(ctx); why != "" {
		t.Errorf("filtered: %q", why)
	}
	op = r.wait(r.eng.Up(ctx, "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "instance_nic_bridged_port_isolation") && !strings.Contains(op.Error, "port_isolation") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	r.inc.LackExtension(incus.ExtPortIsolation, false)
	if why := r.eng.PeerRoutedUnavailable(ctx); why != "" {
		t.Errorf("%q", why)
	}
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if st := r.machine("shop", "web").State; st != api.StateRunning {
		t.Errorf("state %s", st)
	}
	// A kernel that can't filter can't route either: the reason is the filter's.
	fw.SetPortsMissing("nf_tables_netdev (the ingress hook of nftables' netdev family)")
	if why := r.eng.PeerRoutedUnavailable(ctx); !strings.Contains(why, "nf_tables_netdev") {
		t.Errorf("%q", why)
	}
}

func TestAMachineWhoseCardIsNotIsolatedIsNotStartedAsRoutedPeers(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", peersOf(api.PeerRouted)("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	name := r.machine("shop", "web").Instance
	inst, _ := r.inc.Instance(name)
	// Somebody took the setting off the card: its record says routed, and the card would let the machines talk to each other.
	devs := map[string]map[string]string{}
	for k, v := range inst.Devices {
		devs[k] = maps.Clone(v)
	}
	delete(devs[machine.DevIso], "security.port_isolation")
	if err := r.inc.UpdateInstance(ctx, name, iapi.InstancePut{Config: maps.Clone(inst.Config), Devices: devs}, ""); err != nil {
		t.Fatal(err)
	}
	r.eng.refresh(ctx, name)
	m := r.eng.newMC("shop", "web", nil, false)
	if err := m.state(ctx, iapi.InstanceStatePut{Action: "start"}); err == nil || !strings.Contains(err.Error(), "security.port_isolation") {
		t.Fatalf("a card that is not isolated was started as routed peers: %v", err)
	}
}

func TestAnOldAgentIsKeptOnTheSegmentOfRoutedPeersAndToldToUpdate(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	r.world.OldPeersRouted(true)
	ctx := context.Background()
	r.put("shop", peersOf(api.PeerRouted)("web"))
	op := r.ok(r.eng.Up(ctx, "shop", upReq()))
	rec, inst := recordOf(t, r, "shop", "web")
	ic := r.world.Network(inst.Name).Interfaces[0]
	// An agent that does not know the route is not sent what it would ignore: its network is the ordinary one and the machine can't reach its peers.
	if ic.PeerRoute != nil || len(ic.Addresses) != 1 || ic.Addresses[0] != rec.Address+"/24" {
		t.Errorf("%+v", ic)
	}
	if s := r.steps(op.ID); !strings.Contains(s, "routed peers") || !strings.Contains(s, "update") {
		t.Errorf("no word about it: %s", s)
	}
}

func TestAMachineWhosePortIsNotHeldIsStopped(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	mk := isolated(api.IsolationPeers)
	r.put("shop", mk("web"))
	fw.SetNoChain(machine.HostPort(machine.InstanceName("shop", "web")), true)
	op := r.wait(r.eng.Up(ctx, "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "peer_network") || !strings.Contains(op.Error, "not filtered on the host") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	if st := r.machine("shop", "web").State; st == api.StateRunning {
		t.Error("the machine runs although the host does not hold its port")
	}
	// Once the host holds it, the same `up` works.
	fw.SetNoChain(machine.HostPort(machine.InstanceName("shop", "web")), false)
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if st := r.machine("shop", "web").State; st != api.StateRunning {
		t.Errorf("state %s", st)
	}
}

func TestAKernelThatCannotFilterRefusesTheStartNamingThePart(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	mk := isolated(api.IsolationPeers)
	r.put("shop", mk("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	fw.SetPortsMissing("nf_tables_netdev (the ingress hook of nftables' netdev family)")
	if why := r.eng.PeerFilterUnavailable(ctx); !strings.Contains(why, "nf_tables_netdev") {
		t.Errorf("the reason: %q", why)
	}
	op := r.wait(r.eng.Up(ctx, "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "egress.peer_network") || !strings.Contains(op.Error, "nf_tables_netdev") || !strings.Contains(op.Error, "alone") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	if st := r.machine("shop", "web").State; st == api.StateRunning {
		t.Error("the machine started")
	}
	// Open peers need none of it, and say so by being asked for: changing the spec is the person's choice, never a quiet downgrade.
	r.put("shop", peersOf(api.PeerOpen)("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	// And alone never needed it.
	r.put("lab", isolated(api.IsolationAlone)("one"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
}

func TestTheMachinesOfAnEnvironmentHaveOneLevelWhileTheyRun(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", peersOf(api.PeerFiltered)("web"), peersOf(api.PeerFiltered)("db"))
	r.ok(r.eng.Up(ctx, "shop", upOnly("web")))
	// db changes to open while web runs: starting it is refused, naming the field and the machine.
	r.put("shop", peersOf(api.PeerFiltered)("web"), peersOf(api.PeerOpen)("db"))
	op := r.wait(r.eng.Up(ctx, "shop", upOnly("db")))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "/egress/peer_network") || !strings.Contains(op.Error, "web") || !strings.Contains(op.Error, "one level") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	if st := r.machine("shop", "db").State; st == api.StateRunning {
		t.Error("an open machine runs next to a filtered one")
	}
	// Both stopped, the whole environment goes to the new level together.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.put("shop", peersOf(api.PeerOpen)("web"), peersOf(api.PeerOpen)("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	for _, n := range []string{"web", "db"} {
		if rec, inst := recordOf(t, r, "shop", n); rec.PeerNetworkOf() != api.PeerOpen || inst.Devices[machine.DevIso]["host_name"] != "" {
			t.Errorf("%s: %+v %v", n, rec, inst.Devices[machine.DevIso])
		}
	}
	if got := fw.PortsOf(machine.IsolatedBridgeName("shop")); len(got) != 0 {
		t.Errorf("the host still holds ports of an open network: %v", got)
	}
}

func TestAMachineMadeBeforeThePortsWereFilteredIsMadeAgainAtItsNextUp(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", isolated(api.IsolationPeers)("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	// What an earlier version made: a card with no host-side name and a record with no level.
	name := r.machine("shop", "web").Instance
	inst, _ := r.inc.Instance(name)
	rec, _ := recordOf(t, r, "shop", "web")
	rec.PeerNetwork = ""
	devs := map[string]map[string]string{}
	for k, v := range inst.Devices {
		devs[k] = maps.Clone(v)
	}
	delete(devs[machine.DevIso], "host_name")
	cfg := maps.Clone(inst.Config)
	cfg[machine.KeyEgress] = machine.Encode(rec)
	cfg[machine.KeySpecHash] = "old"
	if err := r.inc.UpdateInstance(ctx, name, iapi.InstancePut{Config: cfg, Devices: devs}, ""); err != nil {
		t.Fatal(err)
	}
	r.eng.refresh(ctx, name)
	if !r.machine("shop", "web").SpecPending {
		t.Error("the machine does not say that it is out of date")
	}
	if m := r.machine("shop", "web"); m.PeerNetwork != api.PeerFiltered {
		t.Errorf("a record with no level reads as the default: %q", m.PeerNetwork)
	}
	// Nothing but an `up` starts it: a start that bypasses the plan finds a card with nothing for the filter to hold.
	m := r.eng.newMC("shop", "web", nil, false)
	if err := m.state(ctx, iapi.InstanceStatePut{Action: "start"}); err == nil || !strings.Contains(err.Error(), "run `up`") {
		t.Fatalf("a card with no host-side name was started: %v", err)
	}
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	rec2, inst2 := recordOf(t, r, "shop", "web")
	if rec2.PeerNetwork != "filtered" || inst2.Devices[machine.DevIso]["host_name"] != machine.HostPort(name) || r.machine("shop", "web").SpecPending {
		t.Errorf("after up: %+v %v", rec2, inst2.Devices[machine.DevIso])
	}
}

func TestADestroyedMachinesPortIsNotHeldAnyMore(t *testing.T) {
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	mk := isolated(api.IsolationPeers)
	r.put("shop", mk("web"), mk("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	br := machine.IsolatedBridgeName("shop")
	gone := machine.HostPort(r.machine("shop", "web").Instance)
	r.ok(r.eng.Destroy(ctx, "shop", api.StoppingRequest{Parallel: true, Machines: []api.Name{"web"}}))
	got := fw.PortsOf(br)
	if len(got) != 1 || got[0].Name == gone {
		t.Errorf("the host still holds the port of a destroyed machine: %v", got)
	}
	r.ok(r.eng.Destroy(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if got := fw.PortsOf(br); len(got) != 0 {
		t.Errorf("ports left: %v", got)
	}
}

func TestTheFakeIncusRefusesTwoCardsOfOneHostName(t *testing.T) {
	// Incus refuses to start an instance whose card names a host interface that exists (the other machine's): the fake does the same,
	// and refuses a name that is not an interface name.
	fw := isolatetest.New()
	r := newRig(t, withIsolator(fw))
	ctx := context.Background()
	r.put("shop", isolated(api.IsolationPeers)("web"), isolated(api.IsolationPeers)("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	web, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	db, _ := r.inc.Instance(r.machine("shop", "db").Instance)
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true, Machines: []api.Name{"db"}}))
	devs := map[string]map[string]string{}
	for k, v := range db.Devices {
		devs[k] = maps.Clone(v)
	}
	devs[machine.DevIso]["host_name"] = web.Devices[machine.DevIso]["host_name"]
	if err := r.inc.UpdateInstance(ctx, db.Name, iapi.InstancePut{Config: db.Config, Devices: devs}, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.inc.SetState(ctx, db.Name, iapi.InstanceStatePut{Action: "start"}); err == nil || !strings.Contains(err.Error(), "file exists") {
		t.Errorf("two cards with one host interface: %v", err)
	}
	devs[machine.DevIso]["host_name"] = "wp0123456789abcdef"
	if err := r.inc.UpdateInstance(ctx, db.Name, iapi.InstancePut{Config: db.Config, Devices: devs}, ""); err == nil || !strings.Contains(err.Error(), "host_name") {
		t.Errorf("a name longer than an interface's: %v", err)
	}
}

func upOnly(names ...api.Name) api.ProvisioningRequest {
	q := upReq()
	q.Machines = names
	return q
}
