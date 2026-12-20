package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/client"
)

// The host target is for a machine where weid and Incus already
// run (the podman environment from the inside, a WSL distribution, a plain
// Debian). It drives the daemon by its socket and systemd.
//
// A real machine is not a test fixture, so the target refuses to run unless
// told that this machine may be used for tests (HostOptions.Allow, from
// --allow-host or WEI_E2E_ALLOW_HOST). Even then the scenarios only
// touch what they create: names carry e2e-<run id>, and the leak check says
// what was left. Two further things are off unless asked for, because they
// act on things the harness did not make: restarting the daemon, and wiping
// Incus (reset), which exists only in the podman environment.

// HostOptions configures the host target.
type HostOptions struct {
	// Allow: this machine may be used for tests.
	Allow bool
	// AllowDaemonControl: the daemon may be restarted and killed (systemctl).
	AllowDaemonControl bool
	Socket             string // default /run/wei/api.socket
	IncusSocket        string // default $INCUS_SOCKET or /var/lib/incus/unix.socket
	// CapsFile is the capability file the podman environment writes
	// (default /run/incus-test/caps.json when it exists).
	CapsFile string
	// EnvCtl is the script that resets the environment (default
	// /opt/incus-test/envctl when it exists).
	EnvCtl string
	// Marker is the file whose presence says "this is the throwaway environment".
	Marker string
	// Unit is the daemon's systemd unit.
	Unit string
}

const (
	hostAllowEnv   = "WEI_E2E_ALLOW_HOST"
	hostRestartEnv = "WEI_E2E_ALLOW_DAEMON_CONTROL"
)

// HostOptionsFromEnv fills the defaults and the environment variables in.
func HostOptionsFromEnv(o HostOptions) HostOptions {
	if !o.Allow {
		o.Allow = os.Getenv(hostAllowEnv) == "1"
	}
	if !o.AllowDaemonControl {
		o.AllowDaemonControl = os.Getenv(hostRestartEnv) == "1"
	}
	if o.Socket == "" {
		o.Socket = envOr("WEI_SOCKET", "/run/wei/api.socket")
	}
	if o.IncusSocket == "" {
		o.IncusSocket = envOr("INCUS_SOCKET", "/var/lib/incus/unix.socket")
	}
	if o.CapsFile == "" {
		o.CapsFile = envOr("INCUS_TEST_CAPS", "/run/incus-test/caps.json")
	}
	if o.EnvCtl == "" {
		o.EnvCtl = "/opt/incus-test/envctl"
	}
	if o.Marker == "" {
		o.Marker = "/run/incus-test/harness"
	}
	if o.Unit == "" {
		o.Unit = "weid"
	}
	return o
}

type hostTarget struct {
	o    HostOptions
	caps Caps
	// throwaway: the marker exists, so this is the test environment and
	// wiping it is allowed.
	throwaway bool
}

// NewHost returns the host target.
func NewHost(o HostOptions) Target {
	h := &hostTarget{o: HostOptionsFromEnv(o)}
	_, err := os.Stat(h.o.Marker)
	h.throwaway = err == nil
	return h
}

func (h *hostTarget) Name() string {
	if h.throwaway {
		return "podman"
	}
	return "host"
}

func (h *hostTarget) Kinds() []string {
	if h.throwaway {
		return []string{"podman", "host"}
	}
	return []string{"host"}
}
func (h *hostTarget) Socket() string      { return h.o.Socket }
func (h *hostTarget) IncusSocket() string { return h.o.IncusSocket }
func (h *hostTarget) Caps() Caps          { return h.caps }

