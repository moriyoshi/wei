//go:build !windows

package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
)

func execEntry(t *testing.T, id, name, exec, wmclass string) *Entry {
	t.Helper()
	body := "[Desktop Entry]\nType=Application\nName=" + name + "\nExec=" + exec + "\n"
	if wmclass != "" {
		body += "StartupWMClass=" + wmclass + "\n"
	}
	return entryOf(t, id, body)
}

func win(id uint32, appID string, pid int) compositor.WindowInfo {
	return compositor.WindowInfo{ID: id, AppID: appID, PID: pid, Mapped: true}
}

func TestLinkByAppID(t *testing.T) {
	es := []*Entry{
		execEntry(t, "org.gnome.TextEditor", "Text Editor", "gnome-text-editor", ""),
		execEntry(t, "org.mozilla.firefox", "Firefox", "firefox", "firefox-esr"),
		execEntry(t, "org.example.Two", "Two", "two", ""),
		execEntry(t, "two", "Two again", "two", ""),
	}
	lk := NewLinker(es, nil, nil)
	cases := []struct {
		appID, app, match string
		also              []string
	}{
		{"org.gnome.TextEditor", "org.gnome.TextEditor", api.MatchID, nil},
		{"org.gnome.TextEditor.desktop", "org.gnome.TextEditor", api.MatchID, nil},
		{"firefox-esr", "org.mozilla.firefox", api.MatchID, nil}, // StartupWMClass
		{"texteditor", "org.gnome.TextEditor", api.MatchNear, nil},
		{"TextEditor", "org.gnome.TextEditor", api.MatchNear, nil},
		{"org.gnome.texteditor", "org.gnome.TextEditor", api.MatchNear, nil},
		{"text-editor", "org.gnome.TextEditor", api.MatchNear, nil},
		{"Firefox", "org.mozilla.firefox", api.MatchNear, nil},            // short name against reverse DNS
		{"gnome-text-editor", "org.gnome.TextEditor", api.MatchNear, nil}, // the program's name
		{"Two", "", api.MatchNear, []string{"org.example.Two", "two"}},    // two entries fit alike: no choice made
		{"nothing.at.all", "", "", nil},
		{"", "", "", nil},
		{"org", "", "", nil}, // a part of a name is no name
	}
	for _, c := range cases {
		l := lk.Link(win(1, c.appID, 0))
		if l.App != c.app || l.Match != c.match || !reflect.DeepEqual(l.Also, c.also) {
			t.Errorf("app_id %q: app %q match %q also %v, want %q %q %v", c.appID, l.App, l.Match, l.Also, c.app, c.match, c.also)
		}
	}
	// the exact ID beats a near one: "two" is an entry's ID, and also the last part of the other
	if l := lk.Link(win(1, "two", 0)); l.App != "two" || l.Match != api.MatchID {
		t.Fatalf("%+v", l)
	}
}

