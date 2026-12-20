package isolate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The one sysctl routed peers need, and the one this program ever writes: net.ipv4.conf.<bridge>.forwarding, the forwarding switch of the
// bridge's own IPv4 interface settings. The kernel routes a packet that came in at an interface only when that interface's switch is on
// (measured, R14, with the global switch at 0 the whole time), so this is enough for the machines to be routed between at the bridge. The host's
// global switch (net.ipv4.ip_forward, `conf/all/forwarding`), the default for new interfaces (`conf/default`) and every other interface's are
// never read or written: Incus's own `ipv4.routing=true` writes the global one and makes the host a router for all of its interfaces, which is
// what this avoids. The table wei_isolate drops everything that goes from or to a bridge of ours and another interface, whatever the switch says.

// ErrNoInterface: the bridge's interface does not exist (yet).
var ErrNoInterface = errors.New("the interface does not exist")

// Forwarding is the forwarding switch of a bridge's interface as the program sets it. The real one writes the file under /proc/sys; tests give a
// fake. Every method takes the name of a bridge the caller has checked (ValidBridge).
type Forwarding interface {
	// Get reports whether the switch of the bridge is on. ErrNoInterface when the bridge's interface does not exist.
	Get(bridge string) (bool, error)
	// Set turns it on or off.
	Set(bridge string, on bool) error
	// Writable says whether the program can write the switch (its unit lets it), and why not.
	Writable() error
}

// ProcForwarding is the Forwarding of the kernel: /proc/sys/net/ipv4/conf/<bridge>/forwarding. It needs CAP_NET_ADMIN (the kernel lets the
// holder write net sysctls whatever the file's owner says) and a /proc/sys that its unit has not made read-only (ProtectKernelTunables=no, with
// the one path writable).
type ProcForwarding struct {
	// Root is the folder of the per-interface settings (default /proc/sys/net/ipv4/conf). Tests give another.
	Root string
}

func (p ProcForwarding) root() string {
	if p.Root != "" {
		return p.Root
	}
	return "/proc/sys/net/ipv4/conf"
}

// file is the file of the bridge's switch. The name was checked by the caller; it is checked again here, since it is a path.
func (p ProcForwarding) file(bridge string) (string, error) {
	if !ValidBridge(bridge) {
		return "", fmt.Errorf("%q is not the name of an isolated network", bridge)
	}
	return filepath.Join(p.root(), bridge, "forwarding"), nil
}

// Get implements Forwarding.
func (p ProcForwarding) Get(bridge string) (bool, error) {
	f, err := p.file(bridge)
	if err != nil {
		return false, err
	}
	b, err := os.ReadFile(f)
	if errors.Is(err, os.ErrNotExist) {
		return false, ErrNoInterface
	}
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(b)) == "1", nil
}

// Set implements Forwarding.
func (p ProcForwarding) Set(bridge string, on bool) error {
	f, err := p.file(bridge)
	if err != nil {
		return err
	}
	v := "0\n"
	if on {
		v = "1\n"
	}
	// Opened for writing and not created: a file that is not there is an interface that is not there, never a file to make.
	fd, err := os.OpenFile(f, os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoInterface
	}
	if err != nil {
		return err
	}
	_, err = fd.WriteString(v)
	if cerr := fd.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", f, err)
	}
	return nil
}

// Writable implements Forwarding: the switch of the kernel's default for new interfaces is a file of the same kind (the same mount, the same
// permission). It is opened for writing and closed, with nothing written: that is the question, and it changes nothing. (access(2) is not asked:
// for a user that is not root it leaves out the capability that makes these files writable.)
func (p ProcForwarding) Writable() error {
	f := filepath.Join(p.root(), "default", "forwarding")
	fd, err := os.OpenFile(f, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("%s can't be written (%v): the unit of wei-isolate needs ProtectKernelTunables=no and ReadWritePaths=/proc/sys/net/ipv4/conf, and CAP_NET_ADMIN", p.root(), err)
	}
	return fd.Close()
}

var _ Forwarding = ProcForwarding{}
