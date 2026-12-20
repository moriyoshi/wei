//go:build linux

package console

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// System says where the things that are looked at are (all "/..." in the
// guest; a test points them at a folder it made).
type System struct {
	Proc   string // /proc
	Cgroup string // /sys/fs/cgroup
	Run    string // /run (for /run/user/UID)
}

func (s System) proc() string {
	if s.Proc == "" {
		return "/proc"
	}
	return s.Proc
}
func (s System) cgroup() string {
	if s.Cgroup == "" {
		return "/sys/fs/cgroup"
	}
	return s.Cgroup
}
func (s System) run() string {
	if s.Run == "" {
		return "/run"
	}
	return s.Run
}

// procInfo is what is read of a process.
type procInfo struct {
	pid, ppid, uid int
	start          string // field 22 of stat: tells a pid that was reused
}

func (s System) stat(pid int) (procInfo, bool) {
	b, err := os.ReadFile(filepath.Join(s.proc(), strconv.Itoa(pid), "stat"))
	if err != nil {
		return procInfo{}, false
	}
	// pid (comm) state ppid ...; comm may hold spaces and parentheses
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return procInfo{}, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 {
		return procInfo{}, false
	}
	ppid, _ := strconv.Atoi(f[1])
	st, err := os.ReadFile(filepath.Join(s.proc(), strconv.Itoa(pid), "status"))
	if err != nil {
		return procInfo{}, false
	}
	uid := -1
	for _, line := range strings.Split(string(st), "\n") {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			if g := strings.Fields(rest); len(g) > 0 {
				uid, _ = strconv.Atoi(g[0]) // the real uid
			}
			break
		}
	}
	return procInfo{pid: pid, ppid: ppid, uid: uid, start: f[19]}, true
}

// cgroupPath is the cgroup (v2) path of a process, "" if it has none.
func (s System) cgroupPath(pid int) string {
	b, err := os.ReadFile(filepath.Join(s.proc(), strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			return p
		}
	}
	return ""
}

// SessionCgroup is the cgroup directory of a session's scope and the pids
// in it, found from the leader's own cgroup, which must be the scope the
// session says it has (a guest that edits logind's files can't make us read
// another cgroup's processes: the leader's cgroup has to be that scope).
func (s System) SessionCgroup(sess *Session) (dir string, pids []int, err error) {
	cg := s.cgroupPath(sess.Leader)
	if cg == "" {
		return "", nil, fmt.Errorf("the session's leader (process %d) is gone", sess.Leader)
	}
	cg = filepath.Clean(cg)
	if !strings.HasPrefix(cg, "/") || sess.Scope == "" || filepath.Base(cg) != sess.Scope || !strings.HasSuffix(cg, ".scope") {
		return "", nil, fmt.Errorf("the session's leader is not in the scope %q the session says it has", sess.Scope)
	}
	dir = filepath.Join(s.cgroup(), cg)
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return "", nil, err
	}
	for _, f := range strings.Fields(string(b)) {
		if n, err := strconv.Atoi(f); err == nil && n > 1 && len(pids) < 4096 {
			pids = append(pids, n)
		}
	}
	return dir, pids, nil
}

// orderFrom orders pids by their distance from the leader: the leader, its
// children, theirs, then the rest by pid.
func (s System) orderFrom(leader int, pids []int) []int {
	in := map[int]bool{}
	kids := map[int][]int{}
	for _, p := range pids {
		in[p] = true
	}
	for _, p := range pids {
		if st, ok := s.stat(p); ok {
			kids[st.ppid] = append(kids[st.ppid], p)
		}
	}
	for _, k := range kids {
		sort.Ints(k)
	}
	var out []int
	seen := map[int]bool{}
	queue := []int{leader}
	for len(queue) > 0 && len(out) < len(pids)+1 {
		p := queue[0]
		queue = queue[1:]
		if seen[p] {
			continue
		}
		seen[p] = true
		if in[p] {
			out = append(out, p)
		}
		queue = append(queue, kids[p]...)
	}
	rest := append([]int(nil), pids...)
	sort.Ints(rest)
	for _, p := range rest {
		if !seen[p] {
			out = append(out, p)
		}
	}
	return out
}

// environOf reads the environment of a process that is still the same
// process of the same user after it was read.
func (s System) environOf(pid, uid int) (map[string]string, bool) {
	before, ok := s.stat(pid)
	if !ok || before.uid != uid {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(s.proc(), strconv.Itoa(pid), "environ"))
	if err != nil {
		return nil, false
	}
	after, ok := s.stat(pid)
	if !ok || after.uid != uid || after.start != before.start {
		return nil, false
	}
	if len(b) > 1<<20 {
		b = b[:1<<20]
	}
	out := map[string]string{}
	for _, kv := range bytes.Split(b, []byte{0}) {
		if k, v, ok := strings.Cut(string(kv), "="); ok && k != "" {
			out[k] = v
		}
	}
	return out, true
}

