package incusengine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

func upReq() api.ProvisioningRequest {
	return api.ProvisioningRequest{Provision: api.ProvisionAuto, Parallel: true}
}

func TestPortConflictsFailClearlyOrAutoCorrect(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	mk := func(auto bool) api.MachineSpec {
		return machineSpec("web", func(m *api.MachineSpec) {
			fp := api.NewForwardedPort(80, 18090)
			fp.AutoCorrect = auto
			m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
		})
	}
	r.setBusy("127.0.0.1", 18090, true)
	r.put("shop", mk(false))
	op := r.wait(r.eng.Up(ctx, "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "18090") || !strings.Contains(op.Error, "auto_correct") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	if names := r.inc.Names(); len(names) != 0 {
		t.Errorf("an instance was created for a plan that can't work: %v", names)
	}

	r.put("shop", mk(true))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	m := r.machine("shop", "web")
	if len(m.Ports) != 1 || m.Ports[0].Host != 18091 || m.Ports[0].RequestedHost != 18090 || !m.Ports[0].Corrected {
		t.Fatalf("%+v", m.Ports)
	}
	// The correction is on the instance, so a new daemon reports the same.
	r.restart()
	if m := r.machine("shop", "web"); len(m.Ports) != 1 || m.Ports[0].Host != 18091 || !m.Ports[0].Corrected {
		t.Errorf("after a restart: %+v", m.Ports)
	}
	// After a halt the original port is free again, but the corrected one is
	// kept while it is.
	r.setBusy("127.0.0.1", 18090, false)
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if m := r.machine("shop", "web"); m.Ports[0].Host != 18091 {
		t.Errorf("the corrected port moved: %+v", m.Ports)
	}
}

func TestReservedPortsCannotBeForwarded(t *testing.T) {
	r := newRig(t)
	r.inc.SetListenAddresses("127.0.0.1:9443")
	r.eng.refreshServer(context.Background()) // learn Incus's own listeners
	for _, port := range []int{8443, 17000} {
		spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1, GID: 1}, Machines: []api.MachineSpec{
			machineSpec("web", func(m *api.MachineSpec) {
				fp := api.NewForwardedPort(80, port)
				m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
			})}}
		_, err := r.eng.PutEnvironment(context.Background(), "shop", spec)
		if port == 17000 && (err == nil || !strings.Contains(err.Error(), "17000")) {
			t.Errorf("port %d: %v", port, err)
		}
	}
	// A port Incus itself listens on is only known at `up`.
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		fp := api.NewForwardedPort(80, 9443)
		m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
	}))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "9443") {
		t.Errorf("%s %q", op.Status, op.Error)
	}
}

