//go:build !windows

package desktop

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
)

// Tying windows to applications.
//
// A window says little about what it belongs to: an application id (app_id)
// that should be the desktop entry's ID but often is not, and the connection
// it came in on, whose process the kernel tells us. We never guess further
// than the evidence: a link has a level that says what it rests on (see
// api.DesktopWindow.AppMatch), and no evidence gives no link.
//
// The levels in order of trust, which is the order they are tried in:
//
//	id      app_id is the entry's ID (with or without ".desktop") or StartupWMClass
//	launch  we started the program for the entry, and the window is of that start:
//	        it passed the activation token we gave the program, or the process
//	        is the one we started
//	near    app_id differs from the ID, StartupWMClass, last part of the ID or
//	        the program's name only in case, dashes and underscores, or in being
//	        written as a reverse-DNS name against its last part
//	exe     the process's executable is the program the entry runs
//
// A descendant of a process we started is not linked to the application of
// that start by descent alone: a terminal's child is not the terminal. Descent
// only tells a launch that waits for its window which windows are its own
// (WindowLink.Start).

// ProcInfo is what is read from /proc about a window's process.
type ProcInfo struct {
	PID             int
	Comm            string // at most 15 bytes
	Exe             string // base name of the executable, "" when unreadable
	Argv0           string // base name of the first argument, or of the script for an interpreter
	PPID, PGrp, Sid int
	StartTicks      uint64
}

// readProc reads one process. ok is false when it is gone or unreadable.
func readProc(pid int) (ProcInfo, bool) {
	if pid <= 0 {
		return ProcInfo{}, false
	}
	p := "/proc/" + strconv.Itoa(pid)
	b, err := os.ReadFile(p + "/stat")
	if err != nil {
		return ProcInfo{}, false
	}
	i, j := strings.IndexByte(string(b), '('), strings.LastIndexByte(string(b), ')')
	if i < 0 || j < i {
		return ProcInfo{}, false
	}
	pi := ProcInfo{PID: pid, Comm: string(b[i+1 : j])}
	f := strings.Fields(string(b[j+1:]))
	if len(f) < 20 {
		return ProcInfo{}, false
	}
	pi.PPID, _ = strconv.Atoi(f[1])
	pi.PGrp, _ = strconv.Atoi(f[2])
	pi.Sid, _ = strconv.Atoi(f[3])
	pi.StartTicks, _ = strconv.ParseUint(f[19], 10, 64)
	if exe, err := os.Readlink(p + "/exe"); err == nil {
		pi.Exe = filepath.Base(strings.TrimSuffix(exe, " (deleted)"))
	}
	if cl, err := os.ReadFile(p + "/cmdline"); err == nil {
		args := strings.Split(strings.TrimRight(string(cl), "\x00"), "\x00")
		if len(args) > 0 {
			pi.Argv0 = filepath.Base(args[0])
			if interpreters[pi.Argv0] || interpreters[pi.Exe] {
				for _, a := range args[1:] {
					if !strings.HasPrefix(a, "-") {
						pi.Argv0 = filepath.Base(a)
						break
					}
				}
			}
		}
	}
	return pi, true
}

var interpreters = map[string]bool{"sh": true, "bash": true, "dash": true, "python": true, "python3": true,
	"perl": true, "ruby": true, "node": true, "java": true, "wish": true, "env": true}

// tooCommon are program names that tell nothing about the application.
var tooCommon = map[string]bool{"sh": true, "bash": true, "dash": true, "env": true, "python": true, "python3": true,
	"perl": true, "ruby": true, "node": true, "java": true, "flatpak": true, "snap": true, "xdg-open": true,
	"electron": true, "wine": true, "wine64": true, "appimage": true, "gtk-launch": true, "dbus-launch": true}

// ProcTable reads processes once per use and remembers them.
type ProcTable struct {
	m map[int]*ProcInfo
}

func (t *ProcTable) get(pid int) *ProcInfo {
	if t.m == nil {
		t.m = map[int]*ProcInfo{}
	}
	if p, ok := t.m[pid]; ok {
		return p
	}
	var out *ProcInfo
	if pi, ok := readProc(pid); ok {
		out = &pi
	}
	t.m[pid] = out
	return out
}

// chain lists a process and its ancestors, nearest first (at most 64).
func (t *ProcTable) chain(pid int) []*ProcInfo {
	var out []*ProcInfo
	seen := map[int]bool{}
	for len(out) < 64 && pid > 1 && !seen[pid] {
		seen[pid] = true
		p := t.get(pid)
		if p == nil {
			break
		}
		out = append(out, p)
		pid = p.PPID
	}
	return out
}

// Start is one program that this desktop started, for tying windows to it.
type Start struct {
	PID   int
	App   string // the entry's ID, "" for a command
	Name  string
	Token string // the activation token the program was given
	Alive bool
}

// WindowLink is what is known about whom a window belongs to.
type WindowLink struct {
	Process string
	PID     int
	App     string
	Match   string
	Also    []string
	// Start is the launch of ours that the window belongs to: by token or
	// process, whether or not it gave the window an application.
	Start *Start
	// ByToken is set when the window passed that launch's token.
	ByToken bool
}

// Linker ties windows to the entries that are shown.
type Linker struct {
	entries []*Entry
	starts  []Start
	tokens  map[string][]uint32 // start token -> windows that used it
	procs   *ProcTable
}