// The test's own process stands for a program with windows.
func TestLinkByProcess(t *testing.T) {
	me := os.Getpid()
	exe, _ := os.Executable()
	prog := filepath.Base(exe)
	pi, _ := readProc(me)
	if pi.Exe != prog || pi.Comm == "" || pi.PPID != os.Getppid() {
		t.Fatalf("%+v (exe %q)", pi, prog)
	}
	one := execEntry(t, "mine", "Mine", prog+" --run", "")
	other := execEntry(t, "other", "Other", "other-program", "")
	wrapped := execEntry(t, "wrapped", "Wrapped", "env FOO=1 "+prog, "")
	shell := execEntry(t, "shellish", "Shell", `sh -c "sleep 1"`, "")

	// the program's file, and a window that says nothing about itself
	lk := NewLinker([]*Entry{one, other, shell}, nil, nil)
	l := lk.Link(win(1, "", me))
	if l.App != "mine" || l.Match != api.MatchExe || l.PID != me || l.Process == "" {
		t.Fatalf("%+v", l)
	}
	// a window whose app_id names another entry is that entry's, whatever the process is
	l = lk.Link(win(1, "other", me))
	if l.App != "other" || l.Match != api.MatchID {
		t.Fatalf("%+v", l)
	}
	// two entries run the same program: no choice is made
	lk = NewLinker([]*Entry{one, wrapped}, nil, nil)
	l = lk.Link(win(1, "", me))
	if l.App != "" || l.Match != api.MatchExe || !reflect.DeepEqual(l.Also, []string{"mine", "wrapped"}) {
		t.Fatalf("%+v", l)
	}
	// a shell script's interpreter says nothing: nothing is linked by "sh"
	lk = NewLinker([]*Entry{shell}, nil, nil)
	if l = lk.Link(win(1, "", me)); l.App != "" || l.Match != "" {
		t.Fatalf("%+v", l)
	}
	// a process that is gone, and none at all
	if l = lk.Link(win(1, "", 2147483000)); l.App != "" || l.Process != "" {
		t.Fatalf("%+v", l)
	}
	if l = lk.Link(compositor.WindowInfo{ID: 1, Client: "foot"}); l.Process != "foot" {
		t.Fatalf("%+v", l)
	}
}

func TestLinkByOurStart(t *testing.T) {
	me := os.Getpid()
	es := []*Entry{execEntry(t, "started", "Started", "started-prog", ""), execEntry(t, "named", "Named", "named-prog", "")}
	starts := []Start{{PID: me, App: "started", Token: "tok", Alive: true}}

	// the process we started, with an app_id that fits nothing
	l := NewLinker(es, starts, nil).Link(win(1, "weird.id", me))
	if l.App != "started" || l.Match != api.MatchLaunch || l.Start == nil || l.ByToken {
		t.Fatalf("%+v", l)
	}
	// the token names a window of a program that is not ours
	l = NewLinker(es, starts, map[string][]uint32{"tok": {5}}).Link(win(5, "weird.id", 0))
	if l.App != "started" || l.Match != api.MatchLaunch || !l.ByToken {
		t.Fatalf("%+v", l)
	}
	// but what the window says about itself comes first
	l = NewLinker(es, starts, nil).Link(win(1, "named", me))
	if l.App != "named" || l.Match != api.MatchID || l.Start == nil {
		t.Fatalf("%+v", l)
	}
	// a start that ended does not claim a process that has its number now
	l = NewLinker(es, []Start{{PID: me, App: "started", Alive: false}}, nil).Link(win(1, "weird.id", me))
	if l.App != "" || l.Start != nil {
		t.Fatalf("%+v", l)
	}
	// a descendant of a program we started belongs to that start (for a launch that waits), not to its application
	l = NewLinker(es, []Start{{PID: os.Getppid(), App: "started", Alive: true}}, nil).Link(win(1, "weird.id", me))
	if l.App != "" || l.Start == nil || l.Start.PID != os.Getppid() {
		t.Fatalf("%+v", l)
	}
}

func TestLinkIsBoundedAndCleanOnHostileText(t *testing.T) {
	es := []*Entry{execEntry(t, "a", "A", "a", "")}
	for i := 0; i < 50; i++ {
		es = append(es, execEntry(t, fmt.Sprint("dup", i), "D", "dup", ""))
	}
	lk := NewLinker(es, nil, nil)
	l := lk.Link(win(1, strings.Repeat("dup", 500)+"\x00\x01", 0))
	if l.App != "" || len(l.Also) > api.MaxAppAlso {
		t.Fatalf("%+v", l)
	}
	w := describeWindow(compositor.WindowInfo{ID: 1, Title: "a\x1b[31mb\x00", AppID: "x\ny", Mapped: true}, WindowLink{Process: "p\x07q"})
	if strings.ContainsAny(w.Title+w.AppID+w.Process, "\x1b\x00\n\x07") {
		t.Fatalf("%+v", w)
	}
}