func TestTwoMachinesNeverChooseTheSamePort(t *testing.T) {
	r := newRig(t)
	mk := func(n string) api.MachineSpec {
		return machineSpec(n, func(m *api.MachineSpec) {
			fp := api.NewForwardedPort(80, 18100)
			fp.AutoCorrect = true
			m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
		})
	}
	r.put("shop", mk("a"), mk("b"), mk("c"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	seen := map[int]bool{}
	for _, n := range []string{"a", "b", "c"} {
		p := r.machine("shop", n).Ports
		if len(p) != 1 || seen[p[0].Host] {
			t.Fatalf("%s: %+v (taken %v)", n, p, seen)
		}
		seen[p[0].Host] = true
	}
}

func TestPrivateNetworksAreSharedAndRemovedWhenUnused(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	mk := func(n, ip string) api.MachineSpec {
		return machineSpec(n, func(m *api.MachineSpec) {
			pn := api.NewPrivateNetwork(ip)
			m.Networks = []api.NetworkSpec{{Private: &pn}}
		})
	}
	r.put("one", mk("a", "192.168.88.10"))
	r.put("two", mk("b", "192.168.88.11"))
	r.ok(r.eng.Up(ctx, "one", upReq()))
	r.ok(r.eng.Up(ctx, "two", upReq()))
	nets := r.inc.NetworkNames()
	if len(nets) != 1 || len(nets[0]) > 15 || !strings.HasPrefix(nets[0], "prv") {
		t.Fatalf("networks: %v", nets)
	}
	// The address is both set by the agent and reserved in Incus.
	inst, _ := r.inc.Instance(r.machine("one", "a").Instance)
	nic := inst.Devices["provision-net-0"]
	if nic["ipv4.address"] != "192.168.88.10" || nic["hwaddr"] == "" || nic["network"] != nets[0] {
		t.Errorf("nic: %v", nic)
	}
	cfg := r.world.Network(inst.Name)
	if len(cfg.Interfaces) != 1 || cfg.Interfaces[0].MAC != nic["hwaddr"] || cfg.Interfaces[0].Addresses[0] != "192.168.88.10/24" {
		t.Errorf("agent network: %+v", cfg)
	}

	r.ok(r.eng.Destroy(ctx, "one", api.StoppingRequest{Parallel: true}))
	if len(r.inc.NetworkNames()) != 1 {
		t.Fatal("the bridge was removed while another environment uses it")
	}
	r.ok(r.eng.Destroy(ctx, "two", api.StoppingRequest{Parallel: true}))
	if n := r.inc.NetworkNames(); len(n) != 0 {
		t.Errorf("unused bridge left: %v", n)
	}
}

func TestPrivateNetworkRefusals(t *testing.T) {
	ctx := context.Background()
	mk := func(n, ip string) api.MachineSpec {
		return machineSpec(n, func(m *api.MachineSpec) {
			pn := api.NewPrivateNetwork(ip)
			m.Networks = []api.NetworkSpec{{Private: &pn}}
		})
	}
	t.Run("duplicate address", func(t *testing.T) {
		r := newRig(t)
		r.put("one", mk("a", "192.168.89.10"))
		r.put("two", mk("b", "192.168.89.10"))
		r.ok(r.eng.Up(ctx, "one", upReq()))
		op := r.wait(r.eng.Up(ctx, "two", upReq()))
		if op.Status != api.OpFailed || !strings.Contains(op.Error, "already used") {
			t.Errorf("%s %q", op.Status, op.Error)
		}
	})
	t.Run("host route overlap", func(t *testing.T) {
		r := newRig(t, func(o *Options) {
			o.HostRoutes = func() ([]machine.HostRoute, error) {
				return []machine.HostRoute{{Dest: netipPrefix("192.168.90.0/24"), Link: "eth9"}}, nil
			}
		})
		r.put("one", mk("a", "192.168.90.10"))
		op := r.wait(r.eng.Up(ctx, "one", upReq()))
		if op.Status != api.OpFailed || !strings.Contains(op.Error, "overlaps") || !strings.Contains(op.Error, "eth9") {
			t.Errorf("%s %q", op.Status, op.Error)
		}
		if len(r.inc.NetworkNames()) != 0 || len(r.inc.Names()) != 0 {
			t.Error("something was created for a refused network")
		}
	})
	t.Run("foreign incus network", func(t *testing.T) {
		r := newRig(t)
		r.inc.SeedNetwork("mybr", map[string]string{"ipv4.address": "192.168.91.1/24"}, false)
		r.put("one", mk("a", "192.168.91.10"))
		op := r.wait(r.eng.Up(ctx, "one", upReq()))
		if op.Status != api.OpFailed || !strings.Contains(op.Error, "mybr") {
			t.Errorf("%s %q", op.Status, op.Error)
		}
	})
}

func TestHaltForcesWhenTheGuestIgnoresShutdown(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	m := r.machine("shop", "web")
	r.inc.IgnoreCleanStop(m.Instance, true)
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if m := r.machine("shop", "web"); m.State != api.StatePoweroff {
		t.Errorf("%s", m.State)
	}
	// And up again from stopped.
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if m := r.machine("shop", "web"); m.State != api.StateRunning {
		t.Errorf("%s", m.State)
	}
}

func TestMachinesVanishingBehindOurBack(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	name := r.machine("shop", "web").Instance

	s, _ := r.eng.WatchState(ctx)
	defer s.Close()
	if first, err := s.Next(ctx); err != nil || first.Kind != api.StateKindSnapshot {
		t.Fatalf("%+v %v", first, err)
	}
	r.inc.Kill(name) // stopped by someone else
	until(t, "the stop to be seen", func() bool { return r.machine("shop", "web").State == api.StatePoweroff })
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if r.machine("shop", "web").State != api.StateRunning {
		t.Fatal("not restarted")
	}
	r.inc.Remove(name) // deleted by someone else
	until(t, "the deletion to be seen", func() bool { return r.machine("shop", "web").State == api.StateNotCreated })
	for _, id := range []string{"1"} {
		_ = id
	}
	if m := r.machine("shop", "web"); m.Instance != "" || len(m.Ports) != 0 {
		t.Errorf("%+v", m)
	}
	// The change was announced to watchers.
	deadline := time.After(5 * time.Second)
	for seen := false; !seen; {
		nctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ev, err := s.Next(nctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		seen = ev.Kind == api.StateKindEnvironment && ev.Environment.Machines[0].State == api.StateNotCreated
		select {
		case <-deadline:
			t.Fatal("no event")
		default:
		}
	}
	r.ok(r.eng.Up(ctx, "shop", upReq())) // recreated
	if r.machine("shop", "web").State != api.StateRunning {
		t.Fatal("not recreated")
	}
}

func TestInstancesThatAreNotOursAreNeverTouched(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	// Someone else's instance with the very name we would pick.
	r.put("shop", machineSpec("web"))
	want := machine.InstanceName("shop", "web")
	r.inc.Seed(iapi.Instance{Name: want, Type: "container", StatusCode: iapi.Running, Status: "Running",
		Config: map[string]string{"user.mine": "yes"}})
	r.inc.Seed(iapi.Instance{Name: "bystander", Type: "container", StatusCode: iapi.Running, Status: "Running",
		Config: map[string]string{machine.KeyManaged: "true", machine.KeyEnv: "shop", machine.KeyMachine: "web"}})
	op := r.wait(r.eng.Up(ctx, "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "wasn't created by wei") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	for _, n := range []string{want, "bystander"} {
		inst, ok := r.inc.Instance(n)
		if !ok || inst.StatusCode != iapi.Running {
			t.Errorf("%s was changed: %+v", n, inst.Instance)
		}
	}
	// Neither shows up as a machine.
	if m := r.machine("shop", "web"); m.State != api.StateNotCreated {
		t.Errorf("%+v", m)
	}
	for _, f := range []func() (api.Operation, error){
		func() (api.Operation, error) { return r.eng.Destroy(ctx, "shop", api.StoppingRequest{}) },
		func() (api.Operation, error) { return r.eng.Halt(ctx, "shop", api.StoppingRequest{}) },
	} {
		op := r.wait(f())
		_ = op
	}
	if _, ok := r.inc.Instance("bystander"); !ok {
		t.Error("a lookalike instance was deleted")
	}
	if inst, ok := r.inc.Instance(want); !ok || inst.Config["user.mine"] != "yes" {
		t.Error("the foreign instance was altered")
	}
}

func TestSuspendResumeAndDestroy(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Suspend(ctx, "shop", api.SelectionRequest{}))
	if m := r.machine("shop", "web"); m.State != api.StateSaved {
		t.Fatalf("%s", m.State)
	}
	r.ok(r.eng.Resume(ctx, "shop", api.SelectionRequest{}))
	if m := r.machine("shop", "web"); m.State != api.StateRunning {
		t.Fatalf("%s", m.State)
	}
	inst := r.machine("shop", "web").Instance
	r.ok(r.eng.Destroy(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if _, ok := r.inc.Instance(inst); ok {
		t.Error("instance left")
	}
	if m := r.machine("shop", "web"); m.State != api.StateNotCreated {
		t.Errorf("%s", m.State)
	}
	// Destroying what doesn't exist is fine.
	r.ok(r.eng.Destroy(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if err := r.eng.DeleteEnvironment(ctx, "shop"); err != nil {
		t.Error(err)
	}
}

func TestSnapshots(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.SaveSnapshot(ctx, "shop", "web", "s1", api.SnapshotSaveRequest{}))
	if _, err := r.eng.SaveSnapshot(ctx, "shop", "web", "s1", api.SnapshotSaveRequest{}); err == nil {
		t.Error("overwrote a snapshot without force")
	}
	r.ok(r.eng.SaveSnapshot(ctx, "shop", "web", "s1", api.SnapshotSaveRequest{Force: true}))
	list, err := r.eng.ListSnapshots(ctx, "shop", "web")
	if err != nil || len(list) != 1 || list[0].Name != "s1" {
		t.Fatalf("%v %v", list, err)
	}
	req := api.NewSnapshotRestoreRequest()
	r.ok(r.eng.RestoreSnapshot(ctx, "shop", "web", "s1", req))
	if m := r.machine("shop", "web"); m.State != api.StateRunning {
		t.Errorf("after restore with start: %s", m.State)
	}
	req.Start = false
	r.ok(r.eng.RestoreSnapshot(ctx, "shop", "web", "s1", req))
	if m := r.machine("shop", "web"); m.State != api.StatePoweroff {
		t.Errorf("after restore without start: %s", m.State)
	}
	r.ok(r.eng.DeleteSnapshot(ctx, "shop", "web", "s1"))
	if list, _ := r.eng.ListSnapshots(ctx, "shop", "web"); len(list) != 0 {
		t.Errorf("%v", list)
	}
	if _, err := r.eng.DeleteSnapshot(ctx, "shop", "web", "gone"); err == nil {
		t.Error("deleted a snapshot that doesn't exist")
	}
}

func TestVMForwardsPortsInProcessAndRestoresThemAfterARestart(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	// A server in the "guest": the fake VM's address is on loopback in tests.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var guestPort int
	fmt.Sscan(portStr, &guestPort)
	free := func() int {
		l, _ := net.Listen("tcp", "127.0.0.1:0")
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	hostPort := free()

	r.inc.SetVMBootDelay(150 * time.Millisecond)
	r.put("shop", machineSpec("vm", func(m *api.MachineSpec) {
		m.Type = api.MachineVM
		fp := api.NewForwardedPort(guestPort, hostPort)
		m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
		m.BootTimeoutSeconds = 30
	}))
	// The fake VM's guest address is not loopback; point the dialer at the
	// test server by overriding it through the instance state.
	r.inc.SetGuestAddress("127.0.0.1")
	r.inc.SetBridgeSubnet("127.0.0.2/8") // the guest address must be inside the bridge's subnet
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	inst, _ := r.inc.Instance(r.machine("shop", "vm").Instance)
	if _, has := inst.Devices["provision-port-0"]; has {
		t.Error("a VM got a proxy device; its ports are forwarded by the daemon")
	}
	if inst.Config["migration.stateful"] != "true" {
		t.Error("a VM needs migration.stateful to be suspended")
	}

	echo := func() string {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", hostPort), 2*time.Second)
		if err != nil {
			return "dial: " + err.Error()
		}
		defer c.Close()
		c.Write([]byte("ping"))
		buf := make([]byte, 4)
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		io.ReadFull(c, buf)
		return string(buf)
	}
	if got := echo(); got != "ping" {
		t.Fatalf("forwarded VM port: %q", got)
	}
	// SSH is forwarded the same way.
	cfg, err := r.eng.GetSSHConfig(ctx, "shop", "vm")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port < 2222 {
		t.Errorf("%+v", cfg)
	}

	// A daemon restart closes its listeners; the new engine restores them from
	// what the instance records, without anyone running `up`.
	r.restart()
	until(t, "the forward to be restored", func() bool { return echo() == "ping" })

	// Halting removes them.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	until(t, "the forward to close", func() bool { return strings.HasPrefix(echo(), "dial") })
}

func TestSyncedFoldersOnContainersUseTheGuestUserIDs(t *testing.T) {
	var prepared []string
	r := newRig(t, func(o *Options) {
		o.PrepareFolder = func(f api.SyncedFolder, _ api.Owner) error { prepared = append(prepared, string(f.Host)); return nil }
	})
	ctx := context.Background()
	r.world.TakeUID(1000, "ubuntu")
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		m.SyncedFolders = []api.SyncedFolder{{Host: "/home/u/proj", Guest: "/vagrant", ReadOnly: true}}
	}))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	m := r.machine("shop", "web")
	inst, _ := r.inc.Instance(m.Instance)
	u, _ := r.world.User(m.Instance, "vagrant")
	d := inst.Devices["provision-folder-0"]
	if d["type"] != "disk" || d["source"] != "/home/u/proj" || d["path"] != "/vagrant" || d["readonly"] != "true" {
		t.Errorf("folder device: %v", d)
	}
	want := fmt.Sprintf("uid %d %d\ngid %d %d", 1000, u.UID, 1000, u.GID)
	if inst.Config["raw.idmap"] != want {
		t.Errorf("raw.idmap = %q, want %q", inst.Config["raw.idmap"], want)
	}
	if u.UID == 1000 {
		t.Error("the fake guest should have picked another uid than the taken 1000")
	}
	if boots := r.inc.Boots(m.Instance); boots != 2 {
		t.Errorf("the container should restart exactly once to attach folders: %d boots", boots)
	}
	if len(prepared) == 0 {
		t.Error("the host folder was not checked")
	}
}

func TestNoSSHServerIsExplained(t *testing.T) {
	r := newRig(t)
	r.world.NoSSHServer(true)
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	_, err := r.eng.GetSSHConfig(context.Background(), "shop", "web")
	if err == nil || !strings.Contains(err.Error(), "no SSH server") || !strings.Contains(err.Error(), "openssh-server") {
		t.Errorf("%v", err)
	}
	inst, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	if _, has := inst.Devices["provision-ssh"]; has {
		t.Error("an SSH proxy exists for a guest without a server")
	}
}

func TestTerminalRunsAShellAsTheUserAndEndsItWhenTheClientLeaves(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))

	var mu sync.Mutex
	var gotSpec iapiExec
	killed := make(chan struct{})
	r.inc.SetExecHandler(func(c context.Context, inst string, spec incusExecSpec, eio incusExecIO) (int, error) {
		if !spec.Interactive {
			return 0, nil
		}
		mu.Lock()
		gotSpec = spec
		mu.Unlock()
		eio.Stdout.Write([]byte("$ "))
		go io.Copy(io.Discard, eio.Stdin)
		<-c.Done() // the shell lives until it is cancelled
		close(killed)
		return -1, c.Err()
	})
	pr, pw := io.Pipe()
	out := &syncBuf{}
	stream := &rw{r: pr, w: out}
	done := make(chan error, 1)
	go func() {
		_, err := r.eng.Terminal(ctx, "shop", "web", api.TerminalSize{Cols: 100, Rows: 30}, stream, nil)
		done <- err
	}()
	until(t, "the prompt", func() bool { return strings.Contains(out.String(), "$ ") })
	pw.Close() // the browser tab closed
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("a client leaving is not an error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Terminal did not return")
	}
	select {
	case <-killed:
	case <-time.After(5 * time.Second):
		t.Fatal("the shell in the guest was not ended")
	}
	mu.Lock()
	defer mu.Unlock()
	if !gotSpec.UserSet || gotSpec.Width != 100 || gotSpec.Height != 30 || gotSpec.Argv[0] == "" || gotSpec.Env["TERM"] == "" {
		t.Errorf("%+v", gotSpec)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type rw struct {
	r io.Reader
	w io.Writer
}

func (s *rw) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s *rw) Write(p []byte) (int, error) { return s.w.Write(p) }

// Incus refuses a stateful VM with host-path disks, so a VM with synced
// folders is created without migration.stateful and suspends by freezing;
// one without folders saves its memory and gets a state volume big enough.
func TestVMSuspendDependsOnSyncedFolders(t *testing.T) {
	for _, tc := range []struct {
		name    string
		folders bool
		memory  int
	}{{"with folders", true, 0}, {"without folders", false, 2048}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			r.put("shop", machineSpec("vm", func(m *api.MachineSpec) {
				m.Type = api.MachineVM
				m.MemoryMiB = tc.memory
				if tc.folders {
					m.SyncedFolders = []api.SyncedFolder{{Host: "/home/u/proj", Guest: "/vagrant"}}
				}
			}))
			r.ok(r.eng.Up(ctx, "shop", upReq()))
			inst, _ := r.inc.Instance(r.machine("shop", "vm").Instance)
			if stateful := inst.Config["migration.stateful"] == "true"; stateful == tc.folders {
				t.Fatalf("migration.stateful = %q with folders=%v", inst.Config["migration.stateful"], tc.folders)
			}
			susp := r.ok(r.eng.Suspend(ctx, "shop", api.SelectionRequest{}))
			if m := r.machine("shop", "vm"); m.State != api.StateSaved {
				t.Fatalf("after suspend: %s", m.State)
			}
			inst, _ = r.inc.Instance(r.machine("shop", "vm").Instance)
			if frozen := inst.StatusCode == iapi.Frozen; frozen != tc.folders {
				t.Errorf("frozen = %v, want %v", frozen, tc.folders)
			}
			if said := strings.Contains(r.steps(susp.ID), "freezing"); said != tc.folders {
				t.Errorf("the step message says freezing = %v; steps: %s", said, r.steps(susp.ID))
			}
			r.ok(r.eng.Resume(ctx, "shop", api.SelectionRequest{}))
			if m := r.machine("shop", "vm"); m.State != api.StateRunning {
				t.Fatalf("after resume: %s", m.State)
			}
		})
	}
}