// NewLinker makes a linker for the entries (only those that are shown and can
// be started count), the programs we started, and the windows that passed
// each program's token.
func NewLinker(entries []*Entry, starts []Start, tokens map[string][]uint32) *Linker {
	var shown []*Entry
	for _, e := range entries {
		if e.Hidden == "" && !e.Terminal {
			shown = append(shown, e)
		}
	}
	return &Linker{entries: shown, starts: starts, tokens: tokens, procs: &ProcTable{}}
}

// execProgram is the program an entry runs: the first word of its Exec that
// is not env or an assignment, by its base name.
func execProgram(e *Entry) string {
	args, err := ExecArgs(e)
	if err != nil {
		return ""
	}
	for i, a := range args {
		if a == "env" && i == 0 {
			continue
		}
		if strings.Contains(a, "=") && !strings.ContainsRune(a, '/') && i < 3 {
			continue
		}
		return filepath.Base(a)
	}
	return ""
}

// norm folds the differences that make "TextEditor", "text-editor" and
// "texteditor" the same name.
func norm(s string) string {
	s = strings.ToLower(strings.TrimSuffix(s, ".desktop"))
	return strings.NewReplacer("-", "", "_", "", " ", "").Replace(s)
}

// lastPart is "TextEditor" of "org.gnome.TextEditor".
func lastPart(s string) string {
	s = strings.TrimSuffix(s, ".desktop")
	if i := strings.LastIndexByte(s, '.'); i >= 0 && i+1 < len(s) {
		return s[i+1:]
	}
	return s
}

func ids(es []*Entry) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.ID)
	}
	sort.Strings(out)
	return out
}

// Link ties one window.
func (l *Linker) Link(wi compositor.WindowInfo) WindowLink {
	out := WindowLink{PID: wi.PID}
	var self *ProcInfo
	var chain []*ProcInfo
	if wi.PID > 0 {
		self = l.procs.get(wi.PID)
		chain = l.procs.chain(wi.PID)
	}
	if self != nil {
		out.Process = cleanText(self.Comm, 64)
	} else if wi.Client != "" {
		out.Process = cleanText(wi.Client, 64)
	}
	set := func(match string, es []*Entry) {
		out.Match = match
		switch len(es) {
		case 0:
		case 1:
			out.App = es[0].ID
		default:
			out.Also = ids(es)
			if len(out.Also) > api.MaxAppAlso {
				out.Also = out.Also[:api.MaxAppAlso]
			}
		}
	}

	// our start: by token, or by the process we started
	var strong, tree *Start
	for i := range l.starts {
		s := &l.starts[i]
		for _, w := range l.tokens[s.Token] {
			if w == wi.ID {
				strong = s
				out.ByToken = true
			}
		}
		if strong == nil && wi.PID > 0 && s.PID == wi.PID && s.Alive { // a pid of a program that ended may be somebody else's now
			strong = s
		}
	}
	if strong == nil {
	walk:
		for _, p := range chain {
			for i := range l.starts {
				s := &l.starts[i]
				if (s.PID == p.PID && s.Alive) || p.PGrp == s.PID || p.Sid == s.PID {
					tree = s
					break walk
				}
			}
		}
		if tree == nil && self != nil {
			for i := range l.starts {
				if s := &l.starts[i]; self.PGrp == s.PID || self.Sid == s.PID {
					tree = s
					break
				}
			}
		}
	}
	if strong != nil {
		out.Start = strong
	} else {
		out.Start = tree
	}

	// id
	if a := wi.AppID; a != "" {
		var es []*Entry
		for _, e := range l.entries {
			if e.ID == a || e.ID == strings.TrimSuffix(a, ".desktop") || (e.StartupWMClass != "" && e.StartupWMClass == a) {
				es = append(es, e)
			}
		}
		if len(es) > 0 {
			set(api.MatchID, es)
			return out
		}
	}
	// launch, by the evidence about the window itself
	if strong != nil && strong.App != "" {
		for _, e := range l.entries {
			if e.ID == strong.App {
				set(api.MatchLaunch, []*Entry{e})
				return out
			}
		}
	}
	// near
	if a := wi.AppID; a != "" {
		na, nl := norm(a), norm(lastPart(a))
		var es []*Entry
		for _, e := range l.entries {
			cands := []string{e.ID, e.StartupWMClass, lastPart(e.ID), execProgram(e)}
			for _, c := range cands {
				if c == "" {
					continue
				}
				if nc := norm(c); nc != "" && (na == nc || nl == nc || (nl == norm(lastPart(c)) && lastPart(c) != c && len(nl) >= 3)) {
					es = append(es, e)
					break
				}
			}
		}
		if len(es) > 0 {
			set(api.MatchNear, es)
			return out
		}
	}
	// exe
	if self != nil {
		names := map[string]bool{}
		for _, n := range []string{self.Exe, self.Argv0, self.Comm} {
			if n != "" && !tooCommon[n] {
				names[n] = true
			}
		}
		var es []*Entry
		for _, e := range l.entries {
			p := execProgram(e)
			if p == "" || tooCommon[p] {
				continue
			}
			if names[p] || (len(p) > 15 && names[p[:15]]) {
				es = append(es, e)
			}
		}
		if len(es) > 0 {
			set(api.MatchExe, es)
			return out
		}
	}
	return out
}
