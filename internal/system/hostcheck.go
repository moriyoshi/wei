package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/legacy"
	"github.com/moriyoshi/wei/internal/product"
)

const (
	// IncusOSStateDir is the directory whose existence puts incusd into IncusOS
	// mode when it starts.
	IncusOSStateDir = "/var/lib/incus-os"
	// IncusOSSocket is where incusd's /os proxy connects.
	IncusOSSocket = "/run/incus-os/unix.socket"
	// markerName is the file that tells our state directory from a real one.
	markerName = ".wei"
	// EnvironmentKey is added to GET /1.0's environment so a probe can tell our
	// API from the real one.
	EnvironmentKey = "wei"
	// legacyEnvironmentKey is the key the daemon of the name before wei added.
	legacyEnvironmentKey = "incus_provision"
)

// Signal is one observation about whether this is a genuine IncusOS.
type Signal struct {
	Name    string
	Genuine bool // true when this alone says "real IncusOS (or something we must not touch)"
	Detail  string
}

// DirState classifies /var/lib/incus-os.
type DirState string

// Directory classifications. Only Absent, Ours and Empty may be used.
const (
	DirAbsent  DirState = "absent"
	DirOurs    DirState = "ours"
	DirEmpty   DirState = "empty"
	DirForeign DirState = "foreign"
)

// HostReport is the outcome of CheckHost.
type HostReport struct {
	Signals []Signal
	Dir     DirState
}

// Genuine returns the signals that forbid enabling the API.
func (r HostReport) Genuine() []Signal {
	var s []Signal
	for _, x := range r.Signals {
		if x.Genuine {
			s = append(s, x)
		}
	}
	return s
}

// RealIncusOSError is returned when the host looks like a genuine IncusOS.
type RealIncusOSError struct{ Report HostReport }

func (e *RealIncusOSError) Error() string {
	var parts []string
	for _, s := range e.Report.Genuine() {
		parts = append(parts, s.Name+": "+s.Detail)
	}
	return "refusing to enable the IncusOS-compatible API: this host looks like a real IncusOS or " +
		"already has an IncusOS state directory that isn't ours (" + strings.Join(parts, "; ") +
		"); incus-osd owns that API here"
}

// ProbeResult describes whatever listens on the IncusOS socket.
type ProbeResult struct {
	Live bool   // something accepted the connection
	Ours bool   // it answered with our marker
	Name string // its reported os_name, if any
}

// CheckOptions configures CheckHost.
type CheckOptions struct {
	// Root is the filesystem prefix (tests). Default "/".
	Root string
	// Probe inspects the socket. Default: connect to Root+IncusOSSocket.
	Probe func(ctx context.Context, socketPath string) ProbeResult
}

// Known files of a genuine IncusOS state directory (incus-osd's own).
func genuineStateFile(name string) bool {
	return name == "state.txt" || name == "keys" || strings.HasPrefix(name, "tpm-auth.")
}

// incusosBinaries are places incus-osd installs itself or its unit.
var incusosPaths = []string{
	"usr/sbin/incus-osd", "usr/bin/incus-osd", "usr/libexec/incus-osd", "usr/lib/incus-osd",
	"usr/lib/systemd/system/incus-osd.service", "etc/systemd/system/incus-osd.service",
	"lib/systemd/system/incus-osd.service",
}

// CheckHost gathers independent signals. No single one decides alone in the
// "safe" direction: a host is accepted only if none of them says genuine, and
// the operating system name is only one of them, because it's the easiest to
// fake or to get wrong.
func CheckHost(ctx context.Context, o CheckOptions) HostReport {
	root := o.Root
	if root == "" {
		root = "/"
	}
	var rep HostReport
	add := func(name string, genuine bool, detail string) {
		rep.Signals = append(rep.Signals, Signal{Name: name, Genuine: genuine, Detail: detail})
	}

	// 1. os-release, in every place a distribution may put it.
	for _, p := range []string{"etc/os-release", "usr/lib/os-release", "lib/os-release"} {
		data, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			continue
		}
		r := ParseOSRelease(string(data))
		low := strings.ToLower(r.ID + " " + r.Name + " " + r.PrettyName + " " + r.ImageID)
		if strings.Contains(low, "incus-os") || strings.Contains(low, "incusos") || strings.Contains(low, "incus os") {
			add("os-release", true, fmt.Sprintf("/%s names IncusOS (ID=%q NAME=%q)", p, r.ID, r.Name))
		}
	}

	// 2. incus-osd's files and unit.
	for _, p := range incusosPaths {
		if _, err := os.Lstat(filepath.Join(root, p)); err == nil {
			add("incus-osd", true, "/"+p+" exists")
		}
	}

	// 3. The state directory, and whether the marker in it is ours.
	rep.Dir = classifyDir(root, add)

	// 4. Whatever is listening on the IncusOS socket.
	probe := o.Probe
	if probe == nil {
		probe = probeSocket
	}
	sock := filepath.Join(root, IncusOSSocket)
	if _, err := os.Lstat(sock); err == nil {
		pr := probe(ctx, sock)
		switch {
		case pr.Live && pr.Ours:
			add("socket", false, "another wei daemon is listening on "+IncusOSSocket)
		case pr.Live:
			add("socket", true, fmt.Sprintf("something that isn't wei answers on %s (os_name=%q)", IncusOSSocket, pr.Name))
		}
	}
	return rep
}