func (h *hostTarget) Preflight(ctx context.Context) []Check {
	var out []Check
	add := func(name string, ok bool, detail string) {
		out = append(out, Check{Name: name, OK: ok, Detail: detail})
	}
	_, marker := os.Stat(h.o.Marker)
	if marker == nil {
		add("this machine may be used for tests", true, "it is the throwaway test environment ("+h.o.Marker+" exists)")
	} else {
		add("this machine may be used for tests", h.o.Allow,
			"the host target runs against the machine's own daemon and Incus; say that is fine with --allow-host or "+hostAllowEnv+"=1 (nothing is wiped; scenarios only touch what they create)")
	}
	if marker == nil {
		// The throwaway environment sets Incus and the daemon up itself, at
		// the start of the run.
		_, err := os.Stat(h.o.EnvCtl)
		add("envctl", err == nil, errDetail(err, h.o.EnvCtl))
		return out
	}
	_, err := os.Stat(h.o.Socket)
	add("daemon socket "+h.o.Socket, err == nil, errDetail(err, "exists"))
	c := client.NewUnix(h.o.Socket)
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	srv, err := c.Server(cctx)
	switch {
	case err != nil:
		add("daemon answers", false, err.Error())
	case !srv.Host.IncusReady:
		add("Incus is ready", false, srv.Host.IncusError)
	default:
		add("daemon answers", true, "weid "+srv.Version+", Incus "+srv.Host.IncusVersion)
	}
	_, err = exec.LookPath("incus")
	add("incus command", err == nil, errDetail(err, "found"))
	_, err = os.Stat(h.o.IncusSocket)
	add("Incus socket "+h.o.IncusSocket, err == nil, errDetail(err, "exists"))
	return out
}

func errDetail(err error, ok string) string {
	if err != nil {
		return err.Error()
	}
	return ok
}

func (h *hostTarget) Setup(ctx context.Context) error {
	_, marker := os.Stat(h.o.Marker)
	h.throwaway = marker == nil
	if !h.throwaway && !h.o.Allow {
		return fmt.Errorf("refusing to use this machine for tests: it is not the throwaway test environment, and --allow-host (or %s=1) was not given", hostAllowEnv)
	}
	if h.throwaway {
		// The environment boots with Incus and the daemon not yet set up
		// (they are set up by the reset); start every run from the default
		// state, whatever an earlier run left.
		if _, err := os.Stat(h.o.EnvCtl); err != nil {
			return fmt.Errorf("the test environment has no %s: %v", h.o.EnvCtl, err)
		}
		if err := h.Reset(ctx, DefaultReset); err != nil {
			return fmt.Errorf("setting the environment up: %w", err)
		}
	}
	if err := h.waitReady(ctx, 2*time.Minute); err != nil {
		return err
	}
	h.caps = h.detect(ctx)
	return nil
}

func (h *hostTarget) Teardown(ctx context.Context) error { return nil }

func (h *hostTarget) waitAnswer(ctx context.Context, d time.Duration) error {
	c := client.NewUnix(h.o.Socket)
	deadline := time.Now().Add(d)
	for {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := c.Server(cctx)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the daemon does not answer after %s: %v", d, err)
		}
		if err := sleepCtx(ctx, 500*time.Millisecond); err != nil {
			return err
		}
	}
}

func (h *hostTarget) waitReady(ctx context.Context, d time.Duration) error {
	c := client.NewUnix(h.o.Socket)
	deadline := time.Now().Add(d)
	last := ""
	for {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		s, err := c.Server(cctx)
		cancel()
		switch {
		case err != nil:
			last = err.Error()
		case !s.Host.IncusReady:
			last = "Incus is not ready: " + s.Host.IncusError
		default:
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the daemon is not ready after %s: %s", d, last)
		}
		if err := sleepCtx(ctx, 500*time.Millisecond); err != nil {
			return err
		}
	}
}

