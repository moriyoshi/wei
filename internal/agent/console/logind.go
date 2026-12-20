//go:build linux

package console

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Refusal is why a console can't take an application now. Code is one of the
// api.Code* words and Msg tells a model what to do about it.
type Refusal struct {
	Code string
	Msg  string
}

func (r *Refusal) Error() string { return r.Msg }

// Session is what logind says of a login session (the files in
// /run/systemd/sessions: logind's own state, which the guest can write if it
// is root, so every value is checked before it is used).
type Session struct {
	ID     string
	UID    int
	User   string
	Type   string // x11, wayland, tty, mir, unspecified, web
	Class  string // user, greeter, lock-screen, background, ...
	State  string // online, active, closing
	Seat   string
	Leader int
	Scope  string
	Active bool
	// Display is DISPLAY as logind recorded it ("" mostly).
	Display string
}

// Graphical is whether the session is one that shows a desktop.
func (s *Session) Graphical() bool { return s.Type == "x11" || s.Type == "wayland" || s.Type == "mir" }

// Logind reads logind's state under Root ("/" in the guest).
type Logind struct {
	Root string
}

func (l *Logind) path(p ...string) string {
	root := l.Root
	if root == "" {
		root = "/"
	}
	return filepath.Join(append([]string{root, "run/systemd"}, p...)...)
}

// maxStateFile bounds what is read of one state file.
const maxStateFile = 64 << 10

// readKV reads a KEY=value file (comment lines start with #).
func readKV(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	out := map[string]string{}
	sc := bufio.NewScanner(&limitedReader{f: f, n: maxStateFile})
	sc.Buffer(make([]byte, 0, 4096), 16384)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && len(out) < 256 {
			out[k] = v
		}
	}
	return out, nil
}

type limitedReader struct {
	f *os.File
	n int
}

func (r *limitedReader) Read(p []byte) (int, error) {
	if r.n <= 0 {
		return 0, fmt.Errorf("file too long")
	}
	if len(p) > r.n {
		p = p[:r.n]
	}
	n, err := r.f.Read(p)
	r.n -= n
	return n, err
}

// validSessionID is what logind makes ids of: letters and digits.
func validSessionID(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// Load reads one session.
func (l *Logind) Load(id string) (*Session, error) {
	if !validSessionID(id) {
		return nil, fmt.Errorf("not a session id")
	}
	kv, err := readKV(l.path("sessions", id))
	if err != nil {
		return nil, err
	}
	uid, err := strconv.Atoi(kv["UID"])
	if err != nil || uid < 0 || uid > 1<<31 {
		return nil, fmt.Errorf("session %s has no uid", id)
	}
	leader, _ := strconv.Atoi(kv["LEADER"])
	s := &Session{ID: id, UID: uid, User: kv["USER"], Type: kv["TYPE"], Class: kv["CLASS"], State: kv["STATE"],
		Seat: kv["SEAT"], Leader: leader, Scope: kv["SCOPE"], Active: kv["ACTIVE"] == "1", Display: kv["DISPLAY"]}
	return s, nil
}

// ActiveID is the id of the session that has seat0, from the seat's own
// file (ACTIVE), or else the only session on seat0 that says it is active.
func (l *Logind) ActiveID() (string, error) {
	seat, err := readKV(l.path("seats", "seat0"))
	if err != nil {
		if _, e := os.Stat(l.path("seats")); e != nil {
			return "", &Refusal{Code: "no_graphical_session", Msg: "This machine does not run systemd-logind, which is what tells who is signed in on its screen, so no application can be started there."}
		}
		return "", nil // no session has seat0 now
	}
	if id := seat["ACTIVE"]; id != "" {
		if !validSessionID(id) {
			return "", fmt.Errorf("logind names an odd active session")
		}
		return id, nil
	}
	var found []string
	for _, id := range strings.Fields(seat["SESSIONS"]) {
		if !validSessionID(id) {
			continue
		}
		if s, err := l.Load(id); err == nil && s.Seat == "seat0" && s.Active {
			found = append(found, id)
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	return "", nil
}