// A bridge made for a machine whose creation then fails must not stay behind:
// the cleanup used to run while the bridge was still marked as wanted.
func TestFailedCreateRemovesTheBridgeItMade(t *testing.T) {
	for _, method := range []string{"CreateInstance", "FindImage"} {
		t.Run(method, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			spec := machineSpec("web", func(m *api.MachineSpec) {
				pn := api.NewPrivateNetwork("192.168.89.10")
				m.Networks = []api.NetworkSpec{{Private: &pn}}
				if method == "FindImage" {
					m.Box = "never-added" // a local box that doesn't exist fails after the network is made
				}
			})
			r.put("shop", spec)
			if method == "CreateInstance" {
				r.inc.FailNext("CreateInstance", "", errors.New("boom"), 1)
			}
			op := r.wait(r.eng.Up(ctx, "shop", upReq()))
			if op.Status != api.OpFailed {
				t.Fatalf("%s: %s", op.Status, op.Error)
			}
			if n := r.inc.NetworkNames(); len(n) != 0 {
				t.Errorf("a failed create left the bridge behind: %v", n)
			}
			// And the next `up` works from scratch.
			if method == "CreateInstance" {
				r.ok(r.eng.Up(ctx, "shop", upReq()))
				if len(r.inc.NetworkNames()) != 1 {
					t.Errorf("networks after the retry: %v", r.inc.NetworkNames())
				}
			}
		})
	}
}

