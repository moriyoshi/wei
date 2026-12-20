//go:build podman

package host

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// oldAgent is the program that boxes made by an older build hold. A test of an
// upgrade has to use one: the code that runs in the machine before the upgrade
// is the old code, and only the new binary's install and the new daemon know
// about the fix. WEI_OLD_AGENT names such a file (for example the
// agent inside the daemon of an older .deb); without it the current source
// built as another version stands in, which cannot show what the old code did.
func oldAgent(t *testing.T) []byte {
	if p := os.Getenv("WEI_OLD_AGENT"); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	t.Log("WEI_OLD_AGENT is not set: the old agent is the current source built as another version")
	return binV1
}

func systemdContainer(t *testing.T, label string) string {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman not available")
	}
	const image = "localhost/wei-agent-test-systemd"
	if err := exec.Command("podman", "image", "exists", image).Run(); err != nil {
		if out, err := exec.Command("podman", "build", "-q", "-t", image, "-f", "testdata/systemd.Containerfile", "testdata").CombinedOutput(); err != nil {
			t.Fatalf("building the test image: %v\n%s", err, out)
		}
	}
	buildAgents(t)
	name := containerPrefix + label + "-" + rnd()
	podman(t, "run", "-d", "--name", name, "--systemd=always", "--cap-add", "NET_ADMIN", image)
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	waitBooted(name)
	return name
}

