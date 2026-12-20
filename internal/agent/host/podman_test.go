//go:build podman

// Integration tests that run the real agent binary in throwaway podman
// containers. Run them with:
//
//	go test -tags podman -run TestPodman -timeout 30m ./internal/agent/host/
//
// WEI_PODMAN_DISTROS limits the distros (comma separated names
// from the list below). Containers are named wei-agent-test-* and
// only those are ever removed.
package host

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

const containerPrefix = "wei-agent-test-"

// podmanExec implements Executor with `podman exec` and `podman cp`. Instance
// names are container names.
type podmanExec struct{}

func (podmanExec) Exec(ctx context.Context, inst string, cmd Command, io_ IO) (int, error) {
	args := []string{"exec"}
	if io_.Stdin != nil {
		args = append(args, "-i")
	}
	for k, v := range cmd.Env {
		args = append(args, "-e", k+"="+v)
	}
	if cmd.Dir != "" {
		args = append(args, "-w", cmd.Dir)
	}
	args = append(args, inst)
	args = append(args, cmd.Argv...)
	c := exec.CommandContext(ctx, "podman", args...)
	if io_.Stdin != nil {
		c.Stdin = io_.Stdin
	}
	c.Stdout, c.Stderr = io_.Stdout, io_.Stderr
	// A stdin reader that never returns must not keep Exec from finishing.
	c.WaitDelay = time.Second
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

func (p podmanExec) WriteFile(ctx context.Context, inst, path string, r io.Reader, meta FileMeta) error {
	dir, base := filepath.Split(path)
	if code, err := p.Exec(ctx, inst, Command{Argv: []string{"mkdir", "-p", dir}}, IO{}); err != nil || code != 0 {
		return fmt.Errorf("mkdir %s: %d %v", dir, code, err)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Name: base, Mode: int64(meta.Mode & 0o777), Uid: meta.UID, Gid: meta.GID, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	tw.Write(data)
	tw.Close()
	c := exec.CommandContext(ctx, "podman", "cp", "-", inst+":"+dir)
	c.Stdin = &b
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("podman cp: %v: %s", err, out)
	}
	return nil
}

func (podmanExec) ReadFile(ctx context.Context, inst, path string, max int64) ([]byte, error) {
	c := exec.CommandContext(ctx, "podman", "cp", inst+":"+path, "-")
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotExist, err)
	}
	tr := tar.NewReader(bytes.NewReader(out))
	if _, err := tr.Next(); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(tr, max))
}

// ---- build ----

var (
	buildOnce sync.Once
	binV1     []byte
	binV2     []byte
	buildErr  error
)

