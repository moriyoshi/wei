//go:build linux

package console

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Manager finds the graphical session that is on the machine's screen and
// starts programs in it. Everything it reads of the machine (logind's files,
// /proc, the cgroups) is the guest's word, so values are checked before they
// are used, and the user is whoever logind says is signed in, never root.
type Manager struct {
	Logind Logind
	Sys    System
	// SystemBus is the system bus socket (default /run/dbus/system_bus_socket),
	// asked whether the session is locked.
	SystemBus string
	// UserDir is where the user's runtime directories are (default /run/user).
	UserDir string
	// LookupUID finds a user by number (default: os/user).
	LookupUID func(uid int) (*user.User, error)
	Logf      func(string, ...any)
}

func (m *Manager) systemBus() string {
	if m.SystemBus != "" {
		return m.SystemBus
	}
	return "/run/dbus/system_bus_socket"
}

func (m *Manager) userDir() string {
	if m.UserDir != "" {
		return m.UserDir
	}
	return "/run/user"
}

func (m *Manager) lookup(uid int) (*user.User, error) {
	if m.LookupUID != nil {
		return m.LookupUID(uid)
	}
	return user.LookupId(strconv.Itoa(uid))
}

func (m *Manager) logf(f string, a ...any) {
	if m.Logf != nil {
		m.Logf(f, a...)
	}
}

// Lock states.
const (
	lockedNo      = "no"
	lockedYes     = "yes"
	lockedUnknown = "unknown"
)

// Target is a session found on the screen, with what a program needs to be
// started in it.
type Target struct {
	Session *Session
	User    *user.User
	Home    string
	Shell   string
	// Env holds the checked variables of the session's own programs (display,
	// runtime directory, session bus, ...). Never anything else of theirs.
	Env map[string]string
	// Locked is "yes", "no" or "unknown": a desktop that never tells logind
	// that it locks the screen can't be known to be locked.
	Locked string
}

// Name is the user's login name.
func (t *Target) Name() string { return t.User.Username }

func refuse(code, f string, a ...any) error {
	return &Refusal{Code: code, Msg: fmt.Sprintf(f, a...)}
}

const noSessionMsg = "Nobody is signed in on the machine's screen: it shows a sign-in screen or a text login, or is still starting. Sign in with screen_input (type the user's name and password there), then try again."

// Options say what a session is wanted for.
type Options struct {
	// Command is true for a program given as a command rather than as an
	// application of the menu: it may start only in the session of
	// CommandUser (the machine's own user; "" allows none).
	Command     bool
	CommandUser string
	// Locked allows a locked screen: for listing the menu, which starts
	// nothing.
	Locked bool
}

// Resolve finds the session on the screen and checks that programs may be
// started in it.
func (m *Manager) Resolve(ctx context.Context, o Options) (*Target, error) {
	id, err := m.Logind.ActiveID()
	if err != nil {
		var r *Refusal
		if errors.As(err, &r) {
			return nil, r
		}
		return nil, refuse(api.CodeNoSession, "%s", noSessionMsg)
	}
	if id == "" {
		return nil, refuse(api.CodeNoSession, "%s", noSessionMsg)
	}
	s, err := m.Logind.Load(id)
	if err != nil {
		return nil, refuse(api.CodeNoSession, "%s", noSessionMsg)
	}
	switch {
	case s.Seat != "seat0", s.State != "active" || !s.Active, s.Class == "greeter", s.Class == "lock-screen":
		return nil, refuse(api.CodeNoSession, "%s", noSessionMsg)
	case s.Class != "user":
		return nil, refuse(api.CodeNoSession, "%s", noSessionMsg)
	case !s.Graphical():
		return nil, refuse(api.CodeNoGraphicalSession, "The session on the screen (user %s) is a text console, not a graphical one (its type is %q). Start the desktop there with screen_input, or use a terminal.", userLabel(s), s.Type)
	}
	u, err := m.lookup(s.UID)
	if err != nil || u.Uid != strconv.Itoa(s.UID) || !api.ValidUserName(u.Username) {
		return nil, refuse(api.CodeNoGraphicalSession, "The user of the session on the screen (uid %d) is unknown on this machine.", s.UID)
	}
	if s.UID == 0 {
		return nil, refuse(api.CodeOtherUser, "root is signed in on the screen, and applications are never started as root: sign in as the machine's own user instead.")
	}
	if o.Command && (o.CommandUser == "" || u.Username != o.CommandUser) {
		return nil, refuse(api.CodeOtherUser, "The session on the screen is %s's, and a command may start only in the session of the machine's own user (%s). An application of the menu (app) can start in any user's session.", u.Username, orNone(o.CommandUser))
	}
	_, pids, err := m.Sys.SessionCgroup(s)
	if err != nil {
		return nil, refuse(api.CodeNoGraphicalSession, "The session on the screen (user %s) is not ready: %v.", u.Username, clip(err.Error(), 200))
	}
	env := m.Sys.SessionEnv(s, pids)
	if env["DISPLAY"] == "" && env["WAYLAND_DISPLAY"] == "" {
		if m.Sys.Denied(s, pids) {
			m.logf("the environment of the programs of session %s can't be read: permission denied (the agent lacks CAP_SYS_PTRACE?)", s.ID)
			return nil, refuse(api.CodeNoGraphicalSession, "The session on the screen (user %s) can't be looked at by this agent: permission denied reading its programs' environment.", u.Username)
		}
		return nil, refuse(api.CodeNoGraphicalSession, "The session on the screen (user %s) has no display yet: it is still starting. Take a screenshot and try again in a few seconds.", u.Username)
	}
	m.addRuntime(env, s.UID)
	t := &Target{Session: s, User: u, Env: env, Home: u.HomeDir, Shell: "/bin/sh"}
	if !absClean(t.Home) {
		t.Home = "/"
	}
	if absClean(userShell(u.Username)) {
		t.Shell = userShell(u.Username)
	}
	t.Locked = m.lockedState(ctx, s)
	if t.Locked == lockedYes && !o.Locked {
		return nil, locked(u.Username)
	}
	return t, nil
}

