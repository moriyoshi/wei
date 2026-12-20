// Package config loads the daemon's YAML configuration.
//
// The daemon contains no host-specific code; everything that varies by host
// (the WSL distro, a plain Debian box) is a setting here.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/moriyoshi/wei/internal/product"
)

// Config is the content of config.yaml.
type Config struct {
	// IncusOSAPI serves the IncusOS-compatible API. It switches incusd into
	// IncusOS mode, which disables some of its features, so it is off by
	// default.
	IncusOSAPI bool `yaml:"incusos_api"`
	// Bootstrap creates the pool, bridge and default profile on first start.
	// Off by default so an existing Incus setup is never touched.
	Bootstrap bool `yaml:"bootstrap"`
	// Storage selects where instances live.
	Storage Storage `yaml:"storage"`
	// ForwardAddress is where forwarded ports listen unless the spec says
	// otherwise.
	ForwardAddress string `yaml:"forward_address"`
	// UI configures the loopback web UI listener.
	UI UI `yaml:"ui"`
	// Metrics configures the sampler of what machines use.
	Metrics Metrics `yaml:"metrics"`
	// Logs configures where the logs of machines are kept.
	Logs Logs `yaml:"logs"`
	// Tailscale lets a person make machines members of a Tailscale network.
	Tailscale Tailscale `yaml:"tailscale"`
	// Agent configures how the guests' agents are kept up to date.
	Agent Agent `yaml:"agent"`
}

// Agent holds the settings about the guest agents.
type Agent struct {
	// AutoUpdate: the daemon replaces a machine's old guest agent by itself (the default). false: only `up` and
	// "Update now" do. A machine's own agent_auto_update (Vagrantfile) overrides it.
	AutoUpdate *bool `yaml:"auto_update"`
	// UpdateOverNetwork: guest agents may fetch their own update from the daemon, over the Incus bridges the daemon made
	// (on by default; false stops the daemon from listening for it). See docs/guest-agent.md.
	UpdateOverNetwork *bool `yaml:"update_over_network"`
}

// UpdatesOverNetwork says whether the daemon serves agent updates to guests on the bridges it made.
func (a Agent) UpdatesOverNetwork() bool { return a.UpdateOverNetwork == nil || *a.UpdateOverNetwork }

// AutoUpdates says whether old guest agents are replaced by the daemon by itself.
func (a Agent) AutoUpdates() bool { return a.AutoUpdate == nil || *a.AutoUpdate }

// DefaultLogSocket is where the store program of the packages listens.
const DefaultLogSocket = "/run/wei-logd/logd.sock"

// Kind is the store kind that Logs.Store names: the empty value is "auto".
func (l Logs) Kind() string {
	if l.Store == "" {
		return "auto"
	}
	return l.Store
}

// Logs holds the settings of the log store (step 2 of the observability design).
// Logs are off for every machine until a person or the Vagrantfile turns them on.
type Logs struct {
	// Store says what keeps the records. "auto" (the default; empty means it too)
	// uses the store program of the package wei-logs when its Socket
	// exists, looked at when logs are first used and again whenever a call finds it
	// missing, so that installing or removing the package needs no restart; without
	// it the logs API says 503 "not installed" and how to install it. "remote" is
	// that program as well, but always asked: if it is not there the answer is the
	// same 503. "off": nothing keeps logs, and the API of the logs answers 501.
	// "memory" is for tests and trials: the records are lost when the daemon
	// stops, and take memory up to MaxMiB.
	Store string `yaml:"store"`
	// Socket is where the store program listens, for store "remote" (empty: DefaultLogSocket).
	Socket string `yaml:"socket"`
	// RetentionHours is how long records are kept (1 to 8760; 0: 168, seven days).
	RetentionHours int `yaml:"retention_hours"`
	// MaxMiB bounds what the store holds in all, each machine having a share
	// (16 to 1048576; 0: 512).
	MaxMiB int `yaml:"max_mib"`
	// MemoryScanBudget, for store "memory" only, makes a search look at that many records at a time and
	// hand back what it found, even none, with a next page: what the store program does when a search
	// runs out of time. For tests of what reads the pages (0: no limit).
	MemoryScanBudget int `yaml:"memory_scan_budget"`
}

