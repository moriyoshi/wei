package incusengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/machine"
)

func init() {
	sshReconcileEvery = 20 * time.Millisecond
	sshBackoffMin = 10 * time.Millisecond
	sshBackoffMax = 50 * time.Millisecond
	sshRetryUnsupported = 200 * time.Millisecond
	sshApplyGap = 120 * time.Millisecond
	sshGoneAfter = 400 * time.Millisecond
	sshBusyRetry = 30 * time.Millisecond
	sshFlapWindow = 2 * time.Second
	sshFlapMax = 40
	sshFlapPause = 100 * time.Millisecond
}

const fakeHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFAKEKEYFAKEKEYFAKEKEYFAKEKEYFAKEKEYFAKEKEYFAKEK"

func runningSSH(keys ...string) agentapi.SSHState {
	return agentapi.SSHState{Available: true, Running: true, Enabled: true, Port: 22, HostKeys: keys}
}

// sshRig is a machine "web" in environment "shop" that was set up without an SSH server and is watched.
func sshRig(t *testing.T, mut ...func(*api.MachineSpec)) (*rig, string) {
	t.Helper()
	r := newRig(t)
	r.world.NoSSHServer(true)
	r.put("shop", machineSpec("web", mut...))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "web").Instance
	until(t, "the SSH watch to open", func() bool {
		return r.world.SSHWatchOpen(inst) > 0 && r.machine("shop", "web").SSH != nil && r.machine("shop", "web").SSH.Watching
	})
	return r, inst
}

func (r *rig) sshRecord(inst string) machine.SSHRecord {
	r.t.Helper()
	i, ok := r.inc.Instance(inst)
	if !ok {
		r.t.Fatal("no instance")
	}
	var rec machine.SSHRecord
	machine.Decode(i.Config, machine.KeySSH, &rec)
	return rec
}

func (r *rig) updates(inst string) int { return r.inc.CallCount("UpdateInstance " + inst) }

func TestSSHServerInstalledLaterIsFoundWithoutAProvision(t *testing.T) {
	r, inst := sshRig(t)
	ctx := context.Background()

	m := r.machine("shop", "web")
	if m.SSH.Server || m.SSH.State != api.SSHAbsent || !strings.Contains(m.SSH.Detail, "finds it by itself") {
		t.Fatalf("a machine without sshd: %+v", m.SSH)
	}
	if _, err := r.eng.GetSSHConfig(ctx, "shop", "web"); err == nil || !strings.Contains(err.Error(), "finds it by itself") {
		t.Fatalf("ssh-config without a server: %v", err)
	}
	if i, _ := r.inc.Instance(inst); i.Devices["provision-ssh"] != nil {
		t.Fatal("an SSH forward exists before a server does")
	}
	ops := len(r.ops.Running())
	sub, err := r.eng.WatchState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if ev, err := sub.Next(ctx); err != nil || ev.Kind != api.StateKindSnapshot { // what the page is first told
		t.Fatalf("the first event: %+v %v", ev.Kind, err)
	}

	r.world.NoSSHServer(false) // somebody installed and started sshd in the machine

	until(t, "the machine to say it has an SSH server", func() bool { s := r.machine("shop", "web").SSH; return s != nil && s.Server })
	m = r.machine("shop", "web")
	if m.SSH.State != api.SSHRunning || !m.SSH.Watching {
		t.Errorf("ssh: %+v", m.SSH)
	}
	cfg, err := r.eng.GetSSHConfig(ctx, "shop", "web")
	if err != nil || cfg.Port == 0 || len(cfg.HostKeys) == 0 || cfg.HostKeys[0] != "ssh-ed25519 AAAAFAKEHOSTKEY" {
		t.Fatalf("ssh-config: %+v %v", cfg, err)
	}
	i, _ := r.inc.Instance(inst)
	dev := i.Devices["provision-ssh"]
	if dev == nil || dev["type"] != "proxy" || !strings.HasSuffix(dev["listen"], ":"+itoa(cfg.Port)) || !strings.HasSuffix(dev["connect"], ":22") {
		t.Errorf("the SSH proxy device: %v", dev)
	}
	if got := len(r.ops.Running()); got != ops {
		t.Errorf("an operation ran for it")
	}
	for _, p := range m.Provisioners {
		if p.Status != api.ProvPending {
			t.Errorf("a provisioner ran: %+v", p)
		}
	}
	// the change reached the page's stream as a state of the environment
	seen := false
	for !seen {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ev, err := sub.Next(cctx)
		cancel()
		if err != nil {
			break
		}
		if ev.Kind == api.StateKindEnvironment && ev.Environment != nil {
			for _, mm := range ev.Environment.Machines {
				seen = seen || mm.Name == "web" && mm.SSH != nil && mm.SSH.Server
			}
		}
	}
	if !seen {
		t.Error("no state event told of the SSH server")
	}
}

