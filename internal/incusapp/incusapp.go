// Package incusapp reads and changes the Incus application on this host: the
// distribution package, its systemd units and its server.
//
// Upstream IncusOS manages Incus as a system extension it installs itself;
// here Incus is an ordinary package, so the version comes from dpkg, the
// state from systemd and the available versions from apt's existing lists.
// The config shape of lxc/incus-os (incus-osd/api, Apache-2.0) is kept so the
// same CLI and web UI can show it. See NOTICE.
package incusapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	osapi "github.com/lxc/incus-os/incus-osd/api"
	incus "github.com/lxc/incus/v7/client"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/system"
)

// Server is the part of the Incus client this package uses.
type Server interface {
	GetServer() (*incusapi.Server, string, error)
	Disconnect()
}

// Options configures a Manager.
type Options struct {
	// Runner runs dpkg-query, apt-cache, apt-mark and systemctl. Default
	// system.ExecRunner.
	Runner system.Runner
	// Package is the Debian package name. Default "incus".
	Package string
	// Service is the unit restarted by Restart and queried for state. Default
	// "incus.service".
	Service string
	// StartUnits are started by Start, in order. Default incus.socket and
	// incus.service.
	StartUnits []string
	// Socket is incusd's local socket. Empty uses the Incus client's default.
	Socket string
	// Connect overrides how the Incus client is created (tests).
	Connect func(ctx context.Context) (Server, error)
	// Now returns the time. Default time.Now.
	Now func() time.Time
	Log *slog.Logger
}

// Manager is the Incus application.
type Manager struct {
	o  Options
	mu sync.Mutex // serialises changes: apt-mark, start, restart

	stMu       sync.Mutex
	lastCheck  time.Time
	checkNote  string
	available  []string
	checkKnown bool
}

// New returns a Manager.
func New(o Options) *Manager {
	if o.Runner == nil {
		o.Runner = system.ExecRunner{}
	}
	if o.Package == "" {
		o.Package = "incus"
	}
	if o.Service == "" {
		o.Service = "incus.service"
	}
	if len(o.StartUnits) == 0 {
		o.StartUnits = []string{"incus.socket", "incus.service"}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	m := &Manager{o: o}
	if o.Connect == nil {
		m.o.Connect = func(ctx context.Context) (Server, error) {
			return incus.ConnectIncusUnixWithContext(ctx, o.Socket, nil)
		}
	}
	return m
}

// Name is the application's name in the API.
const Name = "incus"

// UnsupportedError names settings this host can't honour. They are refused,
// not ignored: a silently dropped "logging.debug: true" would leave the
// operator believing debug logging is on.
type UnsupportedError struct{ Fields []string }

func (e *UnsupportedError) Error() string {
	return "unsupported on this host: " + strings.Join(e.Fields, ", ")
}

// Validate checks a config for settings that can't be honoured.
func Validate(c osapi.ApplicationIncusConfig) error {
	var bad []string
	for _, f := range []struct {
		name string
		on   bool
	}{
		{"logging.debug", c.Logging.Debug},
		{"logging.verbose", c.Logging.Verbose},
		{"lxcfs.cpu_shares", c.LXCFS.CPUShares},
		{"lxcfs.load_average", c.LXCFS.LoadAverage},
	} {
		if f.on {
			bad = append(bad, f.name)
		}
	}
	if len(bad) > 0 {
		return &UnsupportedError{Fields: bad}
	}
	return nil
}

var versionRe = regexp.MustCompile(`^[A-Za-z0-9.+:~_-]{1,128}$`)

// packageVersion returns the installed package version, or "" if it isn't
// installed.
func (m *Manager) packageVersion(ctx context.Context) (string, error) {
	out, err := m.o.Runner.Run(ctx, "dpkg-query", "--show", "--showformat=${db:Status-Abbrev}|${Version}\n", "--", m.o.Package)
	if err != nil {
		var ce *system.CommandError
		if errors.As(err, &ce) && ce.ExitCode == 1 { // dpkg-query: no such package
			return "", nil
		}
		return "", err
	}
	status, ver, ok := strings.Cut(strings.TrimSpace(string(out)), "|")
	if !ok || !strings.HasPrefix(status, "i") || !versionRe.MatchString(ver) {
		return "", nil
	}
	return ver, nil
}

// Installed reports whether the Incus package is installed.
func (m *Manager) Installed(ctx context.Context) bool {
	v, err := m.packageVersion(ctx)
	return err == nil && v != ""
}

// Active reports whether the Incus unit is running.
func (m *Manager) Active(ctx context.Context) bool {
	out, _ := m.o.Runner.Run(ctx, "systemctl", "is-active", "--", m.o.Service)
	return strings.TrimSpace(string(out)) == "active"
}

// held reports whether apt is told to keep the package at its current version.
func (m *Manager) held(ctx context.Context) bool {
	out, err := m.o.Runner.Run(ctx, "apt-mark", "showhold", m.o.Package)
	if err != nil {
		return false
	}
	return slices.Contains(strings.Fields(string(out)), m.o.Package)
}

// ServerConfig returns the running Incus server's own configuration through
// the Incus client, or an error when it isn't reachable.
func (m *Manager) ServerConfig(ctx context.Context) (map[string]string, string, error) {
	// A wedged incusd must not wedge every application request.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := m.o.Connect(ctx)
	if err != nil {
		return nil, "", err
	}
	defer c.Disconnect()
	srv, _, err := c.GetServer()
	if err != nil {
		return nil, "", err
	}
	return srv.Config, srv.Environment.ServerVersion, nil
}

// Get returns the application's state and config.
func (m *Manager) Get(ctx context.Context) (osapi.ApplicationIncus, error) {
	ver, err := m.packageVersion(ctx)
	if err != nil {
		return osapi.ApplicationIncus{}, fmt.Errorf("read package version: %w", err)
	}
	if ver == "" {
		return osapi.ApplicationIncus{}, ErrNotInstalled
	}
	var app osapi.ApplicationIncus
	app.State.IsPrimary = true
	app.State.Version = ver
	app.State.FriendlyVersion = ver
	app.State.AvailableVersions = m.availableVersions()
	app.Config.PinCurrentVersions = m.held(ctx)
	// Initialized means the server answers, not merely that systemd started
	// it: a unit can be active while the daemon is still starting.
	if _, serverVer, err := m.ServerConfig(ctx); err == nil {
		app.State.Initialized = true
		if serverVer != "" {
			app.State.FriendlyVersion = serverVer
		}
	}
	return app, nil
}

// ErrNotInstalled is returned when the package is absent.
var ErrNotInstalled = errors.New("the Incus package isn't installed")

func (m *Manager) availableVersions() []string {
	m.stMu.Lock()
	defer m.stMu.Unlock()
	return append([]string{}, m.available...)
}

// UpdateConfig applies a validated config. Pinning is the one setting with an
// effect: it holds the package at its installed version with apt-mark, which
// is how a package-managed system expresses "pin_current_versions".
func (m *Manager) UpdateConfig(ctx context.Context, c osapi.ApplicationIncusConfig) error {
	if err := Validate(c); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.PinCurrentVersions == m.held(ctx) {
		return nil
	}
	verb := "unhold"
	if c.PinCurrentVersions {
		verb = "hold"
	}
	_, err := m.o.Runner.Run(ctx, "apt-mark", verb, m.o.Package)
	return err
}

// Start starts Incus's units.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.o.Runner.Run(ctx, "systemctl", append([]string{"start", "--"}, m.o.StartUnits...)...)
	return err
}

