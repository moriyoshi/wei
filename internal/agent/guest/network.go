package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// netState is persisted so the agent can restore addresses at boot without
// the supervisor, and remember which addresses it added in order to remove
// them when they stop being wanted.
type netState struct {
	Hostname   string                `json:"hostname,omitempty"`
	Interfaces []api.InterfaceConfig `json:"interfaces,omitempty"`
	Applied    map[string][]string   `json:"applied,omitempty"` // MAC -> CIDRs the agent added
	// OpenPorts are the firewall rules wanted (Windows) and FWApplied those the
	// agent made, which are the only ones it ever removes.
	OpenPorts []api.PortRule `json:"open_ports,omitempty"`
	FWApplied []api.PortRule `json:"fw_applied,omitempty"`
}

type netManager struct {
	path string
	log  logger

	hostnameFile, hostsFile string // overridable for tests

	mu    sync.Mutex
	state netState
	wake  chan struct{}
}

func newNetManager(stateDir string, log logger) *netManager {
	n := &netManager{
		path:         filepath.Join(stateDir, "network.json"),
		log:          log,
		hostnameFile: "/etc/hostname",
		hostsFile:    "/etc/hosts",
		wake:         make(chan struct{}, 1),
	}
	if b, err := os.ReadFile(n.path); err == nil {
		if err := json.Unmarshal(b, &n.state); err != nil {
			log.Printf("network state unreadable, ignoring: %v", err)
			n.state = netState{}
		}
	}
	return n
}

// ValidateNetworkConfig normalises and checks a request.
func ValidateNetworkConfig(cfg *api.NetworkConfig) error {
	if cfg.Hostname != "" {
		if err := api.ValidHostname(cfg.Hostname); err != nil {
			return err
		}
	}
	if len(cfg.Interfaces) > 32 {
		return errors.New("too many interfaces")
	}
	ports, err := validateOpenPorts(cfg.OpenPorts)
	if err != nil {
		return err
	}
	cfg.OpenPorts = ports
	seen := map[string]bool{}
	for i := range cfg.Interfaces {
		ic := &cfg.Interfaces[i]
		mac, err := api.NormalizeMAC(ic.MAC)
		if err != nil {
			return err
		}
		if seen[mac] {
			return fmt.Errorf("interface %s listed twice", mac)
		}
		seen[mac] = true
		ic.MAC = mac
		if len(ic.Addresses) > 16 {
			return fmt.Errorf("interface %s: too many addresses", mac)
		}
		var norm []string
		for _, a := range ic.Addresses {
			p, err := netip.ParsePrefix(strings.TrimSpace(a))
			if err != nil {
				return fmt.Errorf("interface %s: address %q must be in CIDR notation", mac, a)
			}
			ip := p.Addr()
			if ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
				return fmt.Errorf("interface %s: address %s is not usable", mac, a)
			}
			if p.Bits() == 0 {
				return fmt.Errorf("interface %s: address %s has no prefix length", mac, a)
			}
			s := p.String()
			if !slices.Contains(norm, s) {
				norm = append(norm, s)
			}
		}
		ic.Addresses = norm
	}
	return nil
}

func mode(ic api.InterfaceConfig) string {
	switch {
	case !ic.AutoConfig:
		return api.ModeUnmanaged
	case len(ic.Addresses) == 0:
		return api.ModeDHCP
	}
	return api.ModeStatic
}

func (n *netManager) set(cfg api.NetworkConfig) (*api.NetworkStatus, error) {
	if err := ValidateNetworkConfig(&cfg); err != nil {
		return nil, badf("%v", err)
	}
	if err := checkNetworkHere(&cfg); err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.state.Hostname = cfg.Hostname
	n.state.Interfaces = cfg.Interfaces
	n.state.OpenPorts = cfg.OpenPorts
	st, changed := n.applyLocked()
	if err := n.saveLocked(); err != nil {
		st.Warnings = append(st.Warnings, "network state not persisted: "+err.Error())
	}
	_ = changed
	select {
	case n.wake <- struct{}{}: // let the watcher notice a changed MAC set
	default:
	}
	return st, nil
}

func (n *netManager) saveLocked() error {
	return writeJSONFile(n.path, &n.state, 0o600)
}

// reapply is called at start and from the watcher. It reports whether it had
// to change anything.
func (n *netManager) reapply() (*api.NetworkStatus, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	st, changed := n.applyLocked()
	if changed {
		_ = n.saveLocked()
	}
	return st, changed
}

func (n *netManager) managedMACs() map[string]bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	m := map[string]bool{}
	for _, ic := range n.state.Interfaces {
		if mode(ic) == api.ModeStatic {
			m[ic.MAC] = true
		}
	}
	return m
}

// pending lists configured interfaces that are not yet in the wanted state,
// judged from an interface snapshot.
func (n *netManager) pending(ifs []api.Interface) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for _, ic := range n.state.Interfaces {
		m := mode(ic)
		if m == api.ModeUnmanaged {
			continue
		}
		var cur *api.Interface
		for i := range ifs {
			if ifs[i].MAC == ic.MAC {
				cur = &ifs[i]
				break
			}
		}
		if cur == nil {
			out = append(out, ic.MAC+": interface not found")
			continue
		}
		switch m {
		case api.ModeStatic:
			norm := make([]string, 0, len(cur.Addresses))
			for _, a := range cur.Addresses {
				if p, err := netip.ParsePrefix(a); err == nil {
					norm = append(norm, p.String())
				}
			}
			if !containsAll(norm, ic.Addresses) {
				out = append(out, cur.Name+": addresses not applied")
			}
		case api.ModeDHCP:
			if !hasGlobal(cur.Addresses) {
				out = append(out, cur.Name+": no address assigned yet")
			}
		}
	}
	return out
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

func hasGlobal(addrs []string) bool {
	for _, s := range addrs {
		if p, err := netip.ParsePrefix(s); err == nil && p.Addr().IsGlobalUnicast() {
			return true
		}
	}
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// hostsMarker tags the /etc/hosts line the agent owns, so it can be replaced
// without touching anyone else's entries.
const hostsMarker = "# wei"

// legacyHostsMarker tagged the line before the product was called wei; UpdateHosts replaces such a line.
const legacyHostsMarker = "# incus-provision"