func locked(who string) error {
	return refuse(api.CodeSecureDesktop, "The screen of %s is locked: nothing is started behind a lock. Unlock it with screen_input (the password is the user's to give), then try again.", who)
}

func orNone(s string) string {
	if s == "" {
		return "not known"
	}
	return s
}

func userLabel(s *Session) string {
	if api.ValidUserName(s.User) {
		return s.User
	}
	return strconv.Itoa(s.UID)
}

// userShell is the login shell of a user from /etc/passwd ("" if unknown).
func userShell(name string) string {
	b, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, ":")
		if len(f) >= 7 && f[0] == name {
			return f[6]
		}
	}
	return ""
}

// addRuntime fills in the user's runtime directory and session bus when the
// session's programs did not say them but the machine has them.
func (m *Manager) addRuntime(env map[string]string, uid int) {
	rt := filepath.Join(m.userDir(), strconv.Itoa(uid))
	if env["XDG_RUNTIME_DIR"] == "" {
		if st, err := os.Lstat(rt); err == nil && st.IsDir() && ownedBy(st, uid) {
			env["XDG_RUNTIME_DIR"] = "/run/user/" + strconv.Itoa(uid)
		}
	}
	if env["DBUS_SESSION_BUS_ADDRESS"] == "" && env["XDG_RUNTIME_DIR"] != "" {
		if st, err := os.Lstat(filepath.Join(rt, "bus")); err == nil && st.Mode()&os.ModeSocket != 0 && ownedBy(st, uid) {
			env["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=" + env["XDG_RUNTIME_DIR"] + "/bus"
		}
	}
}

func ownedBy(st os.FileInfo, uid int) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(s.Uid) == uid
}

// lockedState asks logind whether the session says it is locked. A desktop
// that locks without telling logind (some window managers and lockers never
// do) is not known to be locked: then the answer is "unknown".
func (m *Manager) lockedState(ctx context.Context, s *Session) string {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, err := Dial(cctx, m.systemBus(), os.Getuid(), true)
	if err != nil {
		m.logf("console: logind is not reachable on the system bus: %v", err)
		return lockedUnknown
	}
	defer func() { _ = c.Close() }()
	const dest = "org.freedesktop.login1"
	r, err := c.Call(cctx, dest, "/org/freedesktop/login1", dest+".Manager", "GetSession", "s", s.ID)
	if err != nil || len(r) != 1 {
		return lockedUnknown
	}
	path, _ := r[0].(string)
	if !strings.HasPrefix(path, "/org/freedesktop/login1/session/") || len(path) > 200 {
		return lockedUnknown
	}
	r, err = c.Call(cctx, dest, path, "org.freedesktop.DBus.Properties", "Get", "ss", dest+".Session", "LockedHint")
	if err != nil || len(r) != 1 {
		return lockedUnknown
	}
	v, _ := r[0].(Variant)
	if b, ok := v.Val.(bool); ok && v.Sig == "b" {
		if b {
			return lockedYes
		}
		return lockedNo
	}
	return lockedUnknown
}

// Recheck is Resolve again, just before something is started: the session on
// the screen may have changed (another user, a lock) since it was found. It
// must find the same session.
func (m *Manager) Recheck(ctx context.Context, t *Target, o Options) error {
	n, err := m.Resolve(ctx, o)
	if err != nil {
		return err
	}
	if n.Session.ID != t.Session.ID || n.Session.UID != t.Session.UID || n.Session.Leader != t.Session.Leader {
		return refuse(api.CodeNoSession, "The session on the screen changed while the program was being started (now %s's). Look at the screen and try again.", n.User.Username)
	}
	t.Locked = n.Locked
	return nil
}