// fileCaps reads the capability file of the podman environment.
func (h *hostTarget) fileCaps() map[string]Cap {
	b, err := os.ReadFile(h.o.CapsFile)
	if err != nil {
		return nil
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	out := map[string]Cap{}
	for k, v := range raw {
		var c Cap
		if json.Unmarshal(v, &c) == nil {
			out[k] = c
		}
	}
	return out
}

func (h *hostTarget) detect(ctx context.Context) Caps {
	caps := Caps{}
	file := h.fileCaps()
	from := func(name, key string, probe func() Cap) {
		if c, ok := file[key]; ok {
			caps[name] = c
			return
		}
		caps[name] = probe()
	}
	caps[CapIncus] = Cap{OK: true}
	from(CapUnprivileged, "unprivileged", func() Cap {
		// A normal Incus host: incusd allocates ranges from /etc/subuid.
		b, err := os.ReadFile("/etc/subuid")
		if err != nil {
			return Cap{Reason: "cannot read /etc/subuid: " + err.Error()}
		}
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Split(strings.TrimSpace(line), ":")
			if len(f) == 3 && f[0] == "root" {
				if n, _ := strconv.Atoi(f[2]); n >= 65536 {
					return Cap{OK: true}
				}
			}
		}
		return Cap{Reason: "root has fewer than 65536 subordinate IDs in /etc/subuid"}
	})
	from(CapVM, "vm", func() Cap {
		for _, dev := range []string{"/dev/kvm", "/dev/vhost-vsock"} {
			f, err := os.OpenFile(dev, os.O_RDWR, 0)
			if err != nil {
				return Cap{Reason: dev + ": " + err.Error()}
			}
			f.Close()
		}
		return Cap{OK: true}
	})
	from(CapBtrfs, "btrfs", func() Cap {
		b, _ := os.ReadFile("/proc/filesystems")
		if !strings.Contains(string(b), "btrfs") {
			return Cap{Reason: "the kernel has no btrfs"}
		}
		if _, err := exec.LookPath("mkfs.btrfs"); err != nil {
			return Cap{Reason: "mkfs.btrfs is not installed"}
		}
		if os.Geteuid() != 0 {
			return Cap{Reason: "making and mounting a btrfs needs root"}
		}
		return Cap{OK: true}
	})
	from(CapCPUSet, "cpuset", func() Cap {
		// Incus gives a container a cgroup under the one its daemon runs in, with the controllers that cgroup passes on. The test is the
		// root of the cgroup tree this process sees: its children can have cpuset only when the root lists it for them.
		b, err := os.ReadFile("/sys/fs/cgroup/cgroup.subtree_control")
		if err != nil {
			return Cap{Reason: "cannot read the cgroup tree (cgroup v2 is needed): " + err.Error()}
		}
		for _, c := range strings.Fields(string(b)) {
			if c == "cpuset" {
				return Cap{OK: true}
			}
		}
		return Cap{Reason: "the cgroup tree passes on " + strings.TrimSpace(string(b)) + " but not cpuset, which k3s's kubelet needs (a systemd user session delegates cpu, memory and pids only: run the host target as root, or in a distribution that delegates cpuset)"}
	})
	from(CapInternet, "internet", func() Cap {
		cl := &http.Client{Timeout: 8 * time.Second}
		resp, err := cl.Head("https://images.linuxcontainers.org/")
		if err != nil {
			return Cap{Reason: "images.linuxcontainers.org is not reachable: " + err.Error()}
		}
		resp.Body.Close()
		return Cap{OK: true}
	})
	from(CapWindowsImage, "windows-image", func() Cap {
		if strings.TrimSpace(os.Getenv(WindowsImageEnv)) == "" {
			return Cap{Reason: "no Windows image is named (set " + WindowsImageEnv + " to the alias of one in this Incus)"}
		}
		return Cap{OK: true}
	})
	from(CapTailnet, "tailnet", func() Cap { return tailnetCap() })
	from(CapTailnetReal, "tailnet-real", func() Cap { return tailnetRealCap() })
	from(CapEgress, "egress", func() Cap { return egressCap() })
	from(CapSSHAgent, "ssh-agent", func() Cap { return sshAgentCap() })
	from(CapWindowsISO, "windows-iso", func() Cap {
		p := strings.TrimSpace(os.Getenv(WindowsISOEnv))
		if p == "" {
			return Cap{Reason: "no Windows installation ISO is named (set " + WindowsISOEnv + " to a file of this machine; the scenarios that use it take about half an hour)"}
		}
		if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
			return Cap{Reason: WindowsISOEnv + " is " + p + ", which is not a file that can be read"}
		}
		return Cap{OK: true}
	})
	// Wiping Incus is for the throwaway environment only.
	_, envctl := os.Stat(h.o.EnvCtl)
	if h.throwaway && envctl == nil {
		caps[CapReset] = Cap{OK: true}
		caps[CapDaemonConfig] = Cap{OK: true}
		caps[CapOSAPI] = Cap{OK: true}
	} else {
		why := "this is not the throwaway test environment (" + h.o.Marker + " is missing), so Incus may not be wiped"
		caps[CapReset] = Cap{Reason: why}
		caps[CapDaemonConfig] = Cap{Reason: why + ", so the daemon's configuration may not be replaced"}
		// Not switched on by the scenario, but there if the machine's daemon serves it: scenarios that only
		// use the API can run (see lib/https.star).
		if res, err := runLocal(ctx, h.env(), "incus query /os/1.0 >/dev/null 2>&1"); err == nil && res.Code == 0 {
			caps[CapOSAPI] = Cap{OK: true}
		} else {
			caps[CapOSAPI] = Cap{Reason: "the machine's daemon doesn't serve the IncusOS API (incusos_api: true), and switching it on needs reset and daemon-config: " + why}
		}
	}
	switch {
	case !h.throwaway && !h.o.AllowDaemonControl:
		caps[CapDaemonControl] = Cap{Reason: "restarting the machine's daemon needs --allow-daemon-control (or " + hostRestartEnv + "=1)"}
	case os.Geteuid() != 0:
		caps[CapDaemonControl] = Cap{Reason: "restarting the daemon needs root"}
	default:
		if _, err := exec.LookPath("systemctl"); err != nil {
			caps[CapDaemonControl] = Cap{Reason: "systemctl is not available"}
		} else if res, _ := runLocal(ctx, nil, "systemctl cat "+h.o.Unit+" >/dev/null 2>&1"); res.Code != 0 {
			caps[CapDaemonControl] = Cap{Reason: "no systemd unit " + h.o.Unit}
		} else {
			caps[CapDaemonControl] = Cap{OK: true}
		}
	}
	return caps
}

