package incusengine

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/machine"
)

// windowsImage seeds a local VM image like the test image of the project's
// Windows guide: Incus's own record says Windows, that the VM needs the agent
// drive and cannot boot under secure boot.
func windowsImage(r *rig) string {
	r.t.Helper()
	const fp = "w1ndowsw1ndowsw1ndowsw1ndows0000"
	r.inc.SeedImage(fp, box.LocalAlias("win/server", "", api.MachineVM), "virtual-machine", map[string]string{
		"os": "windows", "requirements.cdrom_agent": "true", "requirements.secureboot": "false",
	})
	return fp
}

func windowsSpec(name string, mut ...func(*api.MachineSpec)) api.MachineSpec {
	return vmSpec(name, append([]func(*api.MachineSpec){func(m *api.MachineSpec) { m.Box = "win/server" }}, mut...)...)
}

// The image says Windows, so the machine gets Incus's agent drive and secure
// boot off (without them Incus refuses to start it: the fake checks the same
// requirements), and its user is made without ids, keys or an SSH server.
func TestWindowsImageGetsTheAgentDriveAndSecureBootOff(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win"))
	op := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	m := r.machine("shop", "win")
	inst, _ := r.inc.Instance(m.Instance)
	if d := inst.Devices[machine.DevAgent]; d["type"] != "disk" || d["source"] != "agent:config" {
		t.Errorf("agent drive: %v", inst.Devices)
	}
	if inst.Config["security.secureboot"] != "false" {
		t.Errorf("secureboot %q", inst.Config["security.secureboot"])
	}
	u, ok := r.world.User(m.Instance, "vagrant")
	if !ok || u.Home != `C:\Users\vagrant` || !u.Sudo.Configured {
		t.Errorf("user %+v %v", u, ok)
	}
	var rec machine.SSHRecord
	machine.Decode(inst.Config, machine.KeySSH, &rec)
	if rec.Server || !strings.Contains(rec.Detail, "Windows") {
		t.Errorf("a Windows machine has no SSH server of ours: %+v", rec)
	}
	if s := r.steps(op.ID); !strings.Contains(s, "Windows machine can take several minutes") {
		t.Errorf("no word on the slow boot:\n%s", s)
	}
}

