package incusengine

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
)

// A guest that reboots passes through Stopped in Incus without any stop event
// (see life.go). These tests use the fake's VMs, which restart by themselves
// during their first boot like a cloud image does.

func vmSpec(name string, mut ...func(*api.MachineSpec)) api.MachineSpec {
	return machineSpec(name, append([]func(*api.MachineSpec){func(m *api.MachineSpec) {
		m.Type = api.MachineVM
		m.BootTimeoutSeconds = 30
	}}, mut...)...)
}

// settledVM brings a VM up with its first-boot restart behind it, so that a
// test can reboot it at a moment of its choosing.
func settledVM(t *testing.T, r *rig, env string, mut ...func(*api.MachineSpec)) string {
	t.Helper()
	r.put(env, vmSpec("vm", mut...))
	r.ok(r.eng.Up(context.Background(), env, upReq()))
	inst := r.machine(env, "vm").Instance
	if n := r.inc.Boots(inst); n != 2 {
		t.Fatalf("a VM should have booted and restarted once by itself: %d boots", n)
	}
	return inst
}

func TestUpOfAVMSurvivesTheRestartOfItsFirstBoot(t *testing.T) {
	r := newRig(t)
	// Long enough for the engine to see the machine stopped between two polls.
	r.inc.SetFirstBootRestart(60*time.Millisecond, 200*time.Millisecond)
	r.put("shop", vmSpec("vm", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{shellProv("hello", "echo hi")}
	}))
	op := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	m := r.machine("shop", "vm")
	if m.State != api.StateRunning {
		t.Errorf("state %s", m.State)
	}
	if n := r.inc.Boots(m.Instance); n != 2 {
		t.Errorf("boots %d, want the first boot and its restart", n)
	}
	if !strings.Contains(r.output(op.ID, "hello"), "hi") {
		t.Errorf("the provisioner didn't run: %q", r.output(op.ID, "hello"))
	}
}

func TestAVMThatStaysStoppedFailsAfterTheGraceAndSaysSo(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		stop       func(r *rig, inst string)
	}{
		{"stopped", "stayed stopped", func(r *rig, inst string) { r.inc.StopQuietly(inst) }},
		{"error", "stayed in an error state", func(r *rig, inst string) { r.inc.Wedge(inst) }},
		// A first boot whose restart never completes: Error, and no way out.
		{"restart that never ends", "stayed in an error state", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.stop == nil {
				r.inc.SetRebootOrder(iapi.Error, iapi.Stopped)
				r.inc.SetFirstBootRestart(30*time.Millisecond, time.Hour)
			} else {
				r.inc.SetFirstBootRestart(-1, 0)
				r.inc.SetVMBootDelay(time.Minute)
			}
			r.put("shop", vmSpec("vm"))
			op, err := r.eng.Up(context.Background(), "shop", upReq())
			if err != nil {
				t.Fatal(err)
			}
			var stopped time.Time
			if tc.stop != nil {
				var inst string
				until(t, "the VM to run", func() bool {
					inst = r.machine("shop", "vm").Instance
					i, ok := r.inc.Instance(inst)
					return ok && i.StatusCode == iapi.Running
				})
				time.Sleep(50 * time.Millisecond)
				stopped = time.Now()
				tc.stop(r, inst)
			} else {
				stopped = time.Now()
			}
			op = r.wait(op, nil)
			if op.Status != api.OpFailed || !strings.Contains(op.Error, tc.want) {
				t.Errorf("%s: %q, want %q", op.Status, op.Error, tc.want)
			}
			if took := time.Since(stopped); took < 400*time.Millisecond {
				t.Errorf("it gave up after %s, before the reboot grace", took)
			}
		})
	}
}

func TestAStopIncusReportsEndsTheWaitAtOnce(t *testing.T) {
	r := newRig(t, func(o *Options) { o.RebootGrace = 20 * time.Second })
	r.inc.SetFirstBootRestart(-1, 0)
	r.inc.SetVMBootDelay(time.Minute) // the agent never comes
	r.put("shop", vmSpec("vm"))
	op, err := r.eng.Up(context.Background(), "shop", upReq())
	if err != nil {
		t.Fatal(err)
	}
	var inst string
	until(t, "the VM to run", func() bool {
		inst = r.machine("shop", "vm").Instance
		i, ok := r.inc.Instance(inst)
		return ok && i.StatusCode == iapi.Running
	})
	time.Sleep(50 * time.Millisecond) // the engine is waiting for the agent
	killed := time.Now()
	r.inc.Kill(inst)
	op = r.wait(op, nil)
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "Incus reported a stop") {
		t.Errorf("%s: %q", op.Status, op.Error)
	}
	if took := time.Since(killed); took > 5*time.Second {
		t.Errorf("a stop that Incus reported took %s to be believed", took)
	}
}

