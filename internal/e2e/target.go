package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// KnownTargets are the names `targets(...)` and --target accept.
var KnownTargets = []string{"fake", "host", "podman"}

// Capabilities a scenario may require with requires(...). A target reports
// each as available or not, with the reason when not.
const (
	CapIncus         = "incus"          // a real Incus engine behind the daemon (not the fake)
	CapUnprivileged  = "unprivileged"   // unprivileged containers can run (enough subordinate IDs)
	CapVM            = "vm"             // KVM and vsock are usable
	CapBtrfs         = "btrfs"          // a btrfs filesystem can be made and mounted
	CapCPUSet        = "cpuset"         // the cgroup the machines run in has the cpuset controller (k3s's kubelet needs it in an unprivileged container)
	CapInternet      = "internet"       // image servers are reachable
	CapReset         = "reset"          // Incus and the daemon can be wiped and set up again
	CapDaemonControl = "daemon-control" // the daemon can be restarted and killed
	CapDaemonConfig  = "daemon-config"  // the daemon's configuration can be rewritten
	CapOSAPI         = "osapi"          // the IncusOS API can be switched on (needs reset and daemon-config)
	CapTailnet       = "tailnet"        // a simulated tailnet can run: root, a network namespace, the host program
	CapSSHAgent      = "ssh-agent"      // the ssh-agent scenarios can run: a real ssh-agent with generated keys, and python3 as the program in the machine
	CapEgress        = "egress"         // the egress scenarios can run: python3 plays a program in the machine, and the daemon has the test seam
	CapTailnetReal   = "tailnet-real"   // the person named a file with an auth key (WEI_E2E_TAILNET_KEYFILE): scenarios may use their REAL tailnet
	CapWindowsImage  = "windows-image"  // a Windows image of the target's Incus is named (WindowsImageEnv)
	CapWindowsISO    = "windows-iso"    // a Windows installation ISO of the runner is named (WindowsISOEnv); off by default
)

// WindowsISOEnv names a Windows installation ISO (a file of the machine that runs the scenarios): the scenarios
// of the capability windows-iso make a box from it through the real daemon, which takes about 25 minutes and
// downloads the virtio drivers and WinFsp (about 800 MB) unless they are cached in the daemon's drivers folder.
const WindowsISOEnv = "WEI_TEST_WINDOWS_ISO"

// WindowsImageEnv names the alias (or fingerprint) of a Windows image that is already in the target's Incus: one with
// image.os=windows, requirements.cdrom_agent=true and requirements.secureboot=false. The run cannot make one.
const WindowsImageEnv = "WEI_E2E_WINDOWS_IMAGE"

// WindowsMemoryEnv sets the memory of the Windows virtual machine, in MiB. The default is 2048: 2816 or more crashes
// the firmware on AMD under WSL.
const WindowsMemoryEnv = "WEI_E2E_WINDOWS_MEMORY_MIB"

// KnownCaps lists every capability name.
var KnownCaps = []string{CapBrowser, CapIncus, CapUnprivileged, CapVM, CapBtrfs, CapCPUSet, CapInternet, CapReset, CapDaemonControl, CapDaemonConfig, CapOSAPI, CapWindowsImage, CapWindowsISO, CapTailnet, CapTailnetReal, CapEgress, CapSSHAgent}

// Cap is one capability: whether it is there and, if not, why.
type Cap struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// Caps is what a target can do.
type Caps map[string]Cap

// Missing returns the reason a capability is unavailable, or "" if it is there.
func (c Caps) Missing(name string) string {
	v, ok := c[name]
	switch {
	case ok && v.OK:
		return ""
	case ok && v.Reason != "":
		return v.Reason
	}
	return "this target does not provide it"
}

// Check is one line of a preflight report.
type Check struct {
	Name   string
	OK     bool
	Detail string
}

// DefaultReset is the state scenarios start from: a directory pool, the
// bridge, a full default profile, the daemon with its default configuration.
var DefaultReset = ResetOptions{Pool: "dir", Network: true, Privileged: "auto"}

// ResetOptions is how a scenario asks for a fresh Incus (see env_reset). The
// names follow test/incus/guest/envctl.
type ResetOptions struct {
	Pool         string // dir, btrfs, none
	Network      bool
	EmptyProfile bool
	HTTPS        string // address, or "none"
	DaemonConfig string // contents of config.yaml; "" means no file
	Privileged   string // auto, yes, no
	BtrfsMount   bool
	NoDaemon     bool // leave the daemon stopped
}