// The guest reports its own addresses, and the daemon dials from the host as
// root. An address outside the bridge's subnet, or the bridge's own (which is
// the host), must never be dialed, and a connection must not cost an Incus
// query.
func TestVMForwardNeverDialsAnAddressItShouldNot(t *testing.T) {
	for _, tc := range []struct {
		name       string
		addr       string
		bridge     string
		wantServed bool
	}{
		{"inside the subnet", "127.0.0.1", "127.0.0.2/8", true},
		{"outside the subnet", "127.0.0.1", "10.20.0.1/16", false},
		{"the bridge's own address", "127.0.0.1", "127.0.0.1/8", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Skip(err)
			}
			defer ln.Close()
			var mu sync.Mutex
			dials := 0
			go func() {
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					mu.Lock()
					dials++
					mu.Unlock()
					go func() { defer c.Close(); io.Copy(c, c) }()
				}
			}()
			guestPort := ln.Addr().(*net.TCPAddr).Port
			l2, _ := net.Listen("tcp", "127.0.0.1:0")
			hostPort := l2.Addr().(*net.TCPAddr).Port
			l2.Close()

			r.inc.SetGuestAddress(tc.addr)
			r.inc.SetBridgeSubnet(tc.bridge)
			r.put("shop", machineSpec("vm", func(m *api.MachineSpec) {
				m.Type = api.MachineVM
				fp := api.NewForwardedPort(guestPort, hostPort)
				m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
				m.BootTimeoutSeconds = 30
			}))
			r.ok(r.eng.Up(ctx, "shop", upReq()))

			echo := func() string {
				c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", hostPort), 2*time.Second)
				if err != nil {
					return "dial: " + err.Error()
				}
				defer c.Close()
				c.Write([]byte("ping"))
				buf := make([]byte, 4)
				c.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
				io.ReadFull(c, buf)
				return string(buf)
			}
			before := countCalls(r.inc.Calls(), "GetInstance")
			if tc.wantServed {
				until(t, "the forward to work", func() bool { return echo() == "ping" })
				for i := 0; i < 5; i++ {
					if got := echo(); got != "ping" {
						t.Fatalf("%q", got)
					}
				}
				if n := countCalls(r.inc.Calls(), "GetInstance") - before; n > 3 {
					t.Errorf("connections cost %d GetInstance calls; the address should come from the cache", n)
				}
				return
			}
			for i := 0; i < 2; i++ {
				if got := echo(); got == "ping" {
					t.Fatal("the daemon relayed to an address it should not trust")
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if dials != 0 {
				t.Errorf("the daemon connected to %s %d times", tc.addr, dials)
			}
		})
	}
}