func TestARebootingMachineIsNotShownAsPoweredOff(t *testing.T) {
	r := newRig(t)
	inst := settledVM(t, r, "shop")
	var seen []api.MachineState
	r.inc.Reboot(inst, 300*time.Millisecond)
	until(t, "the machine to be back", func() bool {
		seen = append(seen, r.machine("shop", "vm").State)
		i, _ := r.inc.Instance(inst)
		return i.StatusCode == iapi.Running
	})
	for _, s := range seen {
		if s != api.StateRunning {
			t.Fatalf("a rebooting guest was shown as %s", s)
		}
	}

	// A machine that stays down, or is stopped, is powered off.
	r.inc.StopQuietly(inst)
	until(t, "the machine to be shown stopped after the grace", func() bool { return r.machine("shop", "vm").State == api.StatePoweroff })
	r.inc.Kill(inst)
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	r.inc.Kill(inst)
	until(t, "a reported stop to show at once", func() bool { return r.machine("shop", "vm").State == api.StatePoweroff })
}

func TestHaltAndDestroyWaitOutARestart(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		do   func(r *rig) (api.Operation, error)
		gone bool
	}{
		{"halt", func(r *rig) (api.Operation, error) { return r.eng.Halt(ctx, "shop", api.StoppingRequest{}) }, false},
		{"destroy", func(r *rig) (api.Operation, error) { return r.eng.Destroy(ctx, "shop", api.StoppingRequest{}) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			inst := settledVM(t, r, "shop")
			r.inc.Reboot(inst, 300*time.Millisecond)
			r.ok(tc.do(r))
			i, ok := r.inc.Instance(inst)
			switch {
			case tc.gone && ok:
				t.Error("the machine still exists")
			case !tc.gone && i.StatusCode != iapi.Stopped:
				t.Errorf("the machine is %s after halt, not stopped", i.Status)
			}
		})
	}
}

func TestChangesWaitForABusyInstanceEvenWhenTheRebootWasNotSeen(t *testing.T) {
	r := newRig(t)
	inst := settledVM(t, r, "shop")
	// The engine reads the instance only after the guest is back, so it can't
	// know about the restart: Incus's refusal is all there is.
	r.inc.SetLatency(0)
	r.inc.Reboot(inst, 150*time.Millisecond)
	m := &mc{e: r.eng, inst: inst}
	if err := m.state(context.Background(), iapi.InstanceStatePut{Action: "stop", Force: true}); err != nil {
		t.Fatalf("a stop during a restart should wait for it: %v", err)
	}
	if i, _ := r.inc.Instance(inst); i.StatusCode != iapi.Stopped {
		t.Errorf("status %s", i.Status)
	}
}

func TestAProvisionerCanRebootAVM(t *testing.T) {
	r := newRig(t)
	r.inc.SetFirstBootRestart(40*time.Millisecond, 100*time.Millisecond)
	r.put("shop", vmSpec("vm", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{
			shellProv("kernel", "echo new kernel", func(p *api.ShellProvisioner) { p.Reboot = true }),
			shellProv("after", "echo after"),
		}
	}))
	op := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "vm").Instance
	if n := r.inc.Boots(inst); n != 3 {
		t.Errorf("boots %d: the first boot, its restart, and the provisioner's reboot", n)
	}
	if !strings.Contains(r.output(op.ID, "after"), "after") {
		t.Errorf("the next provisioner didn't run after the reboot: %s", r.steps(op.ID))
	}
}

func TestAGuestRebootDoesNotDropAForwardedVMPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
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
	var guestPort int
	fmt.Sscan(ln.Addr().String()[strings.LastIndex(ln.Addr().String(), ":")+1:], &guestPort)
	l2, _ := net.Listen("tcp", "127.0.0.1:0")
	hostPort := l2.Addr().(*net.TCPAddr).Port
	l2.Close()

	r := newRig(t)
	r.inc.SetGuestAddress("127.0.0.1")
	r.inc.SetBridgeSubnet("127.0.0.2/8")
	inst := settledVM(t, r, "shop", func(m *api.MachineSpec) {
		fp := api.NewForwardedPort(guestPort, hostPort)
		m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
	})
	echo := func() bool {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", hostPort), time.Second)
		if err != nil {
			return false
		}
		defer c.Close()
		c.Write([]byte("ping"))
		buf := make([]byte, 4)
		c.SetReadDeadline(time.Now().Add(time.Second))
		_, err = io.ReadFull(c, buf)
		return err == nil && string(buf) == "ping"
	}
	until(t, "the forward to work", echo)

	r.inc.Reboot(inst, 600*time.Millisecond)
	until(t, "the engine to see the reboot", func() bool {
		i, _ := r.inc.Instance(inst)
		return i.StatusCode == iapi.Stopped
	})
	// Long enough for a resync (every 300 ms in the rig) to read the stopped guest.
	time.Sleep(350 * time.Millisecond)
	if !echo() {
		t.Error("the forward was closed while the guest rebooted")
	}
	until(t, "the guest to be back", func() bool { i, _ := r.inc.Instance(inst); return i.StatusCode == iapi.Running })
	if !echo() {
		t.Error("the forward doesn't work after the reboot")
	}
}