func classifyDir(root string, add func(string, bool, string)) DirState {
	dir := filepath.Join(root, IncusOSStateDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return DirAbsent
	}
	if err != nil {
		add("state-dir", true, fmt.Sprintf("can't read %s: %v", IncusOSStateDir, err))
		return DirForeign
	}
	hasMarker, foreign := false, []string{}
	markerOK := true
	for _, e := range entries {
		if e.Name() == markerName || e.Name() == legacy.IncusOSMarker {
			// The marker of the name before wei is ours as well; EnsureMarker replaces it.
			hasMarker = true
			markerOK = markerOK && validMarker(filepath.Join(dir, e.Name()))
			continue
		}
		foreign = append(foreign, e.Name())
	}
	markerOK = hasMarker && markerOK
	realFiles := 0
	for _, n := range foreign {
		if genuineStateFile(n) {
			realFiles++
			add("state-dir", true, IncusOSStateDir+"/"+n+" is part of a real IncusOS state")
		}
	}
	switch {
	case len(foreign) == 0 && markerOK:
		return DirOurs
	case len(foreign) == 0 && !hasMarker:
		return DirEmpty
	case len(foreign) == 0: // a marker we can't vouch for
		add("state-dir", true, IncusOSStateDir+"/"+markerName+" isn't ours")
		return DirForeign
	default:
		if realFiles == 0 {
			add("state-dir", true, fmt.Sprintf("%s contains %s that wei didn't create", IncusOSStateDir, strings.Join(foreign, ", ")))
		}
		return DirForeign
	}
}

type marker struct {
	Product string `json:"product"`
	Note    string `json:"note"`
}

func validMarker(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var m marker
	if json.NewDecoder(io.LimitReader(f, 4<<10)).Decode(&m) != nil {
		return false
	}
	return m.Product == product.Name || m.Product == legacy.Name
}

// Verify returns a *RealIncusOSError if the host must not run the API.
func (r HostReport) Verify() error {
	if len(r.Genuine()) > 0 {
		return &RealIncusOSError{Report: r}
	}
	return nil
}

// EnsureMarker creates /var/lib/incus-os with our marker, which switches
// incusd into IncusOS mode the next time it starts. It refuses on a real or
// foreign directory, never overwrites anything, and is safe to repeat and to
// interrupt: the marker is written whole through a rename.
func EnsureMarker(root string, rep HostReport) error {
	if err := rep.Verify(); err != nil {
		return err
	}
	if rep.Dir == DirForeign {
		return errors.New(IncusOSStateDir + " exists and isn't ours; not touching it")
	}
	if root == "" {
		root = "/"
	}
	dir := filepath.Join(root, IncusOSStateDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, markerName)
	old := filepath.Join(dir, legacy.IncusOSMarker)
	if validMarker(path) {
		removeIfOurs(old)
		return nil
	}
	body, _ := json.Marshal(marker{Product: product.Name, Note: "created by " + product.DaemonName +
		" so that incusd serves /os; not a real IncusOS"})
	tmp, err := os.CreateTemp(dir, ".marker-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if _, err := tmp.Write(append(body, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	removeIfOurs(old) // the marker of the name before wei
	return nil
}

// removeIfOurs deletes a marker file that names this product (or its old name), and nothing else.
func removeIfOurs(path string) {
	if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && validMarker(path) {
		_ = os.Remove(path)
	}
}

// WithdrawMarker removes the state directory if, and only if, it is exactly
// what EnsureMarker made: our marker and nothing else. Use it when the API is
// switched off, so incusd leaves IncusOS mode at its next start.
func WithdrawMarker(root string) error {
	if root == "" {
		root = "/"
	}
	dir := filepath.Join(root, IncusOSStateDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) != 1 || (entries[0].Name() != markerName && entries[0].Name() != legacy.IncusOSMarker) ||
		!validMarker(filepath.Join(dir, entries[0].Name())) {
		return nil // not ours; leave it
	}
	if err := os.Remove(filepath.Join(dir, entries[0].Name())); err != nil {
		return err
	}
	return os.Remove(dir)
}

func probeSocket(ctx context.Context, socketPath string) ProbeResult {
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socketPath)
			},
			DisableKeepAlives: true,
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://incus-os/1.0", nil)
	if err != nil {
		return ProbeResult{}
	}
	resp, err := client.Do(req)
	if err != nil {
		// Refused or missing means stale socket: nobody is there.
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) {
			return ProbeResult{}
		}
		// Anything else (a timeout, garbage) means something is listening.
		return ProbeResult{Live: true}
	}
	defer resp.Body.Close()
	var env struct {
		Metadata struct {
			Environment map[string]any `json:"environment"`
		} `json:"metadata"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env)
	pr := ProbeResult{Live: true}
	pr.Name, _ = env.Metadata.Environment["os_name"].(string)
	_, pr.Ours = env.Metadata.Environment[EnvironmentKey]
	if _, old := env.Metadata.Environment[legacyEnvironmentKey]; old {
		pr.Ours = true // a daemon of the name before wei
	}
	return pr
}