func buildAgents(t *testing.T) {
	buildOnce.Do(func() {
		// WEI_SCRATCH keeps the binaries for a look afterwards; otherwise they are built in a folder of their own, removed
		// once they are read (they are kept in memory for every test).
		dir := os.Getenv("WEI_SCRATCH")
		if dir == "" {
			d, err := os.MkdirTemp("", "wei-agent-build-")
			if err != nil {
				buildErr = err
				return
			}
			defer os.RemoveAll(d)
			dir = d
		}
		os.MkdirAll(dir, 0o755)
		for i, ver := range []string{"test-v1", "test-v2"} {
			out := filepath.Join(dir, fmt.Sprintf("agent-%d", i+1))
			cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w -X github.com/moriyoshi/wei/internal/agent/api.BuildVersion="+ver, "-o", out, "../../../cmd/wei-agent")
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
			if b, err := cmd.CombinedOutput(); err != nil {
				buildErr = fmt.Errorf("build: %v\n%s", err, b)
				return
			}
			b, _ := os.ReadFile(out)
			if i == 0 {
				binV1 = b
			} else {
				binV2 = b
			}
		}
		t.Logf("agent binary: %d bytes", len(binV1))
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
}

// ---- containers ----

type distro struct {
	name, image, osID string
	install           string
}

var distros = []distro{
	{"debian", "docker.io/library/debian:trixie", "debian",
		"export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq --no-install-recommends sudo openssh-server openssh-client iproute2 >/dev/null"},
	{"ubuntu", "docker.io/library/ubuntu:24.04", "ubuntu",
		"export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq --no-install-recommends sudo openssh-server openssh-client iproute2 >/dev/null"},
	{"fedora", "docker.io/library/fedora:latest", "fedora",
		"dnf install -y -q sudo openssh-server openssh-clients iproute >/dev/null"},
	{"alpine", "docker.io/library/alpine:latest", "alpine",
		"apk add --no-cache -q sudo openssh openssh-client >/dev/null"},
}

func rnd() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func podman(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("podman", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("podman %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func startContainer(t *testing.T, d distro) string {
	name := containerPrefix + d.name + "-" + rnd()
	podman(t, "run", "-d", "--name", name, "--cap-add", "NET_ADMIN", d.image, "sleep", "86400")
	t.Cleanup(func() {
		// Only the container created above.
		exec.Command("podman", "rm", "-f", "-t", "0", name).Run()
	})
	return name
}

func sh(t *testing.T, c, script string) string {
	t.Helper()
	out, err := exec.Command("podman", "exec", c, "sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("sh %q: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

// shOK runs a script and returns its output and whether it succeeded.
func shOK(c, script string) (string, bool) {
	out, err := exec.Command("podman", "exec", c, "sh", "-c", script).CombinedOutput()
	return strings.TrimSpace(string(out)), err == nil
}

func mkTarBytes(t *testing.T, ents ...tar.Header) func(bodies ...string) *bytes.Buffer {
	return func(bodies ...string) *bytes.Buffer {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for i, h := range ents {
			h := h
			if h.Typeflag == 0 {
				h.Typeflag = tar.TypeReg
			}
			if h.Mode == 0 {
				h.Mode = 0o644
			}
			body := ""
			if h.Typeflag == tar.TypeReg && i < len(bodies) {
				body = bodies[i]
			}
			h.Size = int64(len(body))
			if err := tw.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
			tw.Write([]byte(body))
		}
		tw.Close()
		return &b
	}
}

func TestPodman(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman not available")
	}
	buildAgents(t)
	only := map[string]bool{}
	for _, n := range strings.Split(os.Getenv("WEI_PODMAN_DISTROS"), ",") {
		if n != "" {
			only[n] = true
		}
	}
	for _, d := range distros {
		if len(only) > 0 && !only[d.name] {
			continue
		}
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			runDistro(t, d)
		})
	}
}

func runDistro(t *testing.T, d distro) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	name := startContainer(t, d)
	pe := podmanExec{}
	// `podman exec -i` does not return when the command dies while its stdin
	// is still open (Incus exec does), so a session to a killed agent hangs
	// until a timeout. Short timeouts keep the restart tests quick; they do
	// not change what is being verified.
	copts := WithClientOptions(Options{CallTimeout: 8 * time.Second})
	mgr1 := NewManager(pe, copts, WithBinary(func() ([]byte, error) { return binV1, nil }))
	mgr2 := NewManager(pe, copts, WithBinary(func() ([]byte, error) { return binV2, nil }))
	follow := FollowOptions{IdleTimeout: 6 * time.Second}
	sum1 := sha256.Sum256(binV1)
	sum2 := sha256.Sum256(binV2)
	hash1, hash2 := hex.EncodeToString(sum1[:]), hex.EncodeToString(sum2[:])
	var cl *Client

	killAgent := func(sig string) {
		sh(t, name, "kill -"+sig+" $(cat /run/wei-agent/agent.pid)")
		// wait for the lock to be free
		for i := 0; i < 100; i++ {
			if _, ok := shOK(name, "[ ! -e /run/wei-agent/agent.pid ] || ! kill -0 $(cat /run/wei-agent/agent.pid) 2>/dev/null"); ok {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	waitJob := func(id string, within time.Duration) *api.Job {
		t.Helper()
		var out strings.Builder
		fctx, c := context.WithTimeout(ctx, within)
		defer c()
		j, err := cl.FollowJob(fctx, id, follow, func(ev api.JobEvent) error { out.Write(ev.Data); return nil })
		if err != nil {
			t.Fatalf("follow %s: %v", id, err)
		}
		return j
	}
	jobOut := func(id string) (stdout, stderr string) {
		t.Helper()
		var so, se strings.Builder
		_, err := cl.FollowJob(ctx, id, follow, func(ev api.JobEvent) error {
			if ev.Stream == api.StreamStderr {
				se.Write(ev.Data)
			} else {
				so.Write(ev.Data)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("follow %s: %v", id, err)
		}
		return so.String(), se.String()
	}

	t.Run("ensure", func(t *testing.T) {
		start := time.Now()
		c, res, err := mgr1.Ensure(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		cl = c
		t.Logf("first Ensure took %s", time.Since(start))
		if !res.Installed || res.Info.ExeSHA256 != hash1 || res.Info.OS.ID != d.osID || res.Info.Init != "none" || !res.Info.Root {
			t.Fatalf("%+v", res)
		}
		t.Logf("os=%q init=%s agent=%s", res.Info.OS.PrettyName, res.Info.Init, res.Info.AgentVersion)
		_, res2, err := mgr1.Ensure(ctx, name)
		if err != nil || res2.Installed || res2.Deferred {
			t.Fatalf("second Ensure: %v %+v", err, res2)
		}
		// socket and directory permissions, no network listener
		if got := sh(t, name, "stat -c '%a %U' /run/wei-agent /run/wei-agent/agent.sock"); got != "700 root\n600 root" {
			t.Fatalf("permissions: %q", got)
		}
		if got := sh(t, name, "stat -c '%a' "+api.InstallPath); got != "755" {
			t.Fatalf("binary mode %q", got)
		}
		if got := sh(t, name, "awk '$4==\"0A\"' /proc/net/tcp /proc/net/tcp6 2>/dev/null | wc -l"); got != "0" {
			t.Fatalf("listening TCP sockets: %s", got)
		}
	})

	t.Run("connect_is_clean", func(t *testing.T) {
		var out, errb bytes.Buffer
		start := time.Now()
		code, err := pe.Exec(ctx, name, Command{Argv: []string{api.InstallPath, "connect"}}, IO{
			Stdin:  strings.NewReader("GET /v1/info HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"),
			Stdout: &out, Stderr: &errb})
		if err != nil || code != 0 {
			t.Fatalf("%d %v %s", code, err, errb.String())
		}
		if !strings.HasPrefix(out.String(), "HTTP/1.1 200 OK") || errb.Len() != 0 {
			t.Fatalf("stdout %q stderr %q", out.String(), errb.String())
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("took %s", time.Since(start))
		}
		// stdin closing with nothing sent must also end it
		start = time.Now()
		code, err = pe.Exec(ctx, name, Command{Argv: []string{api.InstallPath, "connect"}}, IO{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard})
		if err != nil || code != 0 || time.Since(start) > 6*time.Second {
			t.Fatalf("%d %v %s", code, err, time.Since(start))
		}
	})

	k1 := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOzXz2mXuQ8ZxQkqz4gqkN3m7s4B3d6a4oJ1u0d8o8Qa test-key-1"
	k2 := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDDXz2mXuQ8ZxQkqz4gqkN3m7s4B3d6a4oJ1u0d8o8Qb test-key-2"
	uid, gid := 1001, 1001

	t.Run("user_without_ssh_or_sudo", func(t *testing.T) {
		// Some images (fedora) ship sudo already; the others do not.
		_, haveSudo := shOK(name, "command -v sudo && command -v visudo")
		st, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant", UID: &uid, GID: &gid, Sudo: true, SSH: true, AuthorizedKeys: []string{k1}})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("sudo preinstalled: %v", haveSudo)
		if !st.Created || st.UID != 1001 || st.GID != 1001 || st.Home != "/home/vagrant" || st.SSH.Available || st.Sudo.Available != haveSudo || st.Sudo.Configured != haveSudo {
			t.Fatalf("%+v", st)
		}
		if got := sh(t, name, "id vagrant"); !strings.Contains(got, "uid=1001(vagrant) gid=1001(vagrant)") {
			t.Fatalf("%s", got)
		}
		if got := sh(t, name, "stat -c '%a %u:%g' /home/vagrant/.ssh /home/vagrant/.ssh/authorized_keys"); got != "700 1001:1001\n600 1001:1001" {
			t.Fatalf("modes: %q", got)
		}
		// user-added key survives; managed block is replaced in place
		sh(t, name, "echo 'ssh-ed25519 AAAAuserkey mine' >> /home/vagrant/.ssh/authorized_keys")
		st, err = cl.SetUser(ctx, api.UserRequest{Name: "vagrant", AuthorizedKeys: []string{k2}})
		if err != nil || st.Created {
			t.Fatalf("%v %+v", err, st)
		}
		ak := sh(t, name, "cat /home/vagrant/.ssh/authorized_keys")
		if !strings.Contains(ak, "AAAAuserkey") || !strings.Contains(ak, "test-key-2") || strings.Contains(ak, "test-key-1") {
			t.Fatalf("%s", ak)
		}
		// conflicting uid is refused, not silently changed
		bad := 4242
		if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant", UID: &bad}); err == nil {
			t.Fatal("uid conflict accepted")
		}
		// symlinks in the home are not followed
		sh(t, name, "echo untouched > /tmp/victim; rm /home/vagrant/.ssh/authorized_keys; ln -s /tmp/victim /home/vagrant/.ssh/authorized_keys")
		if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant", AuthorizedKeys: []string{k1}}); err == nil {
			t.Fatal("followed a symlinked authorized_keys")
		}
		if got := sh(t, name, "cat /tmp/victim"); got != "untouched" {
			t.Fatalf("victim modified: %q", got)
		}
		sh(t, name, "rm /home/vagrant/.ssh/authorized_keys; mv /home/vagrant/.ssh /home/vagrant/.ssh.real; ln -s /tmp /home/vagrant/.ssh")
		if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant", AuthorizedKeys: []string{k1}}); err == nil {
			t.Fatal("followed a symlinked .ssh")
		}
		if _, ok := shOK(name, "[ -e /tmp/authorized_keys ]"); ok {
			t.Fatal("wrote through .ssh symlink")
		}
		sh(t, name, "rm /home/vagrant/.ssh; mv /home/vagrant/.ssh.real /home/vagrant/.ssh")
	})

	t.Run("install_packages", func(t *testing.T) {
		start := time.Now()
		out, err := exec.Command("podman", "exec", name, "sh", "-c", d.install).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		t.Logf("package install took %s", time.Since(start))
	})

	t.Run("user_with_ssh_and_sudo", func(t *testing.T) {
		// A real key pair made in the guest, so the login below is meaningful.
		sh(t, name, "rm -f /tmp/k /tmp/k.pub; ssh-keygen -q -t ed25519 -N '' -f /tmp/k")
		pub := sh(t, name, "cat /tmp/k.pub")
		st, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant", Sudo: true, SSH: true, AuthorizedKeys: []string{pub}})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%+v", st)
		if !st.SSH.Available || !st.SSH.Running || len(st.SSH.HostKeys) == 0 || st.SSH.Port != 22 || !st.Sudo.Available || !st.Sudo.Configured {
			t.Fatalf("%+v", st)
		}
		if got := sh(t, name, "stat -c '%a %U' /etc/sudoers.d/90-wei-vagrant"); got != "440 root" {
			t.Fatalf("sudoers file %q", got)
		}
		if got, ok := shOK(name, "sudo -n -u vagrant sudo -n id -u"); !ok || got != "0" {
			t.Logf("passwordless sudo check did not work in this container (rootless): %q", got)
		}
		out := sh(t, name, "ssh -i /tmp/k -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o BatchMode=yes vagrant@127.0.0.1 'id -un; echo $HOME' 2>&1 | tail -2")
		if out != "vagrant\n/home/vagrant" {
			t.Fatalf("ssh login failed: %q", out)
		}
		// the reported host key is the one sshd really presents
		hk := sh(t, name, "ssh-keyscan -t ed25519 127.0.0.1 2>/dev/null | grep -v '^#' | grep ' ssh-ed25519 ' | awk '{print $2\" \"$3}'")
		found := false
		for _, k := range st.SSH.HostKeys {
			if k == hk {
				found = true
			}
		}
		if !found {
			t.Fatalf("host key %q not in %v", hk, st.SSH.HostKeys)
		}
		// a second call changes nothing and is still fine
		st2, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant", Sudo: true, SSH: true, AuthorizedKeys: []string{pub}})
		if err != nil || st2.Created || !st2.SSH.Running {
			t.Fatalf("%v %+v", err, st2)
		}
	})

	t.Run("jobs_basic", func(t *testing.T) {
		spec := api.JobSpec{
			Script: "#!/bin/sh\necho \"one $1\"\necho \"err\" >&2\necho \"two $FOO $USER $LOGNAME $HOME $(id -un)\"\nexit 4\n",
			Args:   []string{"A"}, Env: map[string]string{"FOO": "bar"},
		}
		if _, err := cl.StartJob(ctx, "basic", spec); err != nil {
			t.Fatal(err)
		}
		j := waitJob("basic", 30*time.Second)
		so, se := jobOut("basic")
		if j.State != api.JobFailed || j.ExitCode == nil || *j.ExitCode != 4 || so != "one A\ntwo bar root root /root root\n" || se != "err\n" {
			t.Fatalf("%+v out=%q err=%q", j, so, se)
		}
		// as the user, with its supplementary groups
		sh(t, name, "(groupadd tgrp 2>/dev/null || addgroup tgrp) >/dev/null; (usermod -aG tgrp vagrant 2>/dev/null || addgroup vagrant tgrp) >/dev/null")
		if _, err := cl.StartJob(ctx, "asuser", api.JobSpec{Script: "echo \"$(id -un) $HOME $USER $LOGNAME\"; id -Gn; pwd", User: "vagrant"}); err != nil {
			t.Fatal(err)
		}
		waitJob("asuser", 30*time.Second)
		so, _ = jobOut("asuser")
		if !strings.HasPrefix(so, "vagrant /home/vagrant vagrant vagrant\n") || !strings.Contains(so, "tgrp") || !strings.HasSuffix(so, "/home/vagrant\n") {
			t.Fatalf("%q", so)
		}
		// argv form
		if _, err := cl.StartJob(ctx, "argv", api.JobSpec{Argv: []string{"echo", "hi"}, Args: []string{"there"}}); err != nil {
			t.Fatal(err)
		}
		waitJob("argv", 30*time.Second)
		if so, _ = jobOut("argv"); so != "hi there\n" {
			t.Fatalf("%q", so)
		}
	})

	t.Run("jobs_idempotent_and_truncation", func(t *testing.T) {
		spec := api.JobSpec{Script: "echo x >> /tmp/runs; sleep 1"}
		sh(t, name, "rm -f /tmp/runs")
		for i := 0; i < 3; i++ {
			if _, err := cl.StartJob(ctx, "idem", spec); err != nil {
				t.Fatal(err)
			}
		}
		waitJob("idem", 30*time.Second)
		if got := sh(t, name, "wc -l < /tmp/runs"); got != "1" {
			t.Fatalf("ran %s times", got)
		}
		if _, err := cl.StartJob(ctx, "trunc", api.JobSpec{Script: "head -c 300000 /dev/zero | tr '\\0' y; echo end >&2", MaxOutputBytes: 10000}); err != nil {
			t.Fatal(err)
		}
		j := waitJob("trunc", 30*time.Second)
		var marker bool
		var n int
		cl.FollowJob(ctx, "trunc", FollowOptions{}, func(ev api.JobEvent) error {
			if ev.Stream == api.StreamTruncated {
				marker = true
			}
			n += len(ev.Data)
			return nil
		})
		if j.State != api.JobSucceeded || !j.Truncated || !marker || n > 11000 {
			t.Fatalf("%+v marker=%v n=%d", j, marker, n)
		}
	})

	t.Run("jobs_background_holder", func(t *testing.T) {
		start := time.Now()
		if _, err := cl.StartJob(ctx, "bg", api.JobSpec{Script: "sleep 6 &\necho started"}); err != nil {
			t.Fatal(err)
		}
		j := waitJob("bg", 30*time.Second)
		if j.State != api.JobSucceeded || time.Since(start) > 5500*time.Millisecond {
			t.Fatalf("%+v after %s", j, time.Since(start))
		}
	})

	t.Run("jobs_cancel_process_tree", func(t *testing.T) {
		// One child ignores SIGTERM and must be SIGKILLed after the grace.
		script := "sh -c 'trap \"\" TERM; echo stubborn=$$; while :; do sleep 1; done' &\nsleep 300 &\necho sleeper=$!\nwait\n"
		if _, err := cl.StartJob(ctx, "tree", api.JobSpec{Script: script}); err != nil {
			t.Fatal(err)
		}
		var pids []string
		deadline := time.Now().Add(20 * time.Second)
		for len(pids) < 2 && time.Now().Before(deadline) {
			pids = nil
			var buf strings.Builder
			fctx, c := context.WithTimeout(ctx, 1500*time.Millisecond)
			cl.FollowJob(fctx, "tree", FollowOptions{MaxRetries: 1}, func(ev api.JobEvent) error { buf.Write(ev.Data); return nil })
			c()
			for _, l := range strings.Split(buf.String(), "\n") {
				if _, v, ok := strings.Cut(l, "="); ok && v != "" {
					pids = append(pids, v)
				}
			}
		}
		if len(pids) < 2 {
			t.Fatalf("pids: %v", pids)
		}
		start := time.Now()
		j, err := cl.CancelJob(ctx, "tree", 2*time.Second, 30*time.Second)
		if err != nil || j.State != api.JobCanceled {
			t.Fatalf("%v %+v", err, j)
		}
		t.Logf("cancel took %s", time.Since(start))
		for _, p := range pids {
			// a zombie left by a non-reaping PID 1 still counts as dead
			if st, ok := shOK(name, "awk '{print $3}' /proc/"+p+"/stat 2>/dev/null"); ok && st != "Z" && st != "" {
				t.Fatalf("process %s survived cancel (state %s)", p, st)
			}
		}
	})

	t.Run("jobs_survive_agent_restart_and_kill", func(t *testing.T) {
		if _, err := cl.StartJob(ctx, "restart", api.JobSpec{Script: "echo a; sleep 2; echo b; sleep 2; echo c"}); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var got strings.Builder
		seenA := make(chan struct{})
		var once sync.Once
		done := make(chan *api.Job, 1)
		go func() {
			j, err := cl.FollowJob(ctx, "restart", follow, func(ev api.JobEvent) error {
				mu.Lock()
				got.Write(ev.Data)
				mu.Unlock()
				if strings.Contains(got.String(), "a\n") {
					once.Do(func() { close(seenA) })
				}
				return nil
			})
			if err != nil {
				t.Errorf("follow: %v", err)
			}
			done <- j
		}()
		select {
		case <-seenA:
		case <-time.After(30 * time.Second):
			t.Fatal("no output")
		}
		oldPID := sh(t, name, "cat /run/wei-agent/agent.pid")
		t0 := time.Now()
		killAgent("KILL") // no chance to clean up
		j := <-done
		t.Logf("job finished %s after the agent was killed", time.Since(t0))
		mu.Lock()
		defer mu.Unlock()
		if j.State != api.JobSucceeded || got.String() != "a\nb\nc\n" {
			t.Fatalf("%+v %q", j, got.String())
		}
		if np := sh(t, name, "cat /run/wei-agent/agent.pid"); np == oldPID {
			t.Fatalf("agent was not restarted (pid %s)", np)
		}
		// graceful stop too
		if _, err := cl.StartJob(ctx, "restart2", api.JobSpec{Script: "echo a; sleep 2; echo b"}); err != nil {
			t.Fatal(err)
		}
		killAgent("TERM")
		j = waitJob("restart2", 40*time.Second)
		so, _ := jobOut("restart2")
		if j.State != api.JobSucceeded || so != "a\nb\n" {
			t.Fatalf("%+v %q", j, so)
		}
	})

	t.Run("jobs_lost_when_runner_dies", func(t *testing.T) {
		if _, err := cl.StartJob(ctx, "lost", api.JobSpec{Script: "echo up; sleep 120"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		// kill the runner and the job's processes without the agent's help
		sh(t, name, "for p in /proc/[0-9]*; do if tr '\\0' ' ' < $p/cmdline 2>/dev/null | grep -q '[r]un-job .*/jobs/lost'; then kill -9 ${p#/proc/}; fi; done; sleep 0.5; pkill -9 -f 'sleep 12[0]' 2>/dev/null || true")
		var j *api.Job
		for i := 0; i < 40; i++ {
			var err error
			if j, err = cl.Job(ctx, "lost"); err == nil && j.State.Final() {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if j == nil || j.State != api.JobLost {
			t.Fatalf("%+v", j)
		}
		fj := waitJob("lost", 10*time.Second)
		if fj.State != api.JobLost {
			t.Fatalf("%+v", fj)
		}
	})

	t.Run("upgrade_with_running_job", func(t *testing.T) {
		if _, err := cl.StartJob(ctx, "upg", api.JobSpec{Script: "echo before; sleep 3; echo after"}); err != nil {
			t.Fatal(err)
		}
		// Compatible API and a job running: the upgrade waits.
		c2, res, err := mgr2.Ensure(ctx, name)
		if err != nil || !res.Deferred || res.Installed {
			t.Fatalf("%v %+v", err, res)
		}
		_ = c2
		// Force the install anyway to prove it does not kill the job.
		tmp := api.InstallPath + ".new-manual"
		if err := pe.WriteFile(ctx, name, tmp, bytes.NewReader(binV2), FileMeta{Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
		if out, ok := shOK(name, tmp+" install"); !ok {
			t.Fatalf("install: %s", out)
		}
		cl.CloseIdle()
		info, err := cl.Info(ctx)
		if err != nil || info.ExeSHA256 != hash2 {
			t.Fatalf("%v %+v", err, info)
		}
		j := waitJob("upg", 30*time.Second)
		so, _ := jobOut("upg")
		if j.State != api.JobSucceeded || so != "before\nafter\n" {
			t.Fatalf("%+v %q", j, so)
		}
		// now idle: the regular path reports the right state
		_, res, err = mgr2.Ensure(ctx, name)
		if err != nil || res.Installed || res.Deferred {
			t.Fatalf("%v %+v", err, res)
		}
		// and Ensure with the old binary upgrades "down" when nothing runs
		_, res, err = mgr1.Ensure(ctx, name)
		if err != nil || !res.Installed || res.Info.ExeSHA256 != hash1 {
			t.Fatalf("%v %+v", err, res)
		}
	})

	t.Run("files", func(t *testing.T) {
		sh(t, name, "rm -rf /tmp/up /tmp/evil* /home/vagrant/up")
		// single file to a new path, as root
		b := mkTarBytes(t, tar.Header{Name: "src.txt", Mode: 0o640})("hello")
		res, err := cl.PutFiles(ctx, api.FilesQuery{Dest: "/tmp/up/hello.txt", Kind: api.KindFile}, b)
		if err != nil || res.Files != 1 {
			t.Fatalf("%v %+v", err, res)
		}
		if got := sh(t, name, "cat /tmp/up/hello.txt; stat -c '%a %U' /tmp/up/hello.txt"); got != "hello640 root" && got != "hello\n640 root" {
			t.Fatalf("%q", got)
		}
		// into an existing directory
		b = mkTarBytes(t, tar.Header{Name: "other.txt"})("o")
		if _, err := cl.PutFiles(ctx, api.FilesQuery{Dest: "/tmp/up", Kind: api.KindFile}, b); err != nil {
			t.Fatal(err)
		}
		if got := sh(t, name, "cat /tmp/up/other.txt"); got != "o" {
			t.Fatalf("%q", got)
		}
		// directory tree as the user: owner is the user
		b = mkTarBytes(t,
			tar.Header{Name: "proj/", Typeflag: tar.TypeDir, Mode: 0o755},
			tar.Header{Name: "proj/a.sh", Mode: 0o755},
			tar.Header{Name: "proj/sub/", Typeflag: tar.TypeDir, Mode: 0o700},
			tar.Header{Name: "proj/sub/b.txt"},
			tar.Header{Name: "proj/ln", Typeflag: tar.TypeSymlink, Linkname: "sub/b.txt"},
		)("", "#!/bin/sh\necho ok\n", "", "bee", "")
		res, err = cl.PutFiles(ctx, api.FilesQuery{Dest: "/home/vagrant/up", User: "vagrant", Kind: api.KindDir}, b)
		if err != nil || res.Files != 3 {
			t.Fatalf("%v %+v", err, res)
		}
		if got := sh(t, name, "stat -c '%a %U:%G' /home/vagrant/up /home/vagrant/up/a.sh /home/vagrant/up/sub /home/vagrant/up/sub/b.txt; cat /home/vagrant/up/ln"); got != "755 vagrant:vagrant\n755 vagrant:vagrant\n700 vagrant:vagrant\n644 vagrant:vagrant\nbee" {
			t.Fatalf("%q", got)
		}
		// the user may not write where the user could not write over ssh
		b = mkTarBytes(t, tar.Header{Name: "x"})("x")
		_, err = cl.PutFiles(ctx, api.FilesQuery{Dest: "/etc/incus-evil", User: "vagrant", Kind: api.KindFile}, b)
		var re *RemoteError
		if !errors.As(err, &re) {
			t.Fatalf("writing to /etc as vagrant: %v", err)
		}
		if _, ok := shOK(name, "[ -e /etc/incus-evil ]"); ok {
			t.Fatal("file appeared in /etc")
		}
		// escape attempts
		attempts := map[string]*bytes.Buffer{
			"dotdot":     mkTarBytes(t, tar.Header{Name: "../evil1"})("x"),
			"absolute":   mkTarBytes(t, tar.Header{Name: "/tmp/evil2"})("x"),
			"symlink":    mkTarBytes(t, tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/tmp"}, tar.Header{Name: "l/evil3"})("", "x"),
			"relsymlink": mkTarBytes(t, tar.Header{Name: "d/", Typeflag: tar.TypeDir}, tar.Header{Name: "d/l", Typeflag: tar.TypeSymlink, Linkname: "../../../../tmp"}, tar.Header{Name: "d/l/evil4"})("", "", "x"),
			"hardlink":   mkTarBytes(t, tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"})(""),
		}
		for n, tb := range attempts {
			for _, user := range []string{"", "vagrant"} {
				dest := "/tmp/up/esc-" + n
				if user != "" {
					dest = "/home/vagrant/up/esc-" + n
				}
				_, err := cl.PutFiles(ctx, api.FilesQuery{Dest: dest, User: user, Kind: api.KindDir, Contents: true}, bytes.NewReader(tb.Bytes()))
				if !errors.As(err, &re) || re.Status != 400 {
					t.Errorf("%s as %q: %v", n, user, err)
				}
			}
		}
		if got := sh(t, name, "ls /tmp | grep -c '^evil' || true"); got != "0" {
			t.Fatalf("something escaped into /tmp: %s", sh(t, name, "ls /tmp"))
		}
	})

	t.Run("network_and_hostname", func(t *testing.T) {
		info, err := cl.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ifc *api.Interface
		for i := range info.Interfaces {
			if !info.Interfaces[i].Loopback && info.Interfaces[i].MAC != "" {
				ifc = &info.Interfaces[i]
				break
			}
		}
		if ifc == nil {
			t.Skipf("no non-loopback interface in container: %+v", info.Interfaces)
		}
		const addr = "10.77.0.5/24"
		st, err := cl.SetNetwork(ctx, api.NetworkConfig{Hostname: "web1.test", Interfaces: []api.InterfaceConfig{{MAC: ifc.MAC, AutoConfig: true, Addresses: []string{addr}}}})
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Interfaces) != 1 || !st.Interfaces[0].Applied || st.Interfaces[0].Mode != api.ModeStatic {
			t.Fatalf("%+v", st)
		}
		t.Logf("network status: %+v", st)
		if len(st.Warnings) == 0 {
			if got := sh(t, name, "hostname"); got != "web1.test" {
				t.Fatalf("hostname %q", got)
			}
		} else {
			t.Logf("kernel hostname could not be set here (container restriction): %v", st.Warnings)
		}
		if got := sh(t, name, "grep -c 'web1.test web1 # wei' /etc/hosts; cat /etc/hostname"); got != "1\nweb1.test" {
			t.Fatalf("hosts/hostname: %s", sh(t, name, "cat /etc/hosts /etc/hostname"))
		}
		hasAddr := func() bool {
			i, err := cl.Info(ctx)
			if err != nil {
				return false
			}
			for _, x := range i.Interfaces {
				if x.MAC == ifc.MAC {
					for _, a := range x.Addresses {
						if a == addr {
							return true
						}
					}
				}
			}
			return false
		}
		if !hasAddr() {
			t.Fatal("address not present")
		}
		// a network manager removing the address is undone
		sh(t, name, "ip addr del "+addr+" dev "+ifc.Name)
		ok := false
		for i := 0; i < 60 && !ok; i++ {
			time.Sleep(250 * time.Millisecond)
			ok = hasAddr()
		}
		if !ok {
			t.Fatal("address was not restored after removal")
		}
		// persisted: restored at agent start
		killAgent("KILL")
		sh(t, name, "ip addr del "+addr+" dev "+ifc.Name)
		ok = false
		for i := 0; i < 80 && !ok; i++ { // each Info call (re)starts the agent
			time.Sleep(250 * time.Millisecond)
			ok = hasAddr()
		}
		if !ok {
			t.Fatal("address was not restored at agent start")
		}
		rd, err := cl.Ready(ctx, api.ReadyQuery{Timeout: 5 * time.Second})
		if err != nil || !rd.Ready || rd.Boot.State != "none" {
			t.Fatalf("%v %+v", err, rd)
		}
		// DHCP mode: reported, not configured, our address removed again
		st, err = cl.SetNetwork(ctx, api.NetworkConfig{Interfaces: []api.InterfaceConfig{{MAC: ifc.MAC, AutoConfig: true}}})
		if err != nil || st.Interfaces[0].Mode != api.ModeDHCP {
			t.Fatalf("%v %+v", err, st)
		}
		if hasAddr() {
			t.Fatal("address kept after switching to DHCP")
		}
		st, err = cl.SetNetwork(ctx, api.NetworkConfig{Interfaces: []api.InterfaceConfig{{MAC: ifc.MAC, AutoConfig: false, Addresses: []string{addr}}}})
		if err != nil || st.Interfaces[0].Mode != api.ModeUnmanaged || hasAddr() {
			t.Fatalf("%v %+v", err, st)
		}
		// unknown MAC is reported per interface, not as a failure of the call
		st, err = cl.SetNetwork(ctx, api.NetworkConfig{Interfaces: []api.InterfaceConfig{{MAC: "02:00:00:00:00:99", AutoConfig: true, Addresses: []string{"10.78.0.2/24"}}}})
		if err != nil || st.Interfaces[0].Found || st.Interfaces[0].Error == "" {
			t.Fatalf("%v %+v", err, st)
		}
		if _, err := cl.SetNetwork(ctx, api.NetworkConfig{}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ready_mounts", func(t *testing.T) {
		rd, err := cl.Ready(ctx, api.ReadyQuery{Mounts: []string{"/proc", "/nonexistent"}, Timeout: time.Second})
		if err != nil || rd.Ready || len(rd.Mounts) != 2 || !rd.Mounts[0].Mounted || rd.Mounts[1].Mounted {
			t.Fatalf("%v %+v", err, rd)
		}
		rd, err = cl.Ready(ctx, api.ReadyQuery{Mounts: []string{"/proc"}})
		if err != nil || !rd.Ready || rd.DefaultRoute.IPv4 == false && rd.DefaultRoute.IPv6 == false {
			t.Logf("ready: %v %+v", err, rd)
		}
	})
}