func TestAJobRunningWhenTheGuestRebootsIsReportedAsInterrupted(t *testing.T) {
	r := newRig(t)
	r.inc.SetFirstBootRestart(-1, 0)
	r.put("shop", vmSpec("vm", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{shellProv("long", "echo a\nwait never")}
	}))
	op, err := r.eng.Up(context.Background(), "shop", upReq())
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the job to run", func() bool { return strings.Contains(r.output(op.ID, "long"), "a\n") })
	r.inc.Reboot(r.machine("shop", "vm").Instance, 150*time.Millisecond)
	done := r.waitID(op.ID)
	if done.Status != api.OpFailed || !strings.Contains(done.Error, "interrupted because the machine restarted") {
		t.Errorf("%s: %q", done.Status, done.Error)
	}
	// The machine itself is fine, and asking again runs the provisioner afresh.
	if st := r.machine("shop", "vm").State; st != api.StateRunning {
		t.Errorf("state %s", st)
	}
}

func TestAnErrorStatusDuringARebootIsNotShownAsAnError(t *testing.T) {
	r := newRig(t)
	r.inc.SetRebootOrder(iapi.Error, iapi.Stopped)
	inst := settledVM(t, r, "shop")
	r.inc.Reboot(inst, 300*time.Millisecond)
	sawError := false
	until(t, "the machine to be back", func() bool {
		if i, _ := r.inc.Instance(inst); i.StatusCode == iapi.Error {
			sawError = true
		}
		if s := r.machine("shop", "vm").State; s != api.StateRunning {
			t.Fatalf("shown as %s during the reboot", s)
		}
		i, _ := r.inc.Instance(inst)
		return i.StatusCode == iapi.Running
	})
	if !sawError {
		t.Error("the fake's reboot should pass through Error")
	}
}

func TestUpSurvivesEveryOrderOfStatusesARestartShows(t *testing.T) {
	for _, o := range [][2]iapi.StatusCode{{iapi.Error, iapi.Stopped}, {iapi.Stopped, iapi.Error}, {iapi.Stopped, iapi.Stopped}, {iapi.Error, iapi.Error}} {
		t.Run(o[0].String()+"-"+o[1].String(), func(t *testing.T) {
			r := newRig(t)
			r.inc.SetRebootOrder(o[0], o[1])
			r.inc.SetFirstBootRestart(60*time.Millisecond, 240*time.Millisecond)
			r.put("shop", vmSpec("vm"))
			r.ok(r.eng.Up(context.Background(), "shop", upReq()))
			if st := r.machine("shop", "vm").State; st != api.StateRunning {
				t.Errorf("state %s", st)
			}
		})
	}
}

func TestAStopTheDaemonAsksForIsNotMistakenForAReboot(t *testing.T) {
	// A read that finds the machine running while the stop is on its way (the
	// request reached Incus, the guest hasn't gone down yet) must not make the
	// stop that follows look like a reboot no stop event came for: the machine
	// would be shown as running, and the next change would wait for a restart
	// that never comes. The stop event arrives after the status, so there is a
	// moment in which nothing else tells them apart.
	ctx := context.Background()
	r := newRig(t)
	inst := settledVM(t, r, "shop")
	var once sync.Once
	r.inc.OnCall(func(method, name string) error {
		if method == "SetState stop" && name == inst {
			once.Do(func() { r.eng.refresh(ctx, inst) })
		}
		return nil
	})
	// Events are what would tell: hold them back, as if they came late.
	r.inc.SetEventsMuted(true)
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{}))
	if st := r.machine("shop", "vm").State; st != api.StatePoweroff {
		t.Fatalf("after a halt the machine is shown as %s", st)
	}
	start := time.Now()
	r.ok(r.eng.Destroy(ctx, "shop", api.StoppingRequest{}))
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Errorf("destroy waited %s for a restart of a machine that was stopped", took)
	}
}