func countCalls(calls []string, method string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, method+" ") || c == method {
			n++
		}
	}
	return n
}

// A slow, out-of-date read of an instance must not overwrite what a newer
// read already stored in the cache.
func TestAnOldReadNeverOverwritesANewerOne(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	inst := r.machine("shop", "web").Instance
	time.Sleep(100 * time.Millisecond) // let the events of the up settle

	release := r.inc.HoldNextGet(inst)
	defer release()
	stale := make(chan struct{})
	go func() { r.eng.refresh(ctx, inst); close(stale) }() // reads "running", then waits

	until(t, "the held read to have read the instance", func() bool { return r.inc.CallCount("GetInstance "+inst) > 0 })
	time.Sleep(50 * time.Millisecond)
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	until(t, "the cache to show the halt", func() bool {
		c := r.eng.instanceFor("shop", "web")
		return c != nil && c.StatusCode == iapi.Stopped
	})

	release() // the old answer, running, arrives last
	<-stale
	if c := r.eng.instanceFor("shop", "web"); c == nil || c.StatusCode != iapi.Stopped {
		t.Fatalf("the cache went back to an old state: %+v", c)
	}
	if m := r.machine("shop", "web"); m.State != api.StatePoweroff {
		t.Errorf("the machine reads %s after a stale answer", m.State)
	}
}

