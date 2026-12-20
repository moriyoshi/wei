//go:build windows

package guest

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Windows networks. Fixed addresses are made with the IP Helper API
// (CreateUnicastIpAddressEntry), on the interface whose MAC address is asked
// for, and taken off again with DeleteUnicastIpAddressEntry when they are no
// longer wanted; only addresses the agent made are ever removed. DHCP is left
// as it is: an interface with no fixed address is reported, not configured. The
// forwarded ports are let through the firewall with rules of our own name
// (winfw.go). UNPROVEN: none of this has run on Windows.

var (
	iphlpapi                    = windows.NewLazySystemDLL("iphlpapi.dll")
	procConvertIfIndexToLuid    = iphlpapi.NewProc("ConvertInterfaceIndexToLuid")
	procCreateUnicastIPAddrEnty = iphlpapi.NewProc("CreateUnicastIpAddressEntry")
	procDeleteUnicastIPAddrEnty = iphlpapi.NewProc("DeleteUnicastIpAddressEntry")
	procSetComputerNameEx       = kernel32.NewProc("SetComputerNameExW")
)

const (
	computerNamePhysicalDNSHostname = 5
	errObjectAlreadyExists          = 5010 // ERROR_OBJECT_ALREADY_EXISTS
	errIPNotFound                   = 1168 // ERROR_NOT_FOUND
)

// setComputerName sets the host name; it takes effect at the next restart.
func setComputerName(name string) error {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	r, _, e := procSetComputerNameEx.Call(computerNamePhysicalDNSHostname, uintptr(unsafe.Pointer(p)))
	if r == 0 {
		return e
	}
	return nil
}

func ifLuid(index int) (uint64, error) {
	var luid uint64
	r, _, _ := procConvertIfIndexToLuid.Call(uintptr(index), uintptr(unsafe.Pointer(&luid)))
	if r != 0 {
		return 0, syscall.Errno(r)
	}
	return luid, nil
}

func addAddress(luid uint64, p netip.Prefix) error {
	row := newUnicastRow(luid, p)
	r, _, _ := procCreateUnicastIPAddrEnty.Call(uintptr(unsafe.Pointer(&row)))
	if r != 0 && r != errObjectAlreadyExists {
		return syscall.Errno(r)
	}
	return nil
}

func delAddress(luid uint64, p netip.Prefix) error {
	row := newUnicastRow(luid, p)
	r, _, _ := procDeleteUnicastIPAddrEnty.Call(uintptr(unsafe.Pointer(&row)))
	if r != 0 && r != errIPNotFound {
		return syscall.Errno(r)
	}
	return nil
}

func prefixesOf(ifc net.Interface) []string {
	out := []string{}
	addrs, err := ifc.Addrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
				ones, _ := ipn.Mask.Size()
				out = append(out, netip.PrefixFrom(ip.Unmap(), ones).String())
			}
		}
	}
	return out
}

func (n *netManager) applyLocked() (*api.NetworkStatus, bool) {
	st := &api.NetworkStatus{Interfaces: []api.InterfaceStatus{}}
	changed := false
	if h := n.state.Hostname; h != "" {
		st.Hostname = h
		label, _, _ := strings.Cut(h, ".")
		if !strings.EqualFold(currentComputerName(), label) {
			if err := setComputerName(label); err != nil {
				st.Warnings = append(st.Warnings, "hostname: "+err.Error())
			} else {
				changed = true
				st.Warnings = append(st.Warnings, fmt.Sprintf("hostname: the name %q takes effect when the machine restarts", label))
			}
		}
	}

	byMAC := map[string]net.Interface{}
	if ifs, err := net.Interfaces(); err != nil {
		st.Warnings = append(st.Warnings, "listing interfaces: "+err.Error())
	} else {
		for _, i := range ifs {
			if len(i.HardwareAddr) > 0 {
				if _, dup := byMAC[i.HardwareAddr.String()]; !dup {
					byMAC[i.HardwareAddr.String()] = i
				}
			}
		}
	}
	if n.state.Applied == nil {
		n.state.Applied = map[string][]string{}
	}
	wantStatic := map[string]bool{}
	for _, ic := range n.state.Interfaces {
		is := api.InterfaceStatus{MAC: ic.MAC, Mode: mode(ic), Addresses: []string{}}
		ifc, found := byMAC[ic.MAC]
		is.Found = found
		if found {
			is.Name = ifc.Name
			is.Up = ifc.Flags&net.FlagUp != 0
		}
		if is.Mode == api.ModeStatic {
			wantStatic[ic.MAC] = true
			if !found {
				is.Error = "no interface with this MAC address"
			} else {
				c, err := n.applyStatic(ifc, ic)
				changed = changed || c
				if err != nil {
					is.Error = err.Error()
				}
			}
		}
		if found {
			is.Addresses = prefixesOf(ifc)
			switch is.Mode {
			case api.ModeStatic:
				is.Applied = is.Error == "" && containsAll(is.Addresses, ic.Addresses)
			case api.ModeDHCP:
				is.Applied = hasGlobal(is.Addresses)
			}
		}
		st.Interfaces = append(st.Interfaces, is)
	}
	// Interfaces that used to be static and no longer are: our addresses go.
	for mac, addrs := range n.state.Applied {
		if wantStatic[mac] {
			continue
		}
		if ifc, ok := byMAC[mac]; ok {
			if luid, err := ifLuid(ifc.Index); err == nil {
				for _, a := range addrs {
					if p, err := netip.ParsePrefix(a); err == nil && delAddress(luid, p) == nil {
						changed = true
					}
				}
			}
		}
		delete(n.state.Applied, mac)
	}

	if len(n.state.OpenPorts) > 0 || len(n.state.FWApplied) > 0 {
		now, problems := reconcileFirewall(netshFirewall{}, n.state.OpenPorts, n.state.FWApplied)
		if !slices.Equal(now, n.state.FWApplied) {
			n.state.FWApplied = now
			changed = true
		}
		st.Warnings = append(st.Warnings, problems...)
	}
	return st, changed
}

