//go:build linux

package console

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// world is a fake machine on disk: logind's files, /proc, the cgroup tree and
// the runtime directories, which the Manager reads below a temporary folder.
type world struct {
	t    *testing.T
	root string
	uid  int
	m    *Manager
}

func newWorld(t *testing.T) *world {
	t.Helper()
	root := t.TempDir()
	w := &world{t: t, root: root, uid: os.Getuid()}
	w.m = &Manager{
		Logind:    Logind{Root: root},
		Sys:       System{Proc: filepath.Join(root, "proc"), Cgroup: filepath.Join(root, "cg"), Run: filepath.Join(root, "run")},
		SystemBus: filepath.Join(root, "no-system-bus"),
		UserDir:   filepath.Join(root, "run/user"),
		LookupUID: func(uid int) (*user.User, error) {
			if uid != w.uid && uid != 0 && uid != 2000 {
				return nil, fmt.Errorf("no such user")
			}
			name := map[int]string{0: "root", 2000: "alice"}[uid]
			if uid == w.uid {
				name = "dev"
			}
			return &user.User{Uid: strconv.Itoa(uid), Gid: strconv.Itoa(uid), Username: name, HomeDir: "/home/" + name}, nil
		},
	}
	os.MkdirAll(filepath.Join(root, "run/systemd/sessions"), 0o755)
	os.MkdirAll(filepath.Join(root, "run/systemd/seats"), 0o755)
	os.MkdirAll(filepath.Join(root, "run/user", strconv.Itoa(w.uid)), 0o700)
	return w
}

func (w *world) write(rel, content string) {
	w.t.Helper()
	p := filepath.Join(w.root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func kv(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("# This is private data. Do not parse.\n")
	for _, k := range keys {
		b.WriteString(k + "=" + m[k] + "\n")
	}
	return b.String()
}

// session writes a session of the seat: a good graphical one unless over says
// otherwise (a value of "-" leaves the key out).
func (w *world) session(id string, over map[string]string) {
	m := map[string]string{"UID": strconv.Itoa(w.uid), "USER": "dev", "ACTIVE": "1", "STATE": "active", "TYPE": "x11", "CLASS": "user",
		"SEAT": "seat0", "LEADER": "100", "SCOPE": "session-" + id + ".scope"}
	for k, v := range over {
		if v == "-" {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	w.write("run/systemd/sessions/"+id, kv(m))
}

func (w *world) seat(active string) {
	m := map[string]string{"IS_SEAT0": "1", "CAN_GRAPHICAL": "1"}
	if active != "" {
		m["ACTIVE"] = active
		m["ACTIVE_UID"] = strconv.Itoa(w.uid)
		m["SESSIONS"] = active
	}
	w.write("run/systemd/seats/seat0", kv(m))
}

// proc writes a process: its stat, its status (uid) and its environment.
func (w *world) proc(pid, ppid, uid int, cg string, env map[string]string) {
	d := fmt.Sprintf("proc/%d/", pid)
	w.write(d+"stat", fmt.Sprintf("%d (a (odd) name) S %d 1 1 0 -1 4194560 100 0 0 0 0 0 0 0 20 0 1 0 %d 1000 1 0\n", pid, ppid, 5000+pid))
	w.write(d+"status", fmt.Sprintf("Name:\tx\nUid:\t%d\t%d\t%d\t%d\n", uid, uid, uid, uid))
	var e strings.Builder
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		e.WriteString(k + "=" + env[k] + "\x00")
	}
	w.write(d+"environ", e.String())
	w.write(d+"cgroup", "0::"+cg+"\n")
}

// scope lists the processes of a cgroup.
func (w *world) scope(cg string, pids ...int) {
	var b strings.Builder
	for _, p := range pids {
		b.WriteString(strconv.Itoa(p) + "\n")
	}
	w.write("cg"+cg+"/cgroup.procs", b.String())
}

// graphical makes a good session c2 on the seat with an X display.
func (w *world) graphical() {
	cg := "/user.slice/user-1000.slice/session-c2.scope"
	w.session("c2", nil)
	w.seat("c2")
	w.proc(100, 1, w.uid, cg, map[string]string{"HOME": "/home/dev"})
	w.proc(101, 100, w.uid, cg, map[string]string{
		"DISPLAY": ":0", "XAUTHORITY": "/run/user/1000/gdm/Xauthority", "XDG_RUNTIME_DIR": "/run/user/" + strconv.Itoa(w.uid),
		"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/" + strconv.Itoa(w.uid) + "/bus", "XDG_CURRENT_DESKTOP": "GNOME", "LANG": "de_DE.UTF-8",
		"XDG_DATA_DIRS": "/usr/share:/usr/local/share", "PATH": "/usr/local/bin:/usr/bin:/bin", "SECRET_TOKEN": "hunter2",
	})
	w.scope(cg, 100, 101)
}