// Choosing a port and claiming it must be one step: with a slow probe, many
// machines planning at once all see the same port free.
func TestConcurrentPlansNeverShareAPort(t *testing.T) {
	r := newRig(t, func(o *Options) {
		inner := o.PortInUse
		o.PortInUse = func(ip string, port int, proto string) bool {
			time.Sleep(10 * time.Millisecond)
			return inner(ip, port, proto)
		}
	})
	names := []string{"a", "b", "c", "d", "e", "f"}
	var specs []api.MachineSpec
	for _, n := range names {
		specs = append(specs, machineSpec(n, func(m *api.MachineSpec) {
			fp := api.NewForwardedPort(80, 18200)
			fp.AutoCorrect = true
			m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
		}))
	}
	r.put("shop", specs...)
	r.ok(r.eng.Up(context.Background(), "shop", api.ProvisioningRequest{Provision: api.ProvisionAuto, Parallel: true}))
	hosts, sshs := map[int]string{}, map[int]string{}
	for _, n := range names {
		p := r.machine("shop", n).Ports
		if len(p) != 1 || hosts[p[0].Host] != "" {
			t.Fatalf("%s: forwarded port %+v is also %s's", n, p, hosts[p[0].Host])
		}
		hosts[p[0].Host] = n
		cfg, err := r.eng.GetSSHConfig(context.Background(), "shop", n)
		if err != nil {
			t.Fatal(err)
		}
		if sshs[cfg.Port] != "" {
			t.Fatalf("%s: SSH port %d is also %s's", n, cfg.Port, sshs[cfg.Port])
		}
		sshs[cfg.Port] = n
	}
}

