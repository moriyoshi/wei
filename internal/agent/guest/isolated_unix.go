//go:build !windows

package guest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A machine that is isolated has no network to wait for, and the images' own wait-online services (systemd-networkd's, and
// NetworkManager's) wait for one for two minutes and fail, which holds up everything ordered after network-online.target and
// keeps the boot "starting" the whole time (measured: 4 s with a DHCP server, 124 s on an isolated network and, with some
// images, with no card at all). While the machine is isolated the agent gives those services a drop-in that makes them
// return at once; when it is not, the drop-in goes. Only a drop-in it wrote (it has the marker) is ever removed.

const isolatedDropIn = "wei-isolated.conf"
const isolatedMarker = "# Written by the wei agent: this machine has no network beyond its peers, so waiting for one only delays the boot."

var waitOnlineUnits = []string{"systemd-networkd-wait-online.service", "NetworkManager-wait-online.service"}

func (n *netManager) initIsolated() {
	n.unitDir = "/etc/systemd/system"
	n.unitSearch = []string{"/etc/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"}
	n.hasSystemd = func() bool { return detectInit() == "systemd" }
	n.systemctl = func(args ...string) string {
		out, _ := runCmd(context.Background(), 20*time.Second, "systemctl", args...)
		return out
	}
}

func (n *netManager) unitExists(u string) bool {
	for _, d := range n.unitSearch {
		if _, err := os.Stat(filepath.Join(d, u)); err == nil {
			return true
		}
	}
	return false
}

// applyIsolated puts the drop-ins in place or takes them away, and tells systemd when something changed. Where systemd is
// already waiting, the waiting service is stopped, which lets the boot go on.
func (n *netManager) applyIsolated(on bool) error {
	if n.hasSystemd == nil || !n.hasSystemd() {
		return nil
	}
	var errs []error
	changed := false
	for _, u := range waitOnlineUnits {
		dir := filepath.Join(n.unitDir, u+".d")
		file := filepath.Join(dir, isolatedDropIn)
		cur, rerr := os.ReadFile(file)
		switch {
		case on && n.unitExists(u):
			want := isolatedMarker + "\n[Service]\nExecStart=\nExecStart=/bin/true\n"
			if string(cur) == want {
				continue
			}
			if rerr == nil && !strings.HasPrefix(string(cur), isolatedMarker) {
				continue // somebody's own file of that name
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				errs = append(errs, err)
				continue
			}
			if err := writeFileAtomic(file, []byte(want), 0o644); err != nil {
				errs = append(errs, err)
				continue
			}
			changed = true
		case !on && rerr == nil && strings.HasPrefix(string(cur), isolatedMarker):
			if err := os.Remove(file); err != nil {
				errs = append(errs, err)
				continue
			}
			_ = os.Remove(dir) // only if it is empty
			changed = true
		}
	}
	if changed {
		n.systemctl("daemon-reload")
		if st := n.systemctl("is-system-running"); on && (strings.HasPrefix(st, "starting") || strings.HasPrefix(st, "initializing")) {
			for _, u := range waitOnlineUnits {
				n.systemctl("--no-block", "stop", u)
			}
		}
	}
	return errors.Join(errs...)
}
