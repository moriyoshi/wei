package imagecheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SelftestSchema is the version of the self-test's JSON.
const SelftestSchema = 1

// MaxSelftestBytes bounds what the daemon reads of the program's answer: the box is the host's, but what it holds is read as text a guest
// wrote, as everything a container says.
const MaxSelftestBytes = 16 << 10

// Selftest is what the plugin's program says of the inside of its container when it is started with --selftest: facts, which the daemon checks
// (Verify) against the requirements. The program decides nothing.
type Selftest struct {
	Schema  int    `json:"schema"`
	Plugin  string `json:"plugin"`
	Arch    string `json:"arch"`
	Account struct {
		Found bool   `json:"found"`
		Name  string `json:"name"`
		UID   int    `json:"uid"`
		GID   int    `json:"gid"`
		Home  string `json:"home"`
		Shell string `json:"shell"`
	} `json:"account"`
	// Home says whether the account's home directory exists.
	Home bool `json:"home"`
	Init struct {
		// Name is what PID 1 is (/proc/1/comm); State is what `systemctl is-system-running` says for systemd, and "" for another init.
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"init"`
	// Loopback says whether `lo` is up after the program raised it; NICs are the network interfaces other than lo.
	Loopback bool     `json:"loopback"`
	NICs     []string `json:"nics"`
	Programs []Found  `json:"programs"`
}

// Found is what the self-test found of one program the manifest needs.
type Found struct {
	Name    string `json:"name"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	// Error says why it is not usable: absent from the PATH, or a version that could not be read.
	Error string `json:"error,omitempty"`
}

// ParseSelftest reads the program's answer. It is strict: an unknown field, text after the object, more than MaxSelftestBytes or a wrong
// schema is an error. Text is cleaned of control characters.
func ParseSelftest(b []byte) (Selftest, error) {
	var st Selftest
	if len(b) > MaxSelftestBytes {
		return st, fmt.Errorf("the self-test's answer is longer than %d bytes", MaxSelftestBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return Selftest{}, fmt.Errorf("the self-test's answer is not what it should be: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Selftest{}, errors.New("the self-test's answer has text after its object")
	}
	if st.Schema != SelftestSchema {
		return Selftest{}, fmt.Errorf("the self-test is schema %d, and this daemon reads %d", st.Schema, SelftestSchema)
	}
	if len(st.NICs) > 64 || len(st.Programs) > 64 {
		return Selftest{}, errors.New("the self-test lists too many interfaces or programs")
	}
	st.Plugin, st.Arch = clean(st.Plugin), clean(st.Arch)
	st.Account.Name, st.Account.Home, st.Account.Shell = clean(st.Account.Name), clean(st.Account.Home), clean(st.Account.Shell)
	st.Init.Name, st.Init.State = clean(st.Init.Name), clean(st.Init.State)
	for i := range st.NICs {
		st.NICs[i] = clean(st.NICs[i])
	}
	for i := range st.Programs {
		p := &st.Programs[i]
		p.Name, p.Path, p.Version, p.Error = clean(p.Name), clean(p.Path), clean(p.Version), clean(p.Error)
	}
	return st, nil
}

// clean keeps printable text of one line, at most 120 runes.
func clean(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r < ' ' || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 || (r >= 0x200b && r <= 0x200f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			continue
		}
		if n++; n > 120 {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// shells that are no login.
var noLogin = []string{"/usr/sbin/nologin", "/sbin/nologin", "/bin/false", "/usr/bin/false"}

// Verify says which requirements the self-test's facts do not meet. needs are the manifest's needs_programs, parsed.
func Verify(st Selftest, plugin string, needs []Need) Problems {
	var ps Problems
	add := func(req, format string, args ...any) { ps = append(ps, Problem{req, fmt.Sprintf(format, args...)}) }
	if st.Plugin != plugin {
		add(ReqSelftest, "the program answered for %q, and the plugin is %s", st.Plugin, plugin)
	}
	a := st.Account
	switch {
	case !a.Found || a.Name != Account:
		add(ReqAccount, "the box has no account %s", Account)
	case a.UID != AccountUID || a.GID != AccountGID:
		add(ReqAccount, "the account %s is %d:%d, and a plugin image has it as %d:%d", Account, a.UID, a.GID, AccountUID, AccountGID)
	case a.Home != AccountHome:
		add(ReqAccount, "the account %s has the home %s, not %s", Account, a.Home, AccountHome)
	case !st.Home:
		add(ReqAccount, "the directory %s is not in the box", AccountHome)
	case !slicesContains(noLogin, a.Shell):
		add(ReqAccount, "the account %s has the shell %q, which can log in (it has no shell: %s)", Account, a.Shell, strings.Join(noLogin, ", "))
	}
	switch {
	case st.Init.Name == "":
		add(ReqInit, "the program could not tell what PID 1 is")
	case st.Init.Name == "systemd" && st.Init.State != "running" && st.Init.State != "degraded":
		add(ReqInit, "systemd is %q: a unit waits for a network or fails (mask what waits for one in the recipe)", st.Init.State)
	}
	if !st.Loopback {
		add(ReqLoopback, "the loopback is down")
	}
	if len(st.NICs) > 0 {
		add(ReqNoNetwork, "the container has the network interface(s) %s", strings.Join(st.NICs, ", "))
	}
	byName := map[string]Found{}
	for _, f := range st.Programs {
		byName[f.Name] = f
	}
	for _, n := range needs {
		f, ok := byName[n.Name]
		switch {
		case !ok || f.Path == "" && f.Error == "":
			add(ReqPrograms, "%s is not in the box", n.Name)
		case f.Path == "":
			add(ReqPrograms, "%s is not in the box (%s)", n.Name, f.Error)
		case f.Version == "":
			add(ReqPrograms, "the version of %s (%s) could not be read", n.Name, f.Path)
		case n.Min != "" && Compare(f.Version, n.Min) < 0:
			add(ReqPrograms, "%s is %s, and the plugin needs %s or newer", n.Name, f.Version, n.Min)
		}
	}
	return ps
}

func slicesContains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// Run is what the plugin's program does for --selftest: it looks at its own container and answers with the facts. It raises the loopback
// first, as it does when it starts, so that the answer is about the container as the plugin would find it. needs are the names to look for.
func Run(plugin string, needs []Need) Selftest {
	var st Selftest
	st.Schema, st.Plugin, st.Arch = SelftestSchema, plugin, runtime.GOARCH
	if b, err := os.ReadFile("/etc/passwd"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Split(line, ":")
			if len(f) >= 7 && f[0] == Account {
				st.Account.Found, st.Account.Name = true, f[0]
				st.Account.UID, _ = strconv.Atoi(f[2])
				st.Account.GID, _ = strconv.Atoi(f[3])
				st.Account.Home, st.Account.Shell = f[5], f[6]
			}
		}
	}
	if fi, err := os.Stat(AccountHome); err == nil && fi.IsDir() {
		st.Home = true
	}
	if b, err := os.ReadFile("/proc/1/comm"); err == nil {
		st.Init.Name = strings.TrimSpace(string(b))
	}
	if st.Init.Name == "systemd" {
		ctx, cancel := contextWithTimeout(10 * time.Second)
		defer cancel()
		out, _ := exec.CommandContext(ctx, "systemctl", "is-system-running").Output() // exit status 1 for degraded and the others
		st.Init.State = strings.TrimSpace(string(out))
	}
	RaiseLoopback()
	st.Loopback = loopbackUp()
	st.NICs = []string{}
	if ents, err := os.ReadDir("/sys/class/net"); err == nil {
		for _, e := range ents {
			if e.Name() != "lo" {
				st.NICs = append(st.NICs, e.Name())
			}
		}
	}
	sort.Strings(st.NICs)
	st.Programs = []Found{}
	for _, n := range needs {
		st.Programs = append(st.Programs, find(n.Name))
	}
	return st
}

func loopbackUp() bool {
	b, err := os.ReadFile("/sys/class/net/lo/flags")
	if err != nil {
		return false
	}
	v, err := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(b)), "0x")), 16, 32)
	return err == nil && v&1 != 0
}

var versionInText = regexp.MustCompile(`[0-9]+(\.[0-9]+)+`)

// searchDirs is where a program is looked for: the fixed set of a Debian system, not the environment's PATH (the program is started by an agent
// whose PATH is whatever it was started with).
var searchDirs = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

func find(name string) Found {
	f := Found{Name: name}
	for _, d := range searchDirs {
		p := filepath.Join(d, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			f.Path = p
			break
		}
	}
	if f.Path == "" {
		f.Error = "not found in " + strings.Join(searchDirs, ":")
		return f
	}
	ctx, cancel := contextWithTimeout(10 * time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, f.Path, "--version").CombinedOutput()
	if len(out) > 4096 {
		out = out[:4096]
	}
	if m := versionInText.Find(out); m != nil {
		f.Version = string(m)
	} else if err != nil {
		f.Error = "--version failed: " + err.Error()
	} else {
		f.Error = "--version has no version in it"
	}
	return f
}

// InitStarting says whether the init reports that it has not finished starting (systemd's `initializing` and `starting`): a self-test made then says
// nothing yet about whether the box comes up with no network.
func InitStarting(st Selftest) bool {
	return st.Init.State == "starting" || st.Init.State == "initializing"
}