// A linux image gets neither.
func TestLinuxMachineGetsNoAgentDrive(t *testing.T) {
	r := newRig(t)
	r.put("shop", vmSpec("vm"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst, _ := r.inc.Instance(r.machine("shop", "vm").Instance)
	if _, has := inst.Devices[machine.DevAgent]; has {
		t.Errorf("agent drive on a Linux machine: %v", inst.Devices)
	}
	if v, has := inst.Config["security.secureboot"]; has {
		t.Errorf("secureboot %q", v)
	}
}

// What the spec says about secure boot is the user's: it is never overwritten.
// Incus then answers with its own message, which `up` reports.
func TestWindowsKeepsTheUsersSecureBoot(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win", func(m *api.MachineSpec) { m.IncusConfig = map[string]string{"security.secureboot": "true"} }))
	op, err := r.eng.Up(context.Background(), "shop", upReq())
	op = r.wait(op, err)
	if op.Status == api.OpSucceeded || !strings.Contains(op.Error, "incompatible with secureboot") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
}

// Fields that mean nothing on Windows are refused, naming them.
func TestWindowsRefusesWhatItCannotDo(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	for _, c := range []struct {
		name string
		mut  func(*api.MachineSpec)
		want string
	}{
		{"keys", func(m *api.MachineSpec) { m.SSH.AuthorizedKeys = []string{"ssh-ed25519 AAAA x"} }, "ssh.authorized_keys"},
		{"linux folder path", func(m *api.MachineSpec) {
			m.SyncedFolders = []api.SyncedFolder{{Host: "/srv/x", Guest: "/data"}}
		}, "synced_folders/0/guest"},
		{"folder owner", func(m *api.MachineSpec) {
			m.SyncedFolders = []api.SyncedFolder{{Host: "/srv/x", Guest: "C:/data", Owner: "vagrant"}}
		}, "synced_folders/0/owner"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r.put("shop", windowsSpec("win", c.mut))
			op, err := r.eng.Up(context.Background(), "shop", upReq())
			op = r.wait(op, err)
			if op.Status == api.OpSucceeded || !strings.Contains(op.Error, c.want) {
				t.Fatalf("%s: %s", op.Status, op.Error)
			}
		})
	}
}

// The agent wait of a Windows machine has its own default; the user's is kept.
func TestWindowsBootTimeoutDefault(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	m := r.eng.newMC("shop", "win", nil, false)
	spec := windowsSpec("win")
	spec.BootTimeoutSeconds = api.DefaultBootTimeoutSeconds
	if got := m.bootLimit(spec, nil); got != WindowsBootTimeout {
		t.Errorf("default: %s", got)
	}
	spec.BootTimeoutSeconds = 1200
	if got := m.bootLimit(spec, nil); got.Seconds() != 1200 {
		t.Errorf("set: %s", got)
	}
	r.put("shop", vmSpec("vm"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	lm := r.eng.newMC("shop", "vm", nil, false)
	ls := vmSpec("vm")
	ls.BootTimeoutSeconds = api.DefaultBootTimeoutSeconds
	if got := lm.bootLimit(ls, nil); got.Seconds() != float64(api.DefaultBootTimeoutSeconds) {
		t.Errorf("linux: %s", got)
	}
}

func TestGuestOSOfConfigIsFromIncusOnly(t *testing.T) {
	for cfg, want := range map[string]agentapi.GuestOS{"Windows Server 2025": agentapi.OSWindows, "windows": agentapi.OSWindows, "Debian": agentapi.OSLinux, "": agentapi.OSLinux} {
		if got := agentapi.GuestOSOfConfig(map[string]string{"image.os": cfg}); got != want {
			t.Errorf("%q: %s", cfg, got)
		}
	}
}

// A synced folder of a Windows machine is a virtiofs device with a neutral path (Incus's
// agent mounts nothing on Windows), and our agent is told to mount it by the tag
// Incus gives the device, where the guest path says, as the project's owner. The
// fake agent finds the device only by Incus's tag rule, so a tag the engine
// gets wrong makes the machine not become ready.
func TestWindowsSyncedFolderIsMountedByOurAgent(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win", func(m *api.MachineSpec) {
		m.SyncedFolders = []api.SyncedFolder{
			{Host: "/home/u/proj", Guest: "C:/vagrant"},
			{Host: "/home/u/ro", Guest: "d:/data/", ReadOnly: true},
		}
	}))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	m := r.machine("shop", "win")
	inst, _ := r.inc.Instance(m.Instance)
	d := inst.Devices[machine.DevFolder+"0"]
	if d["type"] != "disk" || d["source"] != "/home/u/proj" {
		t.Fatalf("device %v", d)
	}
	if d["path"] != "/wei/provision-folder-0" {
		t.Errorf("the device's path is a neutral one, not where our agent mounts: %v", d)
	}
	if d["io.bus"] != "virtiofs" {
		t.Errorf("a Windows guest can't use 9p, which \"auto\" may fall back to: %v", d)
	}
	if inst.Devices[machine.DevFolder+"1"]["readonly"] != "true" {
		t.Errorf("read only: %v", inst.Devices[machine.DevFolder+"1"])
	}
	got := r.world.Shares(m.Instance)
	if len(got) != 2 || got[0].Tag != "incus_provision-folder-0" || got[0].MountPoint != `C:\vagrant` ||
		got[1].Tag != "incus_provision-folder-1" || got[1].MountPoint != `D:\data` {
		t.Fatalf("shares %+v", got)
	}
	if got[0].UID != 1000 || got[0].GID != 1000 {
		t.Errorf("ids %d:%d, want the owner's 1000:1000", got[0].UID, got[0].GID)
	}
}

// With a tag the fake doesn't know (a device Incus names otherwise), the agent
// says why, and the failure of `up` carries it.
func TestWindowsShareThatIsNotFoundIsReported(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	m := r.machine("shop", "win")
	a := r.eng.o.Agents.Client(m.Instance)
	st, err := a.(interface {
		SetShares(context.Context, agentapi.ShareConfig) (*agentapi.ShareStatus, error)
	}).SetShares(context.Background(), agentapi.ShareConfig{Shares: []agentapi.Share{{Tag: "incus_not-there", MountPoint: `C:\x`}}})
	if err != nil || len(st.Shares) != 1 || st.Shares[0].Mounted || !strings.Contains(st.Shares[0].Error, "incus_not-there") {
		t.Errorf("%+v %v", st, err)
	}
}