// Tailscale holds the settings of the feature that makes machines members of
// a Tailscale network (docs/tailscale.md). Off by default: nothing is opened,
// started or listed, and the daemon says nothing about it.
type Tailscale struct {
	// Enabled settles the feature in the file. Absent, a person decides: `wei tailnet on` or the switch on the
	// Tailnet page of the web UI (kept in the daemon's state; off until then). true turns it on at every start, and false keeps it
	// off, and the API can't change either. On, the daemon opens the narrow socket for the host program
	// (wei-tailscale), starts the program's service and lets a person turn machines on.
	Enabled *bool `yaml:"enabled"`
	// ManageService: the daemon starts and stops the host program's systemd service together with the feature (absent: true when
	// systemd runs the computer). false leaves the program to whoever starts it (a program of one's own, tests).
	ManageService *bool `yaml:"manage_service"`
	// AuthKeyFile is where the host program's auth key is (empty: the default,
	// /etc/wei/tailscale.authkey). The program reads
	// it itself (its service takes the default); the daemon only looks that it
	// is there and not readable by others, to tell a person what is missing.
	AuthKeyFile string `yaml:"authkey_file"`
}

// Lock says what the file decides: "on" or "off", or "" when a person decides.
func (t Tailscale) Lock() string {
	switch {
	case t.Enabled == nil:
		return ""
	case *t.Enabled:
		return "on"
	}
	return "off"
}

// Manages says whether the daemon starts and stops the program's service.
func (t Tailscale) Manages() bool { return t.ManageService == nil || *t.ManageService }

// Metrics holds the settings of the sampler that keeps the charts' figures.
type Metrics struct {
	// Disabled stops the sampler: Incus's metrics are not read and no series
	// are kept.
	Disabled bool `yaml:"disabled"`
	// IntervalSeconds is the time between samples (5 to 300; 0: 15). With
	// many machines the sampler takes longer than this, so that Incus spends
	// the same small share of a processor on it.
	IntervalSeconds int `yaml:"interval_seconds"`
}

// Storage holds storage settings.
type Storage struct {
	// Pool is the Incus storage pool for new machines. Empty means the pool
	// of Incus's default profile.
	Pool string `yaml:"pool"`
	// Path is the new directory in which bootstrap creates the pool (for
	// example a directory on a btrfs mount). Required when bootstrap is on,
	// ignored otherwise.
	Path string `yaml:"path"`
}

// UI holds web UI settings.
type UI struct {
	// Listen is a loopback IP and port. Empty turns the web UI off.
	Listen string `yaml:"listen"`
	// PublicURLs are the other addresses at which the UI is reached: an SSH
	// tunnel on another port, a reverse proxy, HTTPS in front. Each is an
	// absolute http or https URL with no path. Empty means only the loopback
	// listener's own address is accepted.
	PublicURLs []string `yaml:"public_urls"`
	// Terminals limits the shells that the web UI keeps for people.
	Terminals Terminals `yaml:"terminals"`
}

// Terminals holds the settings of the web UI's kept terminals. Zero means the
// default.
type Terminals struct {
	// DetachMinutes is how long a terminal that nobody looks at is kept
	// (default 10).
	DetachMinutes int `yaml:"detach_minutes"`
	// Max is how many may be running in all (default 8) and MaxPerMachine on
	// one machine (default 4).
	Max           int `yaml:"max"`
	MaxPerMachine int `yaml:"max_per_machine"`
}

// Default returns the configuration used when no file exists.
func Default() Config {
	return Config{
		ForwardAddress: product.DefaultForwardAddress,
		UI:             UI{Listen: product.DefaultUIListen},
	}
}

// Load reads path. A missing file is not an error: it yields the defaults, so
// the daemon runs on any Incus host without configuration. Unknown keys are
// an error, because a misspelt setting that is silently ignored (say
// "bootstrap" spelt wrong) would leave the host in a state nobody asked for.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	c, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse decodes and validates configuration text.
func Parse(data []byte) (Config, error) {
	c := Default()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("invalid config: %w", err)
	} else if err == nil {
		// Only one document is meaningful; a second one is a mistake.
		var extra yaml.Node
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			return Config{}, errors.New("invalid config: more than one YAML document")
		}
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

var poolName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

