//go:build !windows

package guest

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func isRoot() bool { return os.Geteuid() == 0 }

// exeInfo hashes the running image once. /proc/self/exe stays valid after an
// upgrade replaced the file on disk, so the hash always describes this
// process, not whatever is installed now.
func (s *Server) exeInfo() (path, sum string) {
	s.exeOnce.Do(func() {
		s.exePath, _ = os.Readlink("/proc/self/exe")
		s.exePath = strings.TrimSuffix(s.exePath, " (deleted)")
		f, err := os.Open("/proc/self/exe")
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

// DetectInit names the init system that booted this guest.
func DetectInit() string { return detectInit() }

func detectInit() string {
	if st, err := os.Stat("/run/systemd/system"); err == nil && st.IsDir() {
		return "systemd"
	}
	if st, err := os.Stat("/run/openrc"); err == nil && st.IsDir() {
		return "openrc"
	}
	return "none"
}

func readOSInfo() api.OSInfo {
	var o api.OSInfo
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), "=")
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
				v = v[1 : len(v)-1]
			}
			switch k {
			case "ID":
				o.ID = v
			case "ID_LIKE":
				o.IDLike = v
			case "NAME":
				o.Name = v
			case "PRETTY_NAME":
				o.PrettyName = v
			case "VERSION":
				o.Version = v
			case "VERSION_ID":
				o.VersionID = v
			}
		}
		f.Close()
		break
	}
	var u syscall.Utsname
	if syscall.Uname(&u) == nil {
		var b []byte
		for _, c := range u.Release {
			if c == 0 {
				break
			}
			b = append(b, byte(c))
		}
		o.Kernel = string(b)
	}
	return o
}

func bootState(ctx context.Context) api.BootState {
	switch init := detectInit(); init {
	case "systemd":
		// is-system-running exits non-zero for everything but "running", so
		// the output, not the exit code, carries the answer.
		out, _ := runCmd(ctx, 5*time.Second, "systemctl", "is-system-running")
		state := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
		b := api.BootState{Init: init, State: state}
		switch state {
		case "running", "degraded":
			// A failed unit must not hold up provisioning; degraded is how
			// most real images finish booting.
			b.Done = true
		case "starting", "initializing":
			b.Detail = "waiting for start-up jobs to finish"
		case "maintenance", "stopping":
			b.Detail = "system is in " + state + " mode"
		default:
			b.State = "unknown"
			b.Detail = "unexpected systemctl output: " + state
		}
		return b
	case "openrc":
		b := api.BootState{Init: init, State: "unknown"}
		level, _ := os.ReadFile("/run/openrc/softlevel")
		starting, _ := os.ReadDir("/run/openrc/starting")
		b.State = strings.TrimSpace(string(level))
		switch {
		case len(starting) > 0:
			b.Detail = "services are still starting"
		case b.State == "default":
			b.Done = true
		default:
			b.Detail = "runlevel " + strconv.Quote(b.State) + " is not default yet"
		}
		return b
	default:
		// Nothing supervises boot (a container started without an init, or a
		// bare image), so there is nothing to wait for.
		return api.BootState{Done: true, Init: "none", State: "none", Detail: "no init system detected"}
	}
}

func defaultRoute() api.RouteState {
	var r api.RouteState
	if f, err := os.Open("/proc/net/route"); err == nil {
		sc := bufio.NewScanner(f)
		sc.Scan() // header
		for sc.Scan() {
			c := strings.Fields(sc.Text())
			// Iface Destination Gateway Flags RefCnt Use Metric Mask
			if len(c) < 8 || c[1] != "00000000" || c[7] != "00000000" {
				continue
			}
			fl, _ := strconv.ParseUint(c[3], 16, 32)
			if fl&1 == 0 { // RTF_UP
				continue
			}
			r.IPv4 = true
			if gw, err := strconv.ParseUint(c[2], 16, 32); err == nil && gw != 0 && r.Gateway == "" {
				var b [4]byte
				binary.LittleEndian.PutUint32(b[:], uint32(gw))
				r.Gateway = net.IP(b[:]).String()
			}
		}
		f.Close()
	}
	if f, err := os.Open("/proc/net/ipv6_route"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			c := strings.Fields(sc.Text())
			// dest plen src plen nexthop metric refcnt use flags iface
			if len(c) < 10 || c[0] != strings.Repeat("0", 32) || c[1] != "00" {
				continue
			}
			fl, _ := strconv.ParseUint(c[8], 16, 32)
			if fl&1 != 0 && c[9] != "lo" { // RTF_UP, and not the unreachable default
				r.IPv6 = true
			}
		}
		f.Close()
	}
	return r
}

// readMounts maps mount points to file system types from mountinfo.
func readMounts() map[string]string {
	m := map[string]string{}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		c := strings.Fields(sc.Text())
		if len(c) < 10 {
			continue
		}
		sep := -1
		for i, x := range c {
			if x == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+1 >= len(c) {
			continue
		}
		m[unescapeMount(c[4])] = c[sep+1]
	}
	return m
}

func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// mountPathOK reports whether p can name a mount point here.
func mountPathOK(p string) bool { return strings.HasPrefix(p, "/") }

// mountKey is the form of a mount point that readMounts uses.
func mountKey(p string) string { return strings.TrimRight(p, "/") }

func isRootMount(p string) bool { return p == "/" }

// mountTable is what is mounted now, by mount point.
func (s *Server) mountTable() map[string]string { return readMounts() }