// World is the part of the machine that scenarios could leave things behind
// in. Two worlds, before and after a scenario, are compared by Leaks.
type World struct {
	Instances    []string // every Incus instance
	Networks     []string // private networks the daemon made (user.wei.managed)
	Aliases      []string // box image aliases (the cache of remote images is left out)
	Environments []string // environments the daemon knows
	Operations   []string // operations that are still running
}

// Target is where scenarios run against.
type Target interface {
	// Name is what TARGET is in a scenario: fake, host, or podman for the
	// throwaway environment. Kinds are the names a scenario's targets(...)
	// may use to select this target: a podman target is also a host.
	Name() string
	Kinds() []string
	// Preflight reports what this target needs and whether it has it, without
	// changing anything.
	Preflight(ctx context.Context) []Check
	// Setup makes the target ready. Teardown undoes exactly what Setup did.
	Setup(ctx context.Context) error
	Teardown(ctx context.Context) error
	// Caps says what scenarios may rely on. Valid after Setup.
	Caps() Caps
	// Socket is the provisioning API's Unix socket.
	Socket() string
	// IncusSocket is incusd's socket ("" with no real Incus).
	IncusSocket() string
	// RunHost runs a shell script on the machine the daemon runs on.
	RunHost(ctx context.Context, script string) (HostResult, error)
	// DaemonRestart restarts the daemon cleanly; DaemonKill kills it with
	// SIGKILL and lets its supervisor (systemd, or the fake target) bring it
	// back. Both return once the daemon answers again.
	DaemonRestart(ctx context.Context) error
	DaemonKill(ctx context.Context) error
	// DaemonStop stops the daemon cleanly and returns when it has stopped;
	// DaemonStart starts it and returns once it answers. Between them nothing
	// answers, and a supervisor that restarts a daemon that died does not
	// bring it back.
	DaemonStop(ctx context.Context) error
	DaemonStart(ctx context.Context) error
	DaemonPID(ctx context.Context) (int, error)
	// DaemonConfig replaces the daemon's config.yaml and restarts it.
	DaemonConfig(ctx context.Context, yaml string) error
	// DaemonLog returns the daemon's log since a time.
	DaemonLog(ctx context.Context, since time.Time) (string, error)
	// Reset wipes Incus and the daemon's state and sets both up as asked.
	Reset(ctx context.Context, o ResetOptions) error
	// CollectLogs copies whatever helps to understand a failure into dir.
	CollectLogs(ctx context.Context, dir string) error
}

// HostResult is the outcome of a host command.
type HostResult struct {
	Code   int
	Output string // stdout and stderr together
}

// runLocal runs a bash script on this machine with a time limit, stdin closed
// (an incus command given a script's stdin eats the script).
func runLocal(ctx context.Context, env []string, script string) (HostResult, error) {
	cmd := exec.CommandContext(ctx, "bash", "-c", script)
	cmd.Env = append(os.Environ(), env...)
	// A process group of its own, killed as a whole at the deadline: a script
	// that starts children must not leave them running after a timeout.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	res := HostResult{Output: buf.String()}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.Code = ee.ExitCode()
		err = nil
	case ctx.Err() != nil:
		return res, fmt.Errorf("timed out or cancelled: %w", ctx.Err())
	default:
		return res, err
	}
	return res, err
}

// lineLog is a daemon log kept with the time each line arrived.
type lineLog struct {
	mu    sync.Mutex
	lines []loggedLine
	part  string
}

type loggedLine struct {
	at   time.Time
	text string
}

func (l *lineLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	data := l.part + string(p)
	parts := strings.Split(data, "\n")
	l.part = parts[len(parts)-1]
	now := time.Now()
	for _, s := range parts[:len(parts)-1] {
		l.lines = append(l.lines, loggedLine{now, s})
	}
	return len(p), nil
}

func (l *lineLog) since(t time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for _, ln := range l.lines {
		if !ln.at.Before(t) {
			b.WriteString(ln.text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// diffSets returns the strings in after that are not in before.
func diffSets(before, after []string) []string {
	have := map[string]bool{}
	for _, s := range before {
		have[s] = true
	}
	var out []string
	for _, s := range after {
		if !have[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Leaks compares two worlds. added are things that exist now and didn't
// before (a leak); removed are things that existed before and are gone (the
// scenario deleted what it did not create).
func Leaks(before, after World) (added, removed []string) {
	add := func(kind string, b, a []string) {
		for _, s := range diffSets(b, a) {
			added = append(added, kind+" "+s)
		}
		for _, s := range diffSets(a, b) {
			removed = append(removed, kind+" "+s)
		}
	}
	add("instance", before.Instances, after.Instances)
	add("network", before.Networks, after.Networks)
	add("image alias", before.Aliases, after.Aliases)
	add("environment", before.Environments, after.Environments)
	add("running operation", before.Operations, after.Operations)
	return added, removed
}
