package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func (s *Server) info() *api.Info {
	exe, hash := s.exeInfo()
	host, _ := os.Hostname()
	return &api.Info{
		AgentVersion:    api.BuildVersion,
		APIVersion:      api.APIVersion,
		ExeSHA256:       hash,
		ExePath:         exe,
		InstallPath:     s.installPath(),
		InstalledSHA256: s.installedHash(),
		PID:             os.Getpid(),
		StartedAt:       s.started,
		Arch:            runtime.GOARCH,
		Hostname:        host,
		Init:            detectInit(),
		OS:              readOSInfo(),
		Interfaces:      listInterfaces(),
		RunningJobs:     s.jobs.running(),
		Root:            isRoot(),
		Capabilities:    Capabilities(),
		Mux:             s.muxInfo(),
		License:         readLicense(),
	}
}

// installPath is where the host installs this system's agent.
func (s *Server) installPath() string {
	if s.opts.InstallPath != "" {
		return s.opts.InstallPath
	}
	if runtime.GOOS == "windows" {
		return api.LayoutFor(api.OSWindows).InstallPath
	}
	return api.LayoutFor(api.OSLinux).InstallPath
}

var (
	instMu    sync.Mutex
	instPath  string
	instSize  int64
	instMtime time.Time
	instSum   string
)

// installedHash is the hash of the file at the install path now, cached by its
// size and modification time (an upgrade replaces the file, so both change).
func (s *Server) installedHash() string {
	p := s.installPath()
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	instMu.Lock()
	defer instMu.Unlock()
	if instPath == p && instSize == st.Size() && instMtime.Equal(st.ModTime()) {
		return instSum
	}
	sum, err := SelfHash(p)
	if err != nil {
		return ""
	}
	instPath, instSize, instMtime, instSum = p, st.Size(), st.ModTime(), sum
	return sum
}

// SelfHash returns the SHA-256 of the file at path (used by `version`).
func SelfHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// reportedMTU is the MTU as the host takes it: 0 when it has no meaning (Windows
// says 4294967295 for its loopback interface).
func reportedMTU(m int) int {
	if m < 0 || m > 1<<20 {
		return 0
	}
	return m
}

func listInterfaces() []api.Interface {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make([]api.Interface, 0, len(ifs))
	for _, i := range ifs {
		e := api.Interface{
			Name:      i.Name,
			MAC:       strings.ToLower(i.HardwareAddr.String()),
			Up:        i.Flags&net.FlagUp != 0,
			Loopback:  i.Flags&net.FlagLoopback != 0,
			MTU:       reportedMTU(i.MTU),
			Addresses: []string{},
		}
		if addrs, err := i.Addrs(); err == nil {
			for _, a := range addrs {
				e.Addresses = append(e.Addresses, a.String())
			}
		}
		sort.Strings(e.Addresses)
		out = append(out, e)
	}
	return out
}

// ---- readiness ----

func (s *Server) readyOnce(ctx context.Context, q api.ReadyQuery) *api.Ready {
	r := &api.Ready{Ready: true}
	r.Boot = bootState(ctx)
	if !r.Boot.Done {
		r.Ready = false
		r.Problems = append(r.Problems, "boot not finished: "+r.Boot.State+" "+r.Boot.Detail)
	}

	ifs := listInterfaces()
	r.Network.Interfaces = ifs
	r.Network.Pending = s.net.pending(ifs)
	for _, p := range r.Network.Pending {
		r.Ready = false
		r.Problems = append(r.Problems, "network not ready: "+p)
	}

	r.DefaultRoute = defaultRoute()
	if q.DefaultRoute && !r.DefaultRoute.IPv4 && !r.DefaultRoute.IPv6 {
		r.Ready = false
		r.Problems = append(r.Problems, "no default route")
	}

	if len(q.Mounts) > 0 {
		mounts := s.mountTable()
		for _, p := range q.Mounts {
			ms := api.MountState{Path: p}
			if t, ok := mounts[mountKey(p)]; ok || isRootMount(p) {
				ms.Mounted, ms.FSType = true, t
			}
			if !ms.Mounted {
				r.Ready = false
				r.Problems = append(r.Problems, p+" is not mounted")
			}
			r.Mounts = append(r.Mounts, ms)
		}
	}
	return r
}