// Restart restarts the Incus service. This ends the connection of whoever
// asked through incusd, which is why the API replies first.
func (m *Manager) Restart(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.o.Runner.Run(ctx, "systemctl", "restart", "--", m.o.Service)
	return err
}

// CheckUpdate looks up the versions apt knows for the package. It reads apt's
// existing lists and installs nothing; refreshing the lists (apt-get update)
// is left to the host's own schedule.
func (m *Manager) CheckUpdate(ctx context.Context) error {
	out, err := m.o.Runner.Run(ctx, "apt-cache", "madison", m.o.Package)
	if err != nil {
		return fmt.Errorf("apt-cache: %w", err)
	}
	versions := ParseMadison(string(out))
	installed, _ := m.packageVersion(ctx)
	var note string
	switch {
	case len(versions) == 0:
		note = "no versions of " + m.o.Package + " are known to apt"
	case installed == "":
		note = "not installed; apt offers " + versions[0]
	case installed == versions[0]:
		note = "up to date (" + installed + ")"
	case slices.Contains(versions, installed):
		note = "update available: " + versions[0] + " (installed " + installed + ")"
	default:
		note = "installed " + installed + " isn't in apt's lists; newest known is " + versions[0]
	}
	m.stMu.Lock()
	m.available = versions
	m.lastCheck = m.o.Now()
	m.checkNote = note
	m.checkKnown = true
	m.stMu.Unlock()
	return nil
}

// UpdateStatus returns the last check's time and a one-line summary.
func (m *Manager) UpdateStatus() (time.Time, string) {
	m.stMu.Lock()
	defer m.stMu.Unlock()
	if !m.checkKnown {
		return time.Time{}, "updates are managed by apt on this host; no check has run yet"
	}
	return m.lastCheck, m.checkNote
}

// ParseMadison extracts distinct versions, in apt's order (newest first), from
// `apt-cache madison` output: "incus | 1:7.7-1 | https://... trixie/main amd64 Packages".
func ParseMadison(out string) []string {
	var versions []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "|")
		if len(f) < 3 {
			continue
		}
		v := strings.TrimSpace(f[1])
		if versionRe.MatchString(v) && !slices.Contains(versions, v) {
			versions = append(versions, v)
		}
	}
	return versions
}
