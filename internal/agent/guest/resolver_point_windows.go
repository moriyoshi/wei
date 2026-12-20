//go:build windows

package guest

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The Windows agent's resolver (resolver_win.go, phase 5a): the same listener on 127.0.0.57:53, with the interfaces' DNS servers set to it for an
// isolated machine. UNPROVEN: none of this has run on Windows.

func init() { extraCapabilities = append(extraCapabilities, api.CapResolver) }

func newResolverPointer() resolverPointer {
	return &winPointer{flush: flushDNSCache, lookup: systemLookup}
}

// rootedPointer: the fake guest of the scenarios is a Linux program.
func rootedPointer(string) resolverPointer { return nil }

// useNetwork gives the pointer the network manager that sets the interfaces' resolvers (NewServer).
func (p *winPointer) useNetwork(n *netManager) { p.net = n }

var _ resolverNet = (*netManager)(nil)

// systemLookup resolves a name the way a program does, through GetAddrInfoW, which is the DNS Client service (Go's resolver on Windows does not
// read a file of its own).
func systemLookup(ctx context.Context, name string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip4", name)
}

// flushDNSCache empties the DNS Client's cache with ipconfig.exe from the system folder (never from PATH): `ipconfig /flushdns`.
func flushDNSCache() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(systemFolder(), "ipconfig.exe"), "/flushdns")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ipconfig /flushdns: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func systemFolder() string {
	dir, err := windows.GetSystemDirectory()
	if err != nil || dir == "" {
		dir = `C:\Windows\System32`
	}
	return dir
}