// The forwarded ports are let through the firewall of a Windows machine; a Linux
// machine's agent is not asked.
func TestWindowsForwardedPortsAreOpenedInTheFirewall(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	fp := api.NewForwardedPort(8080, 18080)
	r.put("shop", windowsSpec("win", func(m *api.MachineSpec) { m.Networks = []api.NetworkSpec{{Forwarded: &fp}} }))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	cfg := r.world.Network(r.machine("shop", "win").Instance)
	if len(cfg.OpenPorts) != 1 || cfg.OpenPorts[0].Port != 8080 || cfg.OpenPorts[0].Protocol != "tcp" {
		t.Errorf("%+v", cfg.OpenPorts)
	}
	fp2 := api.NewForwardedPort(8080, 18081)
	r.put("lin", vmSpec("vm", func(m *api.MachineSpec) { m.Networks = []api.NetworkSpec{{Forwarded: &fp2}} }))
	r.ok(r.eng.Up(context.Background(), "lin", upReq()))
	if cfg := r.world.Network(r.machine("lin", "vm").Instance); len(cfg.OpenPorts) != 0 {
		t.Errorf("a Linux machine was asked to open ports: %+v", cfg.OpenPorts)
	}
}

// An image without the folder driver: a folder that the spec asks for makes `up`
// fail, saying what is missing; an optional one (the default folder of the
// Vagrant commands) lets the machine start and is told in its notes.
func TestWindowsFolderWithoutDriver(t *testing.T) {
	old := optionalFolderWait
	optionalFolderWait = 200 * time.Millisecond
	defer func() { optionalFolderWait = old }()
	r := newRig(t)
	windowsImage(r)
	r.world.NoFolderDriver(true)

	t.Run("required", func(t *testing.T) {
		r.put("req", windowsSpec("win", func(m *api.MachineSpec) {
			m.BootTimeoutSeconds = 2
			m.SyncedFolders = []api.SyncedFolder{{Host: "/home/u/proj", Guest: "C:/data"}}
		}))
		op, err := r.eng.Up(context.Background(), "req", upReq())
		op = r.wait(op, err)
		if op.Status == api.OpSucceeded || !strings.Contains(op.Error, "WinFsp") || !strings.Contains(op.Error, `C:\data is not mounted`) {
			t.Fatalf("%s: %s", op.Status, op.Error)
		}
	})

	t.Run("optional", func(t *testing.T) {
		r.put("opt", windowsSpec("win", func(m *api.MachineSpec) {
			m.SyncedFolders = []api.SyncedFolder{{Host: "/home/u/proj", Guest: `C:\vagrant`, Optional: true}}
		}))
		r.ok(r.eng.Up(context.Background(), "opt", upReq()))
		v := r.machine("opt", "win")
		if v.State != api.StateRunning || len(v.Notes) != 1 ||
			!strings.Contains(v.Notes[0], `C:\vagrant`) || !strings.Contains(v.Notes[0], "WinFsp") || !strings.Contains(v.Notes[0], "goes on without it") {
			t.Fatalf("%s %q", v.State, v.Notes)
		}
		// With the driver there (a reload after the image is fixed), the note goes.
		r.world.NoFolderDriver(false)
		r.ok(r.eng.Up(context.Background(), "opt", upReq()))
		if v := r.machine("opt", "win"); len(v.Notes) != 0 {
			t.Errorf("the note stays: %q", v.Notes)
		}
	})
}

// A Linux machine can't go on without a folder: the field is refused.
func TestOptionalFolderIsRefusedOnLinux(t *testing.T) {
	r := newRig(t)
	r.put("shop", vmSpec("vm", func(m *api.MachineSpec) {
		m.SyncedFolders = []api.SyncedFolder{{Host: "/home/u/proj", Guest: "/vagrant", Optional: true}}
	}))
	op, err := r.eng.Up(context.Background(), "shop", upReq())
	op = r.wait(op, err)
	if op.Status == api.OpSucceeded || !strings.Contains(op.Error, "synced_folders/0/optional") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
}