func waitBooted(name string) {
	for i := 0; i < 120; i++ {
		if out, _ := shOK(name, "systemctl is-system-running"); out == "running" || out == "degraded" {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// servedByTheUnit says whether the agent that serves is the process of the
// service, and not a copy that was started on the side.
func servedByTheUnit(name string) (bool, string) {
	out, _ := shOK(name, "echo unit=$(systemctl show -p MainPID --value wei-agent) pid=$(cat /run/wei-agent/agent.pid 2>/dev/null) active=$(systemctl is-active wei-agent); ps -eo pid,args | grep '[i]ncus-provision-agent serve'")
	var unit, pid string
	for _, f := range strings.Fields(strings.SplitN(out, "\n", 2)[0]) {
		if v, ok := strings.CutPrefix(f, "unit="); ok {
			unit = v
		}
		if v, ok := strings.CutPrefix(f, "pid="); ok {
			pid = v
		}
	}
	return unit != "" && unit != "0" && unit == pid, strings.ReplaceAll(out, "\n", " | ")
}

// The old agent was not started by the service manager: the first connection
// of a boot came before the init system was ready, and `connect` started the
// agent as a detached process. The enabled unit then starts the old binary
// again, which finds the lock taken and ends. The new agent has to take the
// place of the stray, with and without a job running in it, and a job keeps
// running through it.
func TestPodmanUpgradeOfDetachedAgent(t *testing.T) {
	name := systemdContainer(t, "detached")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	pe := podmanExec{}
	copts := WithClientOptions(Options{CallTimeout: 10 * time.Second})
	old := oldAgent(t)
	oldMgr := NewManager(pe, WithBinary(func() ([]byte, error) { return old, nil }), copts)
	if _, _, err := oldMgr.Ensure(ctx, name); err != nil {
		t.Fatal(err)
	}
	for _, jobs := range []bool{false, true} {
		// the old agent detached; the unit is enabled but finds the lock taken
		sh(t, name, "systemctl stop wei-agent; sleep 0.5; "+
			"setsid -f "+api.InstallPath+" serve >/tmp/old.log 2>&1 </dev/null; sleep 1; systemctl start wei-agent; sleep 1")
		if ok, out := servedByTheUnit(name); ok {
			t.Fatalf("the old agent should be a stray: %s", out)
		}
		mgr := NewManager(pe, WithBinary(func() ([]byte, error) { return binV2, nil }), copts)
		if jobs {
			if _, err := mgr.Client(name).StartJob(ctx, "j", api.JobSpec{Script: "echo before; sleep 12; echo after"}); err != nil {
				t.Fatal(err)
			}
			// a job that runs defers the upgrade, which is the rule, and the only one
			if _, res, err := mgr.Ensure(ctx, name); err != nil || !res.Deferred || res.Installed {
				t.Fatalf("%v %+v", err, res)
			}
			// forced: what Ensure does when it does upgrade, with the job still running
			newFile := api.InstallDir + "/.new-agent"
			if err := pe.WriteFile(ctx, name, newFile, strings.NewReader(string(binV2)), uploadMeta(api.LayoutFor(api.OSLinux))); err != nil {
				t.Fatal(err)
			}
			sh(t, name, newFile+" install")
		} else if _, res, err := mgr.Ensure(ctx, name); err != nil || !res.Installed {
			t.Fatalf("no job: %v %+v", err, res)
		}
		if _, res, err := mgr.Ensure(ctx, name); jobs && (err != nil || res.Installed || res.Deferred || res.Info.AgentVersion != "test-v2") {
			t.Fatalf("after the install: %v %+v", err, res)
		}
		info, err := mgr.Client(name).Info(ctx)
		if err != nil || info.AgentVersion != "test-v2" {
			t.Fatalf("jobs=%v: %v %+v", jobs, err, info)
		}
		if ok, out := servedByTheUnit(name); !ok {
			t.Fatalf("jobs=%v: the agent that serves is not the unit's: %s", jobs, out)
		} else {
			t.Logf("jobs=%v: %s", jobs, out)
		}
		if jobs {
			var out strings.Builder
			j, err := mgr.Client(name).FollowJob(ctx, "j", FollowOptions{IdleTimeout: 20 * time.Second}, func(ev api.JobEvent) error { out.Write(ev.Data); return nil })
			if err != nil || j.State != api.JobSucceeded || out.String() != "before\nafter\n" {
				t.Fatalf("the job did not go through the upgrade: %v %+v %q", err, j, out.String())
			}
		}
		// back to the old one for the next round
		if _, _, err := oldMgr.Ensure(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
}

// A machine made from a box with an old agent in it, enabled: the daemon's
// first connection comes while the machine is still starting. However the
// old agent got started then, the upgrade ends with the unit's agent serving.
// WEI_UPGRADE_RUNS sets the number of boots.
func TestPodmanUpgradeWhileBooting(t *testing.T) {
	name := systemdContainer(t, "upgrade")
	runs := envInt("WEI_UPGRADE_RUNS", 10)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	pe := podmanExec{}
	copts := WithClientOptions(Options{CallTimeout: 10 * time.Second})
	old := oldAgent(t)
	oldMgr := NewManager(pe, WithBinary(func() ([]byte, error) { return old, nil }), copts)
	bad, strays := 0, 0
	for i := 0; i < runs; i++ {
		if _, _, err := oldMgr.Ensure(ctx, name); err != nil {
			t.Fatal(err)
		}
		sh(t, name, "systemctl stop wei-agent")
		if out, err := exec.Command("podman", "restart", "-t", "0", name).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		// the daemon's first exec, as early as the container takes one
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
			if exec.Command("podman", "exec", name, "sh", "-c", "timeout 20 "+api.InstallPath+" connect </dev/null >/dev/null 2>&1; true").Run() == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		waitBooted(name)
		stray := false
		if ok, _ := servedByTheUnit(name); !ok {
			stray = true
			strays++
		}
		// then the daemon, which asks again after a transient error
		mgr := NewManager(pe, WithBinary(func() ([]byte, error) { return binV2, nil }), copts)
		start := time.Now()
		var res *EnsureResult
		var err error
		for time.Since(start) < 120*time.Second {
			if _, res, err = mgr.Ensure(ctx, name); err == nil {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err != nil {
			bad++
			t.Errorf("run %d: %v", i, err)
			continue
		}
		info, ierr := mgr.Client(name).Info(ctx)
		ok, out := servedByTheUnit(name)
		good := ierr == nil && info.AgentVersion == "test-v2" && res.Info.ExeSHA256 == info.ExeSHA256 && ok
		if !good {
			bad++
		}
		t.Logf("run %d: stray before=%v, upgraded=%v after %v (installed=%v); %s", i, stray, good, time.Since(start).Round(time.Millisecond), res.Installed, out)
	}
	t.Logf("%d of %d boots had a stray old agent before the upgrade; %d upgrades failed", strays, runs, bad)
	if bad > 0 {
		t.Errorf("%d of %d upgrades left the old agent running", bad, runs)
	}
}

// With the current agent already in the box, the early connection of a boot
// waits for the service manager and does not start a copy of its own.
func TestPodmanConnectWhileBootingUsesTheUnit(t *testing.T) {
	name := systemdContainer(t, "earlyconnect")
	runs := envInt("WEI_UPGRADE_RUNS", 10)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	mgr := NewManager(podmanExec{}, WithBinary(func() ([]byte, error) { return binV2, nil }), WithClientOptions(Options{CallTimeout: 10 * time.Second}))
	if _, _, err := mgr.Ensure(ctx, name); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < runs; i++ {
		sh(t, name, "systemctl stop wei-agent")
		if out, err := exec.Command("podman", "restart", "-t", "0", name).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
			if exec.Command("podman", "exec", name, "sh", "-c", "timeout 30 "+api.InstallPath+" connect </dev/null >/dev/null 2>&1; true").Run() == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		waitBooted(name)
		if ok, out := servedByTheUnit(name); !ok {
			t.Errorf("run %d: the agent that serves is not the unit's: %s", i, out)
		}
	}
}