// Validate checks every setting.
func (c Config) Validate() error {
	var errs []error
	if c.Storage.Pool != "" && !poolName.MatchString(c.Storage.Pool) {
		errs = append(errs, fmt.Errorf("storage.pool: %q is not a valid pool name", c.Storage.Pool))
	}
	if c.Bootstrap && c.Storage.Path == "" {
		errs = append(errs, errors.New("storage.path: required when bootstrap is on; it is the directory where the storage pool is created"))
	}
	if c.Storage.Path != "" && !filepath.IsAbs(c.Storage.Path) {
		errs = append(errs, fmt.Errorf("storage.path: %q is not an absolute path", c.Storage.Path))
	}
	if _, err := netip.ParseAddr(c.ForwardAddress); err != nil {
		errs = append(errs, fmt.Errorf("forward_address: %q is not an IP address", c.ForwardAddress))
	}
	if err := ValidateListen(c.UI.Listen); err != nil {
		errs = append(errs, fmt.Errorf("ui.listen: %w", err))
	}
	if _, err := c.PublicURLs(); err != nil {
		errs = append(errs, err)
	}
	if len(c.UI.PublicURLs) > 0 && c.UI.Listen == "" {
		errs = append(errs, errors.New("ui.public_urls: set, but the web UI is off (ui.listen is empty)"))
	}
	for _, f := range []struct {
		key      string
		v, limit int
	}{{"ui.terminals.detach_minutes", c.UI.Terminals.DetachMinutes, 24 * 60}, {"ui.terminals.max", c.UI.Terminals.Max, 64}, {"ui.terminals.max_per_machine", c.UI.Terminals.MaxPerMachine, 32}} {
		if f.v < 0 || f.v > f.limit {
			errs = append(errs, fmt.Errorf("%s: %d is not between 0 (the default) and %d", f.key, f.v, f.limit))
		}
	}
	if c.Tailscale.AuthKeyFile != "" && !filepath.IsAbs(c.Tailscale.AuthKeyFile) {
		errs = append(errs, fmt.Errorf("tailscale.authkey_file: %q is not an absolute path", c.Tailscale.AuthKeyFile))
	}
	if v := c.Metrics.IntervalSeconds; v != 0 && (v < 5 || v > 300) {
		errs = append(errs, fmt.Errorf("metrics.interval_seconds: %d is not between 5 and 300 (0 is the default, 15)", v))
	}
	switch c.Logs.Store {
	case "", "auto", "off", "remote", "memory":
	default:
		errs = append(errs, fmt.Errorf("logs.store: %q is not one of auto (the default: the store of the package wei-logs when it is installed), remote (that store, always), off (keep no logs), or memory (for tests)", c.Logs.Store))
	}
	if c.Logs.Socket != "" && !strings.HasPrefix(c.Logs.Socket, "/") {
		errs = append(errs, fmt.Errorf("logs.socket: %q is not an absolute path", c.Logs.Socket))
	}
	if v := c.Logs.RetentionHours; v != 0 && (v < 1 || v > 8760) {
		errs = append(errs, fmt.Errorf("logs.retention_hours: %d is not between 1 and 8760 (0 is the default, 168)", v))
	}
	if v := c.Logs.MemoryScanBudget; v != 0 && (c.Logs.Kind() != "memory" || v < 1) {
		errs = append(errs, fmt.Errorf("logs.memory_scan_budget: only for logs.store memory, and 1 or more"))
	}
	if v := c.Logs.MaxMiB; v != 0 && (v < 16 || v > 1<<20) {
		errs = append(errs, fmt.Errorf("logs.max_mib: %d is not between 16 and 1048576 (0 is the default, 512)", v))
	}
	return errors.Join(errs...)
}

// ValidateListen accepts an empty string (UI off) or "IP:port" where IP is a
// loopback literal. Hostnames are refused: "localhost" may resolve to
// something else, and anything that isn't loopback would expose a
// root-equivalent API to the network. Port 0 lets the OS pick, which tests
// and the login link (it prints the real port) cope with.
func ValidateListen(addr string) error {
	if addr == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not IP:port", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%q is not an IP address", host)
	}
	if !ip.IsLoopback() {
		return fmt.Errorf("%s is not a loopback address; only loopback is allowed", ip)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("%q is not a valid port", port)
	}
	return nil
}