// The variables that are taken from the session's processes. Everything else
// of theirs is left behind.
var wantedEnv = []string{
	"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
	"XDG_SESSION_TYPE", "XDG_CURRENT_DESKTOP", "XDG_SESSION_DESKTOP", "XDG_DATA_DIRS", "XDG_CONFIG_DIRS",
	"XDG_DATA_HOME", "XDG_SESSION_ID", "XDG_SEAT", "XDG_VTNR", "LANG", "LANGUAGE", "LC_ALL", "LC_MESSAGES",
	"GTK_IM_MODULE", "QT_IM_MODULE", "XMODIFIERS", "PATH",
}

var (
	reDisplay = regexp.MustCompile(`^:[0-9]{1,3}(\.[0-9]{1,2})?$`)
	reWayland = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	reText    = regexp.MustCompile(`^[A-Za-z0-9_.@:;,+=/ -]{0,512}$`)
	reBus     = regexp.MustCompile(`^unix:(path|abstract)=[A-Za-z0-9_./-]{1,200}(,guid=[0-9a-f]{1,64})?$`)
)

func absClean(p string) bool {
	return len(p) > 0 && len(p) <= 256 && filepath.IsAbs(p) && filepath.Clean(p) == p && !strings.ContainsAny(p, "\x00\n\r:")
}

// cleanEnv keeps what is well formed for uid and says why not for the rest.
func (s System) cleanEnv(raw map[string]string, uid int) map[string]string {
	rt := filepath.Join(s.run(), "user", strconv.Itoa(uid))
	out := map[string]string{}
	for k, v := range raw {
		ok := false
		switch k {
		case "DISPLAY":
			ok = reDisplay.MatchString(v)
		case "WAYLAND_DISPLAY":
			ok = reWayland.MatchString(v) || absClean(v) && strings.HasPrefix(v, rt+"/")
		case "XDG_RUNTIME_DIR":
			// the user's own runtime directory, and nothing else
			ok = v == "/run/user/"+strconv.Itoa(uid) || v == rt
		case "XAUTHORITY":
			ok = absClean(v)
		case "DBUS_SESSION_BUS_ADDRESS":
			ok = reBus.MatchString(v) && !strings.Contains(v, "..")
		case "XDG_DATA_HOME":
			ok = absClean(v)
		case "XDG_DATA_DIRS", "XDG_CONFIG_DIRS", "PATH":
			ok = true
			parts := strings.Split(v, ":")
			if len(parts) > 32 {
				ok = false
			}
			for _, p := range parts {
				ok = ok && absClean(p)
			}
		case "XDG_SESSION_TYPE", "XDG_CURRENT_DESKTOP", "XDG_SESSION_DESKTOP", "XDG_SESSION_ID", "XDG_SEAT", "XDG_VTNR",
			"LANG", "LANGUAGE", "LC_ALL", "LC_MESSAGES", "GTK_IM_MODULE", "QT_IM_MODULE", "XMODIFIERS":
			ok = reText.MatchString(v)
		}
		if ok {
			out[k] = v
		}
	}
	return out
}

// Denied says whether a process of the session's user could not be looked at
// for lack of permission (an agent without CAP_SYS_PTRACE, which a VM's root
// has and a restricted container's does not): the difference between "the
// session is still starting" and "this agent can't see".
func (s System) Denied(sess *Session, pids []int) bool {
	for _, pid := range pids {
		if st, ok := s.stat(pid); !ok || st.uid != sess.UID {
			continue
		}
		if _, err := os.ReadFile(filepath.Join(s.proc(), strconv.Itoa(pid), "environ")); errors.Is(err, os.ErrPermission) {
			return true
		}
	}
	return false
}

// SessionEnv is the environment of a session's programs: for each wanted
// variable the value of the first process of the session, from its leader
// down, that has one and is still its user's. Values are checked.
func (s System) SessionEnv(sess *Session, pids []int) map[string]string {
	raw := map[string]string{}
	for _, pid := range s.orderFrom(sess.Leader, pids) {
		if len(raw) == len(wantedEnv) {
			break
		}
		env, ok := s.environOf(pid, sess.UID)
		if !ok {
			continue
		}
		for _, k := range wantedEnv {
			if v, have := env[k]; have && v != "" {
				if _, taken := raw[k]; !taken {
					raw[k] = v
				}
			}
		}
	}
	return s.cleanEnv(raw, sess.UID)
}