func (h *hostTarget) env() []string {
	return []string{"INCUS_SOCKET=" + h.o.IncusSocket, "LC_ALL=C.UTF-8"}
}

func (h *hostTarget) RunHost(ctx context.Context, script string) (HostResult, error) {
	return runLocal(ctx, h.env(), script)
}

func (h *hostTarget) sysctl(ctx context.Context, args string) error {
	res, err := runLocal(ctx, h.env(), "systemctl "+args+" </dev/null")
	if err != nil {
		return err
	}
	if res.Code != 0 {
		return fmt.Errorf("systemctl %s: exit %d: %s", args, res.Code, strings.TrimSpace(res.Output))
	}
	return nil
}

func (h *hostTarget) DaemonRestart(ctx context.Context) error {
	if why := h.caps.Missing(CapDaemonControl); why != "" && h.caps != nil {
		return errors.New(why)
	}
	if err := h.sysctl(ctx, "restart "+h.o.Unit); err != nil {
		return err
	}
	return h.waitReady(ctx, 2*time.Minute)
}

func (h *hostTarget) DaemonStop(ctx context.Context) error {
	if why := h.caps.Missing(CapDaemonControl); why != "" && h.caps != nil {
		return errors.New(why)
	}
	return h.sysctl(ctx, "stop "+h.o.Unit)
}

func (h *hostTarget) DaemonStart(ctx context.Context) error {
	if why := h.caps.Missing(CapDaemonControl); why != "" && h.caps != nil {
		return errors.New(why)
	}
	if err := h.sysctl(ctx, "start "+h.o.Unit); err != nil {
		return err
	}
	return h.waitReady(ctx, 2*time.Minute)
}

func (h *hostTarget) DaemonKill(ctx context.Context) error {
	if why := h.caps.Missing(CapDaemonControl); why != "" && h.caps != nil {
		return errors.New(why)
	}
	if err := h.sysctl(ctx, "kill -s KILL "+h.o.Unit); err != nil {
		return err
	}
	// Restart=on-failure brings it back after RestartSec.
	if err := sleepCtx(ctx, time.Second); err != nil {
		return err
	}
	return h.waitReady(ctx, 2*time.Minute)
}

