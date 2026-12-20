//go:build windows

package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// initScm is what Info.Init says on Windows: the service control manager.
const initScm = "scm"

func isRoot() bool { return windows.GetCurrentProcessToken().IsElevated() }

// exeInfo hashes the running image once. The file can be renamed while it
// runs (that is how an upgrade replaces it), so the path is the one the
// process was started from; the hash is of the file as it was read at start.
func (s *Server) exeInfo() (path, sum string) {
	s.exeOnce.Do(func() {
		s.exePath = selfExe()
		f, err := os.Open(s.exePath)
		if err != nil {
			return
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err == nil {
			s.exeSum = hex.EncodeToString(h.Sum(nil))
		}
	})
	return s.exePath, s.exeSum
}

// DetectInit names what starts the agent at boot.
func DetectInit() string { return initScm }

func detectInit() string { return initScm }

func readOSInfo() api.OSInfo {
	o := api.OSInfo{ID: "windows", Name: "Microsoft Windows"}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return o
	}
	defer k.Close()
	str := func(n string) string { v, _, _ := k.GetStringValue(n); return v }
	product := str("ProductName")
	build := str("CurrentBuildNumber")
	// The registry says "Windows 10" on Windows 11 for the first builds of it.
	if n := atoiSafe(build); n >= 22000 {
		product = strings.Replace(product, "Windows 10", "Windows 11", 1)
	}
	o.PrettyName = product
	o.Version = str("DisplayVersion")
	if o.Version == "" {
		o.Version = str("ReleaseId")
	}
	o.VersionID = build
	if ubr, _, err := k.GetIntegerValue("UBR"); err == nil {
		o.Kernel = fmt.Sprintf("10.0.%s.%d", build, ubr)
	} else {
		o.Kernel = "10.0." + build
	}
	return o
}

func atoiSafe(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// bootState says whether Windows is done starting. It is not when setup is
// still running (the first start after install or sysprep restarts the machine
// several times), and for a short while after any start, as services are
// still coming up.
func bootState(ctx context.Context) api.BootState {
	b := api.BootState{Init: initScm, State: "running"}
	setup := func(name string) uint64 {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\Setup`, registry.QUERY_VALUE)
		if err != nil {
			return 0
		}
		defer k.Close()
		v, _, _ := k.GetIntegerValue(name)
		return v
	}
	switch {
	case setup("SystemSetupInProgress") != 0:
		b.State, b.Detail = "setup", "Windows setup (specialize or sysprep) is still running"
	case setup("OOBEInProgress") != 0:
		b.State, b.Detail = "setup", "Windows out-of-box setup is still running"
	case uptime() < settleTime:
		b.State = "starting"
		b.Detail = fmt.Sprintf("started %s ago; waiting for services (%s after start)", uptime().Round(time.Second), settleTime)
	default:
		b.Done = true
	}
	return b
}

// settleTime is how long after a start Windows is treated as still starting.
const settleTime = 45 * time.Second

// defaultRoute looks for an up adapter with a gateway.
func defaultRoute() api.RouteState {
	var r api.RouteState
	size := uint32(15 << 10)
	var buf []byte
	for i := 0; i < 4; i++ {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_INCLUDE_GATEWAYS|windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER,
			0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW {
			return r
		}
	}
	for a := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); a != nil; a = a.Next {
		if a.OperStatus != windows.IfOperStatusUp || a.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK {
			continue
		}
		for g := a.FirstGatewayAddress; g != nil; g = g.Next {
			sa := g.Address.Sockaddr
			if sa == nil {
				continue
			}
			switch sa.Addr.Family {
			case windows.AF_INET:
				r.IPv4 = true
				if r.Gateway == "" {
					p := (*windows.RawSockaddrInet4)(unsafe.Pointer(sa))
					r.Gateway = fmt.Sprintf("%d.%d.%d.%d", p.Addr[0], p.Addr[1], p.Addr[2], p.Addr[3])
				}
			case windows.AF_INET6:
				r.IPv6 = true
			}
		}
	}
	return r
}

// readMounts maps the drive roots that exist ("C:") to their file system.
func readMounts() map[string]string {
	m := map[string]string{}
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return m
	}
	for i := 0; i < 26; i++ {
		if mask&(1<<i) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		p, _ := windows.UTF16PtrFromString(root)
		var fs [64]uint16
		if err := windows.GetVolumeInformation(p, nil, 0, nil, nil, nil, &fs[0], uint32(len(fs))); err == nil {
			m[strings.TrimRight(root, `\`)] = windows.UTF16ToString(fs[:])
		} else {
			m[strings.TrimRight(root, `\`)] = ""
		}
	}
	return m
}

// mountPathOK: a drive root or a folder on one.
func mountPathOK(p string) bool { return winAbsPath(p) }

// mountKey is the form of a mount point that mountTable uses: "C:" for a drive
// (what readMounts reports), and the lower-case path of a folder, which is
// where one of the host's shares appears.
func mountKey(p string) string {
	if len(p) >= 2 && p[1] == ':' {
		if mp, err := api.NormalizeWindowsMountPoint(p); err == nil {
			if len(mp) == 2 {
				return mp
			}
			return strings.ToLower(mp)
		}
		return strings.ToUpper(p[:2]) + strings.ToLower(p[2:])
	}
	return p
}

// mountTable is the drives that exist, and the shares of the host that are
// mounted now: a folder is not mounted merely because its drive is there.
func (s *Server) mountTable() map[string]string {
	m := readMounts()
	if s.shares != nil {
		for mp := range s.shares.mounted() {
			m[mp] = "virtiofs"
			if len(mp) == 2 {
				m[strings.ToUpper(mp)] = "virtiofs"
			}
		}
	}
	return m
}

func isRootMount(string) bool { return false }