// A machine's storage pool is fixed when it is created. Changing the
// configured pool later affects new machines only, and doesn't break the
// existing one.
func TestChangedStoragePoolLeavesExistingMachinesAlone(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Config.Storage.Pool = "pool-a" })
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	name := r.machine("shop", "web").Instance
	if inst, _ := r.inc.Instance(name); inst.Devices["root"]["pool"] != "pool-a" {
		t.Fatalf("root device: %v", inst.Devices["root"])
	}
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))

	r.restart(func(o *Options) { o.Config.Storage.Pool = "pool-b" })
	op := r.ok(r.eng.Up(ctx, "shop", upReq()))
	if inst, _ := r.inc.Instance(name); inst.Devices["root"]["pool"] != "pool-a" {
		t.Errorf("the machine's pool changed: %v", inst.Devices["root"])
	}
	if !strings.Contains(r.steps(op.ID), "Keeping the storage pool pool-a") {
		t.Errorf("the change wasn't explained: %s", r.steps(op.ID))
	}
	// A new machine gets the new pool.
	r.put("shop", machineSpec("web"), machineSpec("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if inst, _ := r.inc.Instance(r.machine("shop", "db").Instance); inst.Devices["root"]["pool"] != "pool-b" {
		t.Errorf("a new machine's root device: %v", inst.Devices["root"])
	}
}

// Cancelling while Incus creates the instance can leave it behind half-made.
// The cancelled operation removes it, so the next `up` starts from scratch.
func TestCancelDuringCreateLeavesNothingBehind(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.inc.SetPartialCreateOnCancel(true)
	r.inc.SetLatency(400 * time.Millisecond)
	pn := api.NewPrivateNetwork("192.168.93.10")
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) { m.Networks = []api.NetworkSpec{{Private: &pn}} }))
	op, err := r.eng.Up(ctx, "shop", upReq())
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the create to begin", func() bool { return r.inc.CallCount("CreateInstance") > 0 })
	if _, err := r.ops.Cancel(op.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.waitID(op.ID); got.Status != api.OpCancelled {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if names := r.inc.Names(); len(names) != 0 {
		t.Errorf("a half-created instance was left: %v", names)
	}
	if nets := r.inc.NetworkNames(); len(nets) != 0 {
		t.Errorf("its bridge was left: %v", nets)
	}
	r.inc.SetLatency(0)
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if m := r.machine("shop", "web"); m.State != api.StateRunning || len(r.inc.Names()) != 1 {
		t.Errorf("%s %v", m.State, r.inc.Names())
	}
}

// A guest that refuses the agent for good, or an Incus that refuses the exec
// request, is reported at once. Only "not up yet" is worth waiting for.
func TestPermanentAgentErrorsAreNotRetriedUntilTheBootTimeout(t *testing.T) {
	for name, cause := range map[string]error{
		"Incus refuses the request": &incus.PermanentError{Err: errors.New("Invalid user")},
		"the guest can't run it":    fmt.Errorf("%w: /usr/local/bin/x exited with status 126", host.ErrCannotRun),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.world.FailEnsure(cause)
			r.put("shop", machineSpec("web"))
			start := time.Now()
			op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
			if op.Status != api.OpFailed || !strings.Contains(op.Error, "can't be installed") {
				t.Fatalf("%s %q", op.Status, op.Error)
			}
			if n := r.world.Ensures(r.machine("shop", "web").Instance); n != 1 {
				t.Errorf("%d attempts", n)
			}
			if time.Since(start) > 20*time.Second {
				t.Errorf("took %s", time.Since(start))
			}
		})
	}
}

func TestTheWaitForTheAgentSaysWhatItWaitedFor(t *testing.T) {
	r := newRig(t)
	r.world.FailEnsure(errors.New("agent info: VM agent isn't currently running"))
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) { m.BootTimeoutSeconds = 1 }))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "waiting for the guest agent to be installed and answer after 1s") ||
		!strings.Contains(op.Error, "VM agent isn't currently running") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
}