func (h *hostTarget) DaemonPID(ctx context.Context) (int, error) {
	res, err := runLocal(ctx, h.env(), "systemctl show -p MainPID --value "+h.o.Unit)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(res.Output))
}

func (h *hostTarget) DaemonConfig(ctx context.Context, yaml string) error {
	if !h.throwaway {
		return errors.New("the daemon's configuration may only be replaced in the throwaway test environment")
	}
	if err := os.MkdirAll("/etc/wei", 0o755); err != nil {
		return err
	}
	if err := os.WriteFile("/etc/wei/config.yaml", []byte(yaml), 0o644); err != nil {
		return err
	}
	// A configuration under test may never become ready (bootstrap without
	// btrfs): the daemon answering is all that is waited for. wait_ready()
	// is how a scenario waits for Incus.
	// A scenario that changes the configuration many times (the policy ones do) would otherwise meet systemd's limit on starts in a short
	// time ("start of the service was attempted too often"): the throwaway environment's unit is ours to reset.
	_ = h.sysctl(ctx, "reset-failed "+h.o.Unit)
	if err := h.sysctl(ctx, "restart "+h.o.Unit); err != nil {
		return err
	}
	return h.waitAnswer(ctx, 2*time.Minute)
}

func (h *hostTarget) DaemonLog(ctx context.Context, since time.Time) (string, error) {
	cmd := "journalctl -u " + h.o.Unit + " --no-pager -o short-iso"
	if !since.IsZero() {
		cmd += fmt.Sprintf(" --since @%d", since.Unix())
	}
	res, err := runLocal(ctx, h.env(), cmd+" 2>&1 </dev/null")
	if err != nil {
		return "", err
	}
	return res.Output, nil
}

func (h *hostTarget) Reset(ctx context.Context, o ResetOptions) error {
	if !h.throwaway {
		return errors.New("wiping Incus is allowed only in the throwaway test environment")
	}
	args := []string{h.o.EnvCtl, "reset", "--pool", o.Pool, "--network", yesNo(o.Network), "--profile", "full"}
	if o.EmptyProfile {
		args[len(args)-1] = "empty"
	}
	if o.HTTPS != "" {
		args = append(args, "--https", o.HTTPS) // "none" turns it off; empty keeps envctl's default
	}
	args = append(args, "--privileged", orDefault(o.Privileged, "auto"))
	if o.BtrfsMount {
		args = append(args, "--btrfs-mount", "yes")
	}
	if o.NoDaemon {
		args = append(args, "--start-daemon", "no")
	}
	script := shJoin(args)
	if o.DaemonConfig != "" {
		args = append(args, "--daemon-config", "-")
		script = shJoin(args) + " <<'E2E_DAEMON_CONFIG'\n" + o.DaemonConfig + "\nE2E_DAEMON_CONFIG\n"
	} else {
		script += " </dev/null"
	}
	res, err := runLocal(ctx, h.env(), script)
	if err != nil {
		return err
	}
	if res.Code != 0 {
		return fmt.Errorf("envctl reset: exit %d\n%s", res.Code, strings.TrimSpace(res.Output))
	}
	switch {
	case o.NoDaemon:
		return nil
	case o.DaemonConfig != "":
		// A configuration under test may never become ready (bootstrap
		// without btrfs): answering is all that can be waited for.
		return h.waitAnswer(ctx, 3*time.Minute)
	}
	return h.waitReady(ctx, 3*time.Minute)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func (h *hostTarget) CollectLogs(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if log, err := h.DaemonLog(ctx, time.Time{}); err == nil {
		_ = os.WriteFile(dir+"/daemon.log", []byte(log), 0o644)
	}
	if _, err := os.Stat(h.o.EnvCtl); err == nil && h.throwaway {
		_, _ = runLocal(ctx, h.env(), shJoin([]string{h.o.EnvCtl, "logs", dir + "/envctl"})+" </dev/null")
	}
	return nil
}
