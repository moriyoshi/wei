//go:build podman

package host

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// TestPodmanSystemd boots a Debian image with systemd as PID 1 (rootless
// podman, --systemd=always) to exercise the unit-based install path. The image
// localhost/wei-agent-test-systemd is built from
// testdata/systemd.Containerfile (systemd, sshd and sudo on debian:trixie) the
// first time it is missing.
func TestPodmanSystemd(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	name := containerPrefix + "systemd-" + rnd()
	podman(t, "run", "-d", "--name", name, "--systemd=always", "--cap-add", "NET_ADMIN", image)
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	for i := 0; i < 60; i++ {
		if out, _ := shOK(name, "systemctl is-system-running"); out == "running" || out == "degraded" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}

	pe := podmanExec{}
	mgr := NewManager(pe, WithBinary(func() ([]byte, error) { return binV1, nil }), WithClientOptions(Options{CallTimeout: 10 * time.Second}))
	cl, res, err := mgr.Ensure(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Installed || res.Info.Init != "systemd" {
		t.Fatalf("%+v", res)
	}
	if got := sh(t, name, "systemctl is-active wei-agent; systemctl is-enabled wei-agent; systemctl show -p KillMode --value wei-agent; systemctl show -p MainPID --value wei-agent"); !strings.HasPrefix(got, "active\nenabled\nprocess\n") {
		t.Fatalf("service state: %q", got)
	}

	rd, err := cl.Ready(ctx, api.ReadyQuery{Timeout: 10 * time.Second})
	if err != nil || !rd.Ready || rd.Boot.Init != "systemd" || (rd.Boot.State != "running" && rd.Boot.State != "degraded") {
		t.Fatalf("%v %+v", err, rd)
	}

	// sshd through systemd: started and enabled, and a real login works
	sh(t, name, "rm -f /tmp/k /tmp/k.pub; ssh-keygen -q -t ed25519 -N '' -f /tmp/k")
	pub := sh(t, name, "cat /tmp/k.pub")
	st, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant", Sudo: true, SSH: true, AuthorizedKeys: []string{pub}})
	if err != nil {
		t.Fatal(err)
	}
	if !st.SSH.Available || !st.SSH.Running || !st.SSH.Enabled || !st.Sudo.Configured || len(st.SSH.HostKeys) == 0 {
		t.Fatalf("%+v", st)
	}
	if out := sh(t, name, "ssh -i /tmp/k -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o BatchMode=yes vagrant@127.0.0.1 'sudo -n id -un' 2>&1 | tail -1"); out != "root" {
		t.Fatalf("ssh+sudo: %q", out)
	}

	// a systemctl restart (what `install` does for an upgrade) must not kill jobs
	if _, err := cl.StartJob(ctx, "sd", api.JobSpec{Script: "echo a; sleep 3; echo b"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	oldPID := sh(t, name, "systemctl show -p MainPID --value wei-agent")
	sh(t, name, "systemctl restart wei-agent")
	if newPID := sh(t, name, "systemctl show -p MainPID --value wei-agent"); newPID == oldPID {
		t.Fatalf("not restarted: %s", newPID)
	}
	var out strings.Builder
	j, err := cl.FollowJob(ctx, "sd", FollowOptions{IdleTimeout: 6 * time.Second}, func(ev api.JobEvent) error { out.Write(ev.Data); return nil })
	if err != nil || j.State != api.JobSucceeded || out.String() != "a\nb\n" {
		t.Fatalf("%v %+v %q", err, j, out.String())
	}

	// upgrade through Ensure (no job running): new hash, still enabled
	mgr2 := NewManager(pe, WithBinary(func() ([]byte, error) { return binV2, nil }), WithClientOptions(Options{CallTimeout: 10 * time.Second}))
	_, res, err = mgr2.Ensure(ctx, name)
	if err != nil || !res.Installed || res.Info.AgentVersion != "test-v2" {
		t.Fatalf("%v %+v", err, res)
	}
	// the runner of a job started now is in the unit's cgroup and survives a stop of the unit
	if _, err := cl.StartJob(ctx, "sd2", api.JobSpec{Script: "echo x; sleep 3; echo y"}); err != nil {
		t.Fatal(err)
	}
	sh(t, name, "systemctl stop wei-agent")
	time.Sleep(4 * time.Second)
	sh(t, name, "systemctl start wei-agent")
	out.Reset()
	j, err = mgr2.Client(name).FollowJob(ctx, "sd2", FollowOptions{IdleTimeout: 6 * time.Second}, func(ev api.JobEvent) error { out.Write(ev.Data); return nil })
	if err != nil || j.State != api.JobSucceeded || out.String() != "x\ny\n" {
		t.Fatalf("job across stop/start: %v %+v %q", err, j, out.String())
	}
}