// A provisioner may be what installs the SSH server. The machine then gets
// its SSH forward when the provisioners have finished (and on a later
// `provision`), not only if the box shipped with sshd.
func TestSSHServerInstalledByAProvisionerIsFound(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	// An agent older than the SSH watch: only a provision finds the server (the watch is in sshwatch_test.go).
	r.world.OldSSHWatch(true)
	r.world.NoSSHServer(true)
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if _, err := r.eng.GetSSHConfig(ctx, "shop", "web"); err == nil {
		t.Fatal("ssh-config worked without a server")
	}
	// A provision that still finds none changes nothing.
	before, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	r.ok(r.eng.Provision(ctx, "shop", api.ProvisionRequest{}))
	if after, _ := r.inc.Instance(before.Name); after.Config[machine.KeySSH] != before.Config[machine.KeySSH] {
		t.Errorf("the SSH record changed without a server: %s -> %s", before.Config[machine.KeySSH], after.Config[machine.KeySSH])
	}

	r.world.NoSSHServer(false) // what the provisioner did
	op := r.ok(r.eng.Provision(ctx, "shop", api.ProvisionRequest{}))
	cfg, err := r.eng.GetSSHConfig(ctx, "shop", "web")
	if err != nil || cfg.Port == 0 || len(cfg.HostKeys) == 0 {
		t.Fatalf("ssh-config after the server appeared: %+v %v", cfg, err)
	}
	if !strings.Contains(r.steps(op.ID), "Found an SSH server") {
		t.Errorf("steps: %s", r.steps(op.ID))
	}
	inst, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	if _, has := inst.Devices["provision-ssh"]; !has {
		t.Error("no SSH proxy device was added")
	}
	// And a provision after that changes nothing.
	r.ok(r.eng.Provision(ctx, "shop", api.ProvisionRequest{}))
	if again, _ := r.inc.Instance(inst.Name); again.Config[machine.KeySSH] != inst.Config[machine.KeySSH] {
		t.Error("the SSH record changed again")
	}
}

// A machine made from a packaged box carries the network settings of the
// machine the box came from, and its agent can't be "ready" for those. The
// machine's own network is configured first, and that fixes it.
func TestMachineFromABoxIsNotHeldUpByTheBoxesNetworkSettings(t *testing.T) {
	r := newRig(t)
	r.world.StaleNetwork(true)
	r.put("shop", machineSpec("web"))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpSucceeded {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	if m := r.machine("shop", "web"); m.State != api.StateRunning {
		t.Errorf("state %s", m.State)
	}
}

// The server object tells clients whether the IncusOS-compatible API is
// served; it follows the daemon's configuration, ready or not.
func TestServerReportsTheIncusOSAPIFeature(t *testing.T) {
	for _, on := range []bool{true, false} {
		r := newRig(t, func(o *Options) { o.Config.IncusOSAPI = on })
		srv, err := r.eng.Server(context.Background())
		if err != nil || srv.Features.IncusOSAPI != on {
			t.Errorf("incusos_api %v: %+v %v", on, srv.Features, err)
		}
		r.inc.SetDown("gone")
		until(t, "the engine to see Incus go", func() bool { s, _ := r.eng.Server(context.Background()); return !s.Host.IncusReady })
		if srv, _ := r.eng.Server(context.Background()); srv.Features.IncusOSAPI != on {
			t.Errorf("incusos_api %v while Incus is away: %+v", on, srv.Features)
		}
	}
}

// The engine plans SSH's host port from a base up (2222; the tests use another), and what it plans it then
// listens on. A host where 2222 is taken (a developer's own ssh forward, a
// test of another package) must get another port, or the machine's resume
// fails to restore its forwards; the rig asks the host as the daemon does,
// which is also why these tests need no free fixed port.
func TestSSHPortSkipsAPortTheHostHolds(t *testing.T) {
	r := newRig(t)
	held := r.sshBase
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", itoa(held)))
	if err == nil {
		defer ln.Close()
	} // else something already holds it, which is the case under test
	ctx := context.Background()
	r.put("shop", machineSpec("vm", func(m *api.MachineSpec) { m.Type = api.MachineVM }))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	cfg, err := r.eng.GetSSHConfig(ctx, "shop", "vm")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port == held {
		t.Fatalf("planned port %d, which the host holds", held)
	}
	r.ok(r.eng.Suspend(ctx, "shop", api.SelectionRequest{}))
	r.ok(r.eng.Resume(ctx, "shop", api.SelectionRequest{}))
}
