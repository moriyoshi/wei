package system

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	incusapi "github.com/lxc/incus/v7/shared/api"
	"github.com/lxc/incus/v7/shared/resources"
)

// NetSource lists network interfaces. The real one wraps package net.
type NetSource interface {
	Interfaces() ([]net.Interface, error)
	Addrs(net.Interface) ([]net.Addr, error)
}

type realNet struct{}

func (realNet) Interfaces() ([]net.Interface, error)      { return net.Interfaces() }
func (realNet) Addrs(i net.Interface) ([]net.Addr, error) { return i.Addrs() }

// Options configures a Host. Every field has a working default.
type Options struct {
	// Root is the filesystem prefix for /etc, /proc, /sys and /var, so tests can
	// use a fake tree. Default "/".
	Root string
	// Runner runs journalctl, ps and systemctl. Default: ExecRunner.
	Runner Runner
	// Net lists interfaces. Default: the real ones.
	Net NetSource
	// Resources reads CPU, memory, GPU and disk inventory. Default: Incus's own
	// reader (incus/v7/shared/resources), which is pure Go and needs no cgo.
	Resources func() (*incusapi.Resources, error)
	// Now returns the time. Default time.Now.
	Now func() time.Time
	// Version is this daemon's version, reported next to the OS facts.
	Version string
	Log     *slog.Logger
}

// Host reads facts about the machine we run on.
type Host struct {
	root      string
	runner    Runner
	net       NetSource
	resources func() (*incusapi.Resources, error)
	now       func() time.Time
	version   string
	log       *slog.Logger
}

// New returns a Host.
func New(o Options) *Host {
	h := &Host{root: o.Root, runner: o.Runner, net: o.Net, resources: o.Resources, now: o.Now,
		version: o.Version, log: o.Log}
	if h.root == "" {
		h.root = "/"
	}
	if h.runner == nil {
		h.runner = ExecRunner{}
	}
	if h.net == nil {
		h.net = realNet{}
	}
	if h.resources == nil {
		h.resources = resources.GetResources
	}
	if h.now == nil {
		h.now = time.Now
	}
	if h.log == nil {
		h.log = slog.New(slog.DiscardHandler)
	}
	return h
}

func (h *Host) path(p ...string) string { return filepath.Join(append([]string{h.root}, p...)...) }

func (h *Host) readTrim(p ...string) (string, error) {
	b, err := os.ReadFile(h.path(p...))
	return strings.TrimSpace(string(b)), err
}

// Release returns the host's os-release data.
func (h *Host) Release() (OSRelease, error) { return readOSRelease(h.root) }

// Hostname returns the kernel's hostname.
func (h *Host) Hostname() string {
	if s, err := h.readTrim("proc/sys/kernel/hostname"); err == nil && s != "" {
		return s
	}
	n, _ := os.Hostname()
	return n
}

// MachineID returns /etc/machine-id, or "" when there is none.
func (h *Host) MachineID() string {
	s, _ := h.readTrim("etc/machine-id")
	return s
}

// Uptime returns seconds since boot, or -1 when unknown.
func (h *Host) Uptime() int64 {
	s, err := h.readTrim("proc/uptime")
	if err != nil {
		return -1
	}
	f := strings.Fields(s)
	if len(f) == 0 {
		return -1
	}
	whole, _, _ := strings.Cut(f[0], ".")
	n, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// Kernel returns the kernel release, e.g. "6.6.87.2-microsoft-standard-WSL2".
func (h *Host) Kernel() string {
	s, _ := h.readTrim("proc/sys/kernel/osrelease")
	return s
}

// Environment is the "environment" object of GET /1.0.
type Environment struct {
	Hostname      string
	MachineID     string
	OSName        string
	OSVersion     string
	Kernel        string
	Uptime        int64
	SystemIsReady bool
	Product       string
}

// Environment gathers what GET /1.0 reports. Missing facts are left empty: the
// root endpoint is how clients discover the server, so it doesn't fail over a
// missing /etc/machine-id.
func (h *Host) Environment(ctx context.Context) Environment {
	rel, err := h.Release()
	if err != nil {
		h.log.Warn("no os-release file", "error", err)
	}
	e := Environment{
		Hostname:  h.Hostname(),
		MachineID: h.MachineID(),
		OSName:    rel.Name,
		OSVersion: rel.Version,
		Kernel:    h.Kernel(),
		Uptime:    h.Uptime(),
		Product:   "wei " + h.version,
	}
	if e.OSName == "" {
		e.OSName = "Linux"
	}
	e.SystemIsReady = h.systemReady(ctx)
	return e
}

// systemReady is true once systemd finished booting. "degraded" counts: a
// failed unit somewhere shouldn't make the host look unreachable.
func (h *Host) systemReady(ctx context.Context) bool {
	out, err := h.runner.Run(ctx, "systemctl", "is-system-running")
	state := strings.TrimSpace(string(out))
	if err != nil && state == "" {
		return false
	}
	return state == "running" || state == "degraded"
}

// Resources returns the hardware inventory.
func (h *Host) Resources() (*incusapi.Resources, error) {
	r, err := h.resources()
	if err != nil {
		return nil, fmt.Errorf("read resources: %w", err)
	}
	return r, nil
}

// NeedsReboot reports Debian's reboot-required marker.
func (h *Host) NeedsReboot() bool {
	_, err := os.Stat(h.path("run/reboot-required"))
	if err == nil {
		return true
	}
	_, err = os.Stat(h.path("var/run/reboot-required"))
	return err == nil
}