func TestAnSSHStateTheDaemonHasAlreadyIsAppliedOnce(t *testing.T) {
	r, inst := sshRig(t)
	r.world.NoSSHServer(false)
	until(t, "the server", func() bool { return r.sshRecord(inst).Server })
	n, before := r.updates(inst), r.sshRecord(inst)

	for i := 0; i < 5; i++ {
		r.world.SetSSHServer(inst, runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY")) // the agent's refresh, the same again
	}
	time.Sleep(3 * sshApplyGap)
	if got := r.updates(inst); got != n {
		t.Errorf("the same state again changed the instance %d times", got-n)
	}
	if after := r.sshRecord(inst); !sameSSHRecord(before, after) {
		t.Errorf("record: %+v -> %+v", before, after)
	}
	// new host keys (sshd was reinstalled) are taken, and the host port stays
	r.world.SetSSHServer(inst, runningSSH(fakeHostKey))
	until(t, "the new host key", func() bool { k := r.sshRecord(inst).HostKeys; return len(k) == 1 && k[0] == fakeHostKey })
	if r.sshRecord(inst).HostPort != before.HostPort {
		t.Errorf("the host port changed: %d -> %d", before.HostPort, r.sshRecord(inst).HostPort)
	}
}

func TestAServerThatStopsIsShownGoneAfterAWhileAndTheForwardStays(t *testing.T) {
	r, inst := sshRig(t)
	ctx := context.Background()
	r.world.NoSSHServer(false)
	until(t, "the server", func() bool { return r.sshRecord(inst).Server })
	port := r.sshRecord(inst).HostPort

	// a restart of sshd (stopped, and back before the hold-down) is not a change
	n := r.updates(inst)
	r.world.SetSSHServer(inst, agentapi.SSHState{Available: true, Port: 22, HostKeys: []string{"ssh-ed25519 AAAAFAKEHOSTKEY"}})
	time.Sleep(sshGoneAfter / 3)
	r.world.SetSSHServer(inst, runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY"))
	time.Sleep(2 * sshGoneAfter)
	if got := r.updates(inst); got != n {
		t.Fatalf("a restart of sshd changed the instance %d times", got-n)
	}
	if !r.machine("shop", "web").SSH.Server {
		t.Fatal("a restart made the machine say it has no server")
	}

	// stopped for good
	r.world.SetSSHServer(inst, agentapi.SSHState{Available: true, Port: 22, HostKeys: []string{"ssh-ed25519 AAAAFAKEHOSTKEY"}})
	time.Sleep(sshGoneAfter / 4)
	if !r.sshRecord(inst).Server {
		t.Fatal("the server was said to be gone at once")
	}
	until(t, "the machine to say the server stopped", func() bool { return !r.sshRecord(inst).Server })
	m := r.machine("shop", "web")
	if m.SSH.State != api.SSHStopped || m.SSH.Server || !strings.Contains(m.SSH.Detail, "isn't running") {
		t.Errorf("ssh: %+v", m.SSH)
	}
	if _, err := r.eng.GetSSHConfig(ctx, "shop", "web"); err == nil || !strings.Contains(err.Error(), "no SSH server") {
		t.Errorf("ssh-config of a stopped server: %v", err)
	}
	// the forward and the host port stay: nothing to churn, and the port a client was given is the same when it comes back
	i, _ := r.inc.Instance(inst)
	if i.Devices["provision-ssh"] == nil {
		t.Error("the SSH proxy device was removed")
	}
	if got := r.sshRecord(inst).HostPort; got != port {
		t.Errorf("the host port changed: %d -> %d", port, got)
	}

	// removed altogether
	r.world.SetSSHServer(inst, agentapi.SSHState{Detail: "no SSH server is installed in this machine"})
	until(t, "the machine to say there is none", func() bool { s := r.machine("shop", "web").SSH; return s.State == api.SSHAbsent })

	// and back
	r.world.SetSSHServer(inst, runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY"))
	until(t, "the server again", func() bool { return r.machine("shop", "web").SSH.Server })
	if cfg, err := r.eng.GetSSHConfig(ctx, "shop", "web"); err != nil || cfg.Port != port {
		t.Errorf("ssh-config after the return: %+v %v", cfg, err)
	}
}

func TestAGuestThatFlapsDoesNotMakeTheDaemonChurnTheDevices(t *testing.T) {
	r, inst := sshRig(t)
	r.world.NoSSHServer(false)
	until(t, "the server", func() bool { return r.sshRecord(inst).Server })
	n := r.updates(inst)
	start := time.Now()
	up := runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY")
	down := agentapi.SSHState{Available: true, Port: 22}
	for i := 0; i < 30; i++ { // as fast as the guest likes
		r.world.SetSSHServer(inst, down)
		r.world.SetSSHServer(inst, up)
	}
	time.Sleep(3 * sshGoneAfter)
	if got := r.updates(inst) - n; got != 0 {
		t.Errorf("a server that came back every time changed the instance %d times", got)
	}
	// one that flaps with a key each time is applied no faster than one change per gap
	n = r.updates(inst)
	for i := 0; i < 8; i++ {
		r.world.SetSSHServer(inst, runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY"+strings.Repeat("A", i+1)))
		time.Sleep(sshApplyGap / 8)
	}
	time.Sleep(3 * sshApplyGap)
	got := r.updates(inst) - n
	limit := int(time.Since(start)/sshApplyGap) + 2
	if got < 1 || got > 4 || got > limit {
		t.Errorf("8 changes in %v of the guest made %d changes of the instance, with a gap of %v", sshApplyGap, got, sshApplyGap)
	}
	if k := r.sshRecord(inst).HostKeys; len(k) != 1 || k[0] != "ssh-ed25519 AAAAFAKEHOSTKEY"+strings.Repeat("A", 8) {
		t.Errorf("the last state was not the one that was kept: %v", k)
	}
}

func TestAGuestThatSaysTooMuchIsLeftAloneForAWhile(t *testing.T) {
	r, inst := sshRig(t)
	for i := 0; i < sshFlapMax+20; i++ {
		r.world.SetSSHServer(inst, runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY"+strings.Repeat("B", i%5+1)))
	}
	until(t, "the stream to be dropped", func() bool { return !r.machine("shop", "web").SSH.Watching })
	// and it is listened to again afterwards
	until(t, "the stream again", func() bool { return r.machine("shop", "web").SSH.Watching })
}

func TestSSHStateThatIsNotValidIsRefused(t *testing.T) {
	r, inst := sshRig(t)
	before := r.sshRecord(inst)
	n := r.updates(inst)
	bad := map[string]agentapi.SSHState{
		"a port above 65535":               {Available: true, Running: true, Port: 70000},
		"a negative port":                  {Available: true, Running: true, Port: -1},
		"a host key with a control byte":   {Available: true, Running: true, Port: 22, HostKeys: []string{"ssh-ed25519 AAAA\x01BBB"}},
		"a host key that is not base64":    {Available: true, Running: true, Port: 22, HostKeys: []string{"ssh-ed25519 not*base64"}},
		"a host key with three fields":     {Available: true, Running: true, Port: 22, HostKeys: []string{"ssh-ed25519 AAAA comment"}},
		"a host key type with a newline":   {Available: true, Running: true, Port: 22, HostKeys: []string{"ssh-ed25519\nroot AAAA"}},
		"a host key type that is a path":   {Available: true, Running: true, Port: 22, HostKeys: []string{"../../etc AAAA"}},
		"too many host keys":               {Available: true, Running: true, Port: 22, HostKeys: manyKeys(20)},
		"a server that runs and is not in": {Running: true, Port: 22},
	}
	for what, st := range bad {
		r.world.SSHWatchInject(inst, agentapi.SSHWatchEvent{SSH: st})
		until(t, "the stream with "+what+" to be dropped and opened again", func() bool { return r.world.SSHWatchOpen(inst) == 1 && r.machine("shop", "web").SSH.Watching })
		time.Sleep(2 * time.Millisecond)
		if after := r.sshRecord(inst); !sameSSHRecord(before, after) || r.updates(inst) != n {
			t.Fatalf("%s changed the record: %+v", what, after)
		}
	}
	// a line from the guest that has the right form is still taken afterwards
	r.world.SetSSHServer(inst, runningSSH(fakeHostKey))
	until(t, "a valid state to be taken", func() bool { return r.sshRecord(inst).Server })
}

func manyKeys(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, "ssh-ed25519 AAAA")
	}
	return out
}

func TestAChangeWaitsForAnOperationOnTheMachine(t *testing.T) {
	r, inst := sshRig(t)
	release, err := r.ops.Hold("shop", []string{"web"})
	if err != nil {
		t.Fatal(err)
	}
	r.world.NoSSHServer(false)
	time.Sleep(4 * sshApplyGap)
	if r.sshRecord(inst).Server {
		t.Fatal("the record was changed while an operation held the machine")
	}
	release()
	until(t, "the change after the operation", func() bool { return r.sshRecord(inst).Server })
}

// An operation (an `up` whose provisioner installs sshd) holds the machine while the agent, which said "no server" before the install, is
// still waiting to be applied. When the operation records the server it found and lets go, the older word of the agent is not a reason to
// call the server gone: it has to stay gone for the hold-down like any other. (Found on a real Incus: `cli_ssh` was told "no SSH server"
// right after `up`, and used the terminal.)
func TestAnOlderNoServerIsNotAppliedTheMomentAnOperationReleasesTheMachine(t *testing.T) {
	r, inst := sshRig(t)
	release, err := r.ops.Hold("shop", []string{"web"})
	if err != nil {
		t.Fatal(err)
	}
	// differs from the record (absent), so it is wanted; the machine is held, so it waits and retries
	r.world.SetSSHServer(inst, agentapi.SSHState{Available: true, Port: 22})
	time.Sleep(4 * sshBusyRetry)
	// the operation finds the server (what the end of a provision does) and lets go
	rec := r.sshRecord(inst)
	rec.Server, rec.Installed, rec.Detail = true, true, "SSH server running"
	if err := (&mc{e: r.eng, env: "shop", name: "web", inst: inst}).recordSSH(context.Background(), rec, false); err != nil {
		t.Fatal(err)
	}
	release()
	time.Sleep(sshGoneAfter / 2)
	if !r.sshRecord(inst).Server {
		t.Fatal("the server was said to be gone as soon as the machine was free, on what the agent said before the operation")
	}
	// the agent then says what is true, and the record never went away
	r.world.SetSSHServer(inst, runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY"))
	time.Sleep(2 * sshGoneAfter)
	if !r.sshRecord(inst).Server {
		t.Fatal("the server is gone though the agent says it runs")
	}
}

func TestAnOldAgentKeepsTheBehaviourOfProvision(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.world.OldSSHWatch(true)
	r.world.NoSSHServer(true)
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	inst := r.machine("shop", "web").Instance

	r.world.NoSSHServer(false)
	time.Sleep(6 * sshApplyGap)
	m := r.machine("shop", "web")
	if m.SSH == nil || m.SSH.Watching || m.SSH.Server || m.SSH.State != api.SSHAbsent || !strings.Contains(m.SSH.Detail, "provision") {
		t.Fatalf("a machine with an older agent: %+v", m.SSH)
	}
	if r.sshRecord(inst).Server {
		t.Fatal("an older agent's machine was found without a provision")
	}
	op := r.ok(r.eng.Provision(ctx, "shop", api.ProvisionRequest{}))
	if !strings.Contains(r.steps(op.ID), "Found an SSH server") {
		t.Errorf("steps: %s", r.steps(op.ID))
	}
	if m = r.machine("shop", "web"); !m.SSH.Server || m.SSH.State != api.SSHRunning || m.SSH.Watching {
		t.Errorf("after the provision: %+v", m.SSH)
	}
}

func TestAnAgentThatIsReplacedByANewerOneIsWatchedAfterwards(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.world.OldSSHWatch(true)
	r.world.NoSSHServer(true)
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	time.Sleep(3 * sshApplyGap)
	if r.machine("shop", "web").SSH.Watching {
		t.Fatal("watched with an old agent")
	}
	r.world.OldSSHWatch(false) // the agent was replaced
	r.world.NoSSHServer(false)
	until(t, "the machine to find its server", func() bool { s := r.machine("shop", "web").SSH; return s.Watching && s.Server })
}

func TestAVMsRecordFollowsTheServerWithoutADevice(t *testing.T) {
	r, inst := sshRig(t, func(m *api.MachineSpec) { m.Type = api.MachineVM })
	r.world.NoSSHServer(false)
	until(t, "the server", func() bool { return r.sshRecord(inst).Server })
	if i, _ := r.inc.Instance(inst); i.Devices["provision-ssh"] != nil {
		t.Error("a VM got a proxy device for SSH")
	}
	if cfg, err := r.eng.GetSSHConfig(context.Background(), "shop", "web"); err != nil || cfg.Port == 0 {
		t.Errorf("ssh-config: %+v %v", cfg, err)
	}
}

func TestAWindowsMachineSaysItHasNoSSHServerOfOursAndIsNotWatched(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	m := r.machine("shop", "win")
	time.Sleep(10 * sshReconcileEvery)
	if m.SSH == nil || m.SSH.State != api.SSHUnsupported || m.SSH.Server || m.SSH.Watching || !strings.Contains(m.SSH.Detail, "Windows") {
		t.Errorf("%+v", m.SSH)
	}
	if n := r.world.SSHWatchOpen(m.Instance); n != 0 {
		t.Errorf("%d SSH watch streams on a Windows machine", n)
	}
	if _, err := r.eng.GetSSHConfig(context.Background(), "shop", "win"); err == nil || strings.Contains(err.Error(), "provision") || strings.Contains(err.Error(), "by itself") {
		t.Errorf("ssh-config of a Windows machine tells what to use instead, not how to find a server: %v", err)
	}
}

// The change log has a line for each change of the state of a machine's SSH server (found, stopped, absent, found again), by the
// machine, and none for what the guest repeats or for a restart that is not a change. Only the state is in it, not the guest's text.
func TestTheStateOfAnSSHServerIsInTheChangeLog(t *testing.T) {
	r, inst := sshRig(t)
	lines := func() (out []string) {
		l, _ := r.cl.List(changelog.Query{Kinds: []string{api.ChangeSSHServer}, Limit: 100})
		for i := len(l.Entries) - 1; i >= 0; i-- {
			e := l.Entries[i]
			if e.Environment != "shop" || e.Subject != "web" || e.By != "machine:web" || e.ByClass != api.ByMachine || e.Outcome != api.OutcomeOK {
				t.Errorf("an entry that is not the machine's: %+v", e)
			}
			out = append(out, e.Action+"/"+e.Detail)
		}
		return out
	}
	want := func(w ...string) {
		t.Helper()
		until(t, "the change log to say "+strings.Join(w, ", "), func() bool { return strings.Join(lines(), ", ") == strings.Join(w, ", ") })
	}
	if len(lines()) != 0 {
		t.Fatalf("a machine that was set up without a server has lines: %v", lines())
	}
	r.world.NoSSHServer(false)
	want("found/running")

	// the same state again, and a restart that ends before the hold-down: nothing
	r.world.SetSSHServer(inst, runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY"))
	r.world.SetSSHServer(inst, agentapi.SSHState{Available: true, Port: 22, HostKeys: []string{"ssh-ed25519 AAAAFAKEHOSTKEY"}})
	time.Sleep(sshGoneAfter / 3)
	r.world.SetSSHServer(inst, runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY"))
	time.Sleep(sshGoneAfter / 2)
	want("found/running")

	r.world.SetSSHServer(inst, agentapi.SSHState{Available: true, Port: 22, HostKeys: []string{"ssh-ed25519 AAAAFAKEHOSTKEY"}})
	want("found/running", "stopped/stopped")
	r.world.SetSSHServer(inst, runningSSH("ssh-ed25519 AAAAFAKEHOSTKEY"))
	want("found/running", "stopped/stopped", "found_again/running")
	r.world.SetSSHServer(inst, agentapi.SSHState{Detail: "the guest's own words, which are not logged"})
	want("found/running", "stopped/stopped", "found_again/running", "absent/absent")
	for _, e := range func() []api.ChangeEntry { l, _ := r.cl.List(changelog.Query{Limit: 100}); return l.Entries }() {
		if strings.Contains(e.Detail, "own words") {
			t.Errorf("the guest's text is in the log: %+v", e)
		}
	}
}