func (n *netManager) applyStatic(ifc net.Interface, ic api.InterfaceConfig) (bool, error) {
	luid, err := ifLuid(ifc.Index)
	if err != nil {
		return false, fmt.Errorf("find the interface: %w", err)
	}
	have := map[netip.Prefix]bool{}
	for _, s := range prefixesOf(ifc) {
		if p, err := netip.ParsePrefix(s); err == nil {
			have[p] = true
		}
	}
	changed := false
	var firstErr error
	for _, s := range ic.Addresses {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			firstErr = err
			continue
		}
		if have[p] {
			continue
		}
		if err := addAddress(luid, p); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("add %s: %w", s, err)
			}
			continue
		}
		changed = true
	}
	for _, old := range n.state.Applied[ic.MAC] {
		if slices.Contains(ic.Addresses, old) {
			continue
		}
		if p, err := netip.ParsePrefix(old); err == nil && delAddress(luid, p) == nil {
			changed = true
		}
	}
	if firstErr == nil {
		n.state.Applied[ic.MAC] = slices.Clone(ic.Addresses)
	} else if _, ok := n.state.Applied[ic.MAC]; !ok {
		n.state.Applied[ic.MAC] = nil
	}
	return changed, firstErr
}

func currentComputerName() string {
	var buf [256]uint16
	n := uint32(len(buf))
	if err := syscall.GetComputerName(&buf[0], &n); err != nil {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// run applies the persisted state, and again every minute: Windows has no
// netlink to wait on, and a DHCP lease or a driver reset can take an address.
func (n *netManager) run(ctx context.Context) {
	n.reapply()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.wake:
		case <-t.C:
			n.reapply()
		}
	}
}

// checkNetworkHere has nothing to refuse: fixed addresses, a host name and the
// open ports are all things this agent does.
func checkNetworkHere(*api.NetworkConfig) error { return nil }

// netshFirewall makes the rules with netsh.exe from the system folder, never
// from PATH. The names and numbers it is given are ours (see fwRuleName).
type netshFirewall struct{}

func netshPath() string {
	dir, err := windows.GetSystemDirectory()
	if err != nil || dir == "" {
		dir = `C:\Windows\System32`
	}
	return filepath.Join(dir, "netsh.exe")
}

func netsh(args ...string) error {
	cmd := exec.Command(netshPath(), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("netsh %s: %v: %s", args[2], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (netshFirewall) Has(name string) (bool, error) {
	cmd := exec.Command(netshPath(), "advfirewall", "firewall", "show", "rule", "name="+name)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Run(); err != nil {
		// Exit status 1 is "no rules match"; netsh has no other way to say it.
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (netshFirewall) Add(name string, r api.PortRule) error {
	return netsh("advfirewall", "firewall", "add", "rule", "name="+name, "dir=in", "action=allow",
		"protocol="+strings.ToUpper(r.Protocol), "localport="+strconv.Itoa(r.Port), "profile=any", "enable=yes",
		"description=Opened by wei-agent for a port the host forwards")
}

func (netshFirewall) Remove(name string) error {
	return netsh("advfirewall", "firewall", "delete", "rule", "name="+name)
}