// The Incus agent of a running Windows machine goes deaf after a few contacts,
// and Incus contacts it whenever it reads the instance's live state. The engine
// reads such a machine without that state (the full list, one instance), and
// takes its addresses from our own agent.
func TestARunningWindowsMachineIsNeverReadWithItsState(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win"), machineSpec("lin"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "win").Instance
	r.inc.StallWindowsAgentAfter(3)
	// Many full reads (every 300 ms, and one per refresh) and a change that
	// refreshes the instance.
	for i := 0; i < 6; i++ {
		r.eng.refresh(context.Background(), inst)
		time.Sleep(100 * time.Millisecond)
	}
	if n := r.inc.WindowsAgentContacts(inst); n != 0 {
		t.Errorf("the engine contacted the Windows machine's Incus agent %d times by reading it", n)
	}
	if r.inc.WindowsAgentDeaf(inst) {
		t.Error("the Incus agent of the machine went deaf")
	}
	m := r.machine("shop", "win")
	if m.State != api.StateRunning || len(m.Addresses) == 0 {
		t.Errorf("the machine's state and addresses must still be known: %+v", m)
	}
	// A Linux machine is read as before, with its state.
	if l := r.machine("shop", "lin"); len(l.Addresses) == 0 {
		t.Errorf("a Linux machine lost its addresses: %+v", l)
	}
}

func TestStateFromInterfaces(t *testing.T) {
	st := stateFromInterfaces("Running", 103, []agentapi.Interface{
		{Name: "lo", Loopback: true, Up: true, Addresses: []string{"127.0.0.1/8"}},
		{Name: "Ethernet", MAC: "00:16:3e:aa:bb:cc", Up: true, Addresses: []string{"10.1.2.3/24", "fe80::1/64", "2001:db8::5/64", "bad"}},
	})
	n := st.Network["Ethernet"]
	if n.Hwaddr != "00:16:3e:aa:bb:cc" || len(n.Addresses) != 3 || n.Addresses[0].Scope != "global" || n.Addresses[0].Family != "inet" ||
		n.Addresses[1].Scope != "link" || n.Addresses[2].Family != "inet6" {
		t.Errorf("%+v", n)
	}
	if got := machine.Addresses(st); len(got) != 2 || got[0] != "10.1.2.3" {
		t.Errorf("%v", got)
	}
}

// A terminal on a running Windows machine is a shell over the daemon's one
// session to the machine's agent, not an Incus exec: each exec is a new
// connection to the machine's Incus agent, which goes deaf after a few.
func TestAWindowsTerminalRunsOverTheSessionNotAnExec(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "win").Instance
	r.inc.StallWindowsAgentAfter(3)
	ctx := context.Background()

	type result struct {
		code int
		err  error
	}
	open := func() (in *io.PipeWriter, out *syncBuf, resize chan api.TerminalSize, res chan result) {
		pr, pw := io.Pipe()
		out, resize, res = &syncBuf{}, make(chan api.TerminalSize, 4), make(chan result, 1)
		go func() {
			code, err := r.eng.Terminal(ctx, "shop", "win", api.TerminalSize{Cols: 100, Rows: 30}, &rw{r: pr, w: out}, resize)
			res <- result{code, err}
		}()
		until(t, "the shell", func() bool { return r.world.ShellsOpen(inst) == 1 })
		return pw, out, resize, res
	}

	// Typing, a resize, and the shell's own exit.
	in, out, resize, res := open()
	if c, rows := r.world.WindowSizeOf(inst); c != 100 || rows != 30 {
		t.Errorf("the window is %dx%d", c, rows)
	}
	resize <- api.TerminalSize{Cols: 120, Rows: 40}
	until(t, "the new size", func() bool { c, rr := r.world.WindowSizeOf(inst); return c == 120 && rr == 40 })
	in.Write([]byte("echo hi\r"))
	until(t, "the echo", func() bool { return strings.Contains(out.String(), "echo hi") })
	in.Write([]byte("exit\r"))
	if got := <-res; got.err != nil || got.code != 0 {
		t.Fatalf("%+v", got)
	}

	// The client leaves: the shell is ended, and that is not an error.
	in, _, _, res = open()
	in.Close()
	if got := <-res; got.err != nil || got.code != 0 {
		t.Fatalf("%+v", got)
	}
	until(t, "the shell to be closed", func() bool { return r.world.ShellsOpen(inst) == 0 })

	// The session is lost: an error, not an exit status.
	_, _, _, res = open()
	r.world.DropShells(inst)
	if got := <-res; got.err == nil {
		t.Fatalf("a lost session ended as %+v", got)
	}

	if n := r.inc.WindowsAgentContacts(inst); n != 0 {
		t.Errorf("the terminals contacted the machine's Incus agent %d times", n)
	}
	if r.inc.WindowsAgentDeaf(inst) {
		t.Error("the Incus agent of the machine went deaf")
	}
}
