//go:build !windows

package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// What makes programs of a Linux machine use the proxy: the environment (every login, and the services of systemd), apt, and
// dnf. Each file is the agent's own (it begins with the marker) or a block of lines that end with the marker; the agent only
// ever removes what has its marker, and a file of somebody else's under one of these names is left as it is, with a warning.

const egressMarker = "wei-egress"

func init() { extraCapabilities = append(extraCapabilities, api.CapEgress, api.CapEgressListen) }

const egressCanRun = true

type unixEgressSettings struct {
	root      string // "" for the real system (tests give a directory)
	systemd   func() bool
	systemctl func(args ...string)
}

func newEgressSettings(stateDir string) egressSettings {
	return &unixEgressSettings{
		systemd: func() bool { return detectInit() == "systemd" },
		systemctl: func(args ...string) {
			_, _ = runCmd(context.Background(), 20*time.Second, "systemctl", args...)
		},
	}
}

func (u *unixEgressSettings) p(path string) string { return filepath.Join(u.root, path) }

// proxyEnv is the variables for a proxy, in a stable order.
func proxyEnv(p api.EgressProxy) [][2]string {
	url := "http://127.0.0.1:" + strconv.Itoa(p.Port)
	no := strings.Join(noProxyList(p), ",")
	return [][2]string{
		{"http_proxy", url}, {"https_proxy", url}, {"HTTP_PROXY", url}, {"HTTPS_PROXY", url},
		{"no_proxy", no}, {"NO_PROXY", no},
	}
}

func (u *unixEgressSettings) Apply(p api.EgressProxy) ([]string, []string, error) {
	var what, warn []string
	var errs []error
	env := proxyEnv(p)

	// /etc/environment: read by PAM at login, for every session. A block of lines ending with the marker.
	if err := editBlock(u.p("/etc/environment"), func(cur string) string {
		var lines []string
		for _, kv := range env {
			lines = append(lines, kv[0]+"="+kv[1])
		}
		return setMarkedLines(cur, lines)
	}); err != nil {
		errs = append(errs, fmt.Errorf("/etc/environment: %w", err))
	} else {
		what = append(what, "/etc/environment")
	}

	// A shell's own: for the shells that do not read /etc/environment.
	if dirExists(u.p("/etc/profile.d")) {
		var b strings.Builder
		b.WriteString("# " + egressMarker + ": written by the wei agent; removed when the machine leaves proxy mode.\n")
		for _, kv := range env {
			b.WriteString("export " + kv[0] + "=" + kv[1] + "\n")
		}
		if w, err := writeOwned(u.p("/etc/profile.d/wei-egress.sh"), b.String(), 0o644); err != nil {
			errs = append(errs, err)
		} else if w {
			what = append(what, "/etc/profile.d")
		}
	}

	// apt asks for its own settings and does not read the environment of a service.
	if dirExists(u.p("/etc/apt/apt.conf.d")) {
		url := env[0][1]
		body := "// " + egressMarker + ": written by the wei agent; removed when the machine leaves proxy mode.\n" +
			"Acquire::http::Proxy \"" + url + "\";\nAcquire::https::Proxy \"" + url + "\";\n"
		if w, err := writeOwned(u.p("/etc/apt/apt.conf.d/99wei-egress"), body, 0o644); err != nil {
			errs = append(errs, err)
		} else if w {
			what = append(what, "apt")
		}
	}

	// dnf: one line in its [main] section.
	if fileExists(u.p("/etc/dnf/dnf.conf")) {
		switch _, w, err := setDnfProxy(u.p("/etc/dnf/dnf.conf"), env[0][1]); {
		case err != nil:
			errs = append(errs, err)
		case w != "":
			warn = append(warn, w)
		default:
			what = append(what, "dnf")
		}
	}

	// The services of systemd, and its user managers: DefaultEnvironment, read when systemd starts.
	if u.systemd() && dirExists(u.p("/etc/systemd")) {
		var pairs []string
		for _, kv := range env {
			pairs = append(pairs, `"`+kv[0]+"="+kv[1]+`"`)
		}
		body := "# " + egressMarker + ": written by the wei agent; removed when the machine leaves proxy mode.\n[Manager]\nDefaultEnvironment=" + strings.Join(pairs, " ") + "\n"
		changed := false
		for _, f := range []string{"/etc/systemd/system.conf.d/wei-egress.conf", "/etc/systemd/user.conf.d/wei-egress.conf"} {
			if err := os.MkdirAll(filepath.Dir(u.p(f)), 0o755); err != nil {
				errs = append(errs, err)
				continue
			}
			w, err := writeOwned(u.p(f), body, 0o644)
			if err != nil {
				errs = append(errs, err)
			}
			changed = changed || w
		}
		if changed && u.root == "" {
			u.systemctl("daemon-reexec")
		}
		what = append(what, "systemd services")
	}
	if len(what) == 0 && len(errs) == 0 {
		warn = append(warn, "no place to write the proxy settings was found")
	}
	return what, warn, errors.Join(errs...)
}

func (u *unixEgressSettings) Remove() error {
	var errs []error
	if err := editBlock(u.p("/etc/environment"), func(cur string) string { return setMarkedLines(cur, nil) }); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	changed := false
	for _, f := range []string{"/etc/profile.d/wei-egress.sh", "/etc/apt/apt.conf.d/99wei-egress", "/etc/systemd/system.conf.d/wei-egress.conf", "/etc/systemd/user.conf.d/wei-egress.conf"} {
		w, err := removeOwned(u.p(f))
		if err != nil {
			errs = append(errs, err)
		}
		if w && strings.Contains(f, "systemd") {
			changed = true
		}
	}
	if fileExists(u.p("/etc/dnf/dnf.conf")) {
		if _, _, err := setDnfProxy(u.p("/etc/dnf/dnf.conf"), ""); err != nil {
			errs = append(errs, err)
		}
	}
	if changed && u.root == "" && u.systemd != nil && u.systemd() {
		u.systemctl("daemon-reexec")
	}
	return errors.Join(errs...)
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// writeOwned writes a file whose first line carries the marker. A file of that name that does not have the marker is
// somebody else's: it is left alone and the error says so. It reports whether the file changed.
func writeOwned(path, body string, mode os.FileMode) (bool, error) {
	cur, err := os.ReadFile(path)
	if err == nil {
		if string(cur) == body {
			return false, nil
		}
		if !strings.Contains(firstLine(string(cur)), egressMarker) {
			return false, fmt.Errorf("%s exists and is not the agent's: left as it is", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := writeFileAtomic(path, []byte(body), mode); err != nil {
		return false, err
	}
	return true, nil
}

// removeOwned removes a file the agent wrote, and only that.
func removeOwned(path string) (bool, error) {
	cur, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !strings.Contains(firstLine(string(cur)), egressMarker) {
		return false, nil
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	return true, nil
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// editBlock rewrites a file through fn, keeping its mode; a file that does not exist is made (and removed again when fn gives
// an empty text for a file the agent made).
func editBlock(path string, fn func(cur string) string) error {
	cur, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	next := fn(string(cur))
	if exists && next == string(cur) {
		return nil
	}
	if !exists {
		if next == "" {
			return os.ErrNotExist
		}
		return writeFileAtomic(path, []byte(next), 0o644)
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	return writeFileAtomic(path, []byte(next), mode)
}

// setMarkedLines returns text with the lines that end with the marker replaced by lines (each given the marker). No lines
// removes them. Every other line stays as it was.
func setMarkedLines(text string, lines []string) string {
	return setMarkedLinesFor(text, egressMarker, lines)
}

// setMarkedLinesFor is setMarkedLines for the lines of one marker: the settings of the proxy and those of the CA do not touch each other's.
func setMarkedLinesFor(text, marker string, lines []string) string {
	var keep []string
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if strings.HasSuffix(strings.TrimSpace(l), "# "+marker) {
			continue
		}
		keep = append(keep, l)
	}
	if len(keep) == 1 && keep[0] == "" {
		keep = nil
	}
	for _, l := range lines {
		keep = append(keep, l+" # "+marker)
	}
	if len(keep) == 0 {
		return ""
	}
	return strings.Join(keep, "\n") + "\n"
}

// setDnfProxy puts "proxy=url" under [main] of dnf.conf (with a comment line that carries the marker), or takes it away
// when url is empty. A proxy that somebody else set is left alone, and the warning says so.
func setDnfProxy(path, url string) (changed bool, warn string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, "", err
	}
	lines := strings.Split(string(b), "\n")
	var out []string
	inMain, haveMain, foreign := false, false, false
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		t := strings.TrimSpace(l)
		if strings.Contains(t, egressMarker) && strings.HasPrefix(t, "#") {
			if i+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "proxy=") {
				i++
			}
			continue
		}
		if strings.HasPrefix(t, "[") {
			inMain = t == "[main]"
			haveMain = haveMain || inMain
			out = append(out, l)
			if inMain && url != "" {
				out = append(out, "# "+egressMarker+": written by the wei agent; removed when the machine leaves proxy mode.", "proxy="+url)
			}
			continue
		}
		if inMain && strings.HasPrefix(t, "proxy=") {
			foreign = true
		}
		out = append(out, l)
	}
	if url != "" && !haveMain {
		return false, "/etc/dnf/dnf.conf has no [main] section: dnf is not pointed at the proxy (programs that read the environment are)", nil
	}
	if url != "" && foreign {
		// Somebody's own proxy line: ours is not written, theirs stays.
		return false, "/etc/dnf/dnf.conf sets a proxy of its own: dnf keeps it", nil
	}
	next := strings.Join(out, "\n")
	if next == string(b) {
		return false, "", nil
	}
	return true, "", writeFileAtomic(path, []byte(next), 0o644)
}

// newRootedEgressSettings writes under a directory and runs no command (tests).
func newRootedEgressSettings(root string) egressSettings {
	return &unixEgressSettings{root: root, systemd: func() bool { return true }, systemctl: func(...string) {}}
}
