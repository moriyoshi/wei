//go:build linux

package console

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func refusalOf(t *testing.T, err error) *Refusal {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("not a refusal: %v", err)
	}
	return r
}

func TestAGraphicalSessionIsFoundWithItsEnvironment(t *testing.T) {
	w := newWorld(t)
	w.graphical()
	tg, err := w.m.Resolve(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if tg.Name() != "dev" || tg.Session.ID != "c2" || tg.Locked != lockedUnknown {
		t.Fatalf("%+v", tg)
	}
	for k, want := range map[string]string{"DISPLAY": ":0", "XDG_CURRENT_DESKTOP": "GNOME", "LANG": "de_DE.UTF-8", "XAUTHORITY": "/run/user/1000/gdm/Xauthority"} {
		if tg.Env[k] != want {
			t.Errorf("%s = %q, want %q", k, tg.Env[k], want)
		}
	}
	if _, ok := tg.Env["SECRET_TOKEN"]; ok {
		t.Error("a variable that nobody asked for was taken over")
	}
	if strings.Contains(strings.Join(tg.environ(), "\n"), "hunter2") {
		t.Error("it leaked into the environment of the program")
	}
}

func TestTheLeadersProcessesAreAskedFirstAndOnlyThoseOfTheUser(t *testing.T) {
	w := newWorld(t)
	w.graphical()
	cg := "/user.slice/user-1000.slice/session-c2.scope"
	// A process of another user (root's) in the scope, with a lower pid and
	// its own idea of the display, and an unrelated one with a higher pid.
	w.proc(50, 1, 0, cg, map[string]string{"DISPLAY": ":66", "XAUTHORITY": "/root/.Xauthority", "LANG": "C"})
	w.proc(300, 1, w.uid, cg, map[string]string{"DISPLAY": ":77", "LANG": "fr_FR.UTF-8"})
	w.scope(cg, 50, 100, 101, 300)
	tg, err := w.m.Resolve(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if tg.Env["DISPLAY"] != ":0" || tg.Env["LANG"] != "de_DE.UTF-8" || tg.Env["XAUTHORITY"] != "/run/user/1000/gdm/Xauthority" {
		t.Fatalf("the leader's tree was not first, or another user's value was taken: %v", tg.Env)
	}
}

func TestSessionsThatAreNotAGraphicalUsersAreRefusedWithAReason(t *testing.T) {
	cg := "/user.slice/user-1000.slice/session-c2.scope"
	for _, tc := range []struct {
		name string
		set  func(w *world)
		code string
		want string
	}{
		{"no seat file", func(w *world) { os.Remove(w.root + "/run/systemd/seats/seat0") }, api.CodeNoSession, "Nobody is signed in"},
		{"no logind", func(w *world) { os.RemoveAll(w.root + "/run/systemd") }, api.CodeNoGraphicalSession, "does not run systemd-logind"},
		{"nobody active", func(w *world) { w.seat("") }, api.CodeNoSession, "Nobody is signed in"},
		{"the greeter", func(w *world) { w.session("c2", map[string]string{"CLASS": "greeter"}) }, api.CodeNoSession, "Nobody is signed in"},
		{"a lock screen session", func(w *world) { w.session("c2", map[string]string{"CLASS": "lock-screen"}) }, api.CodeNoSession, "Nobody is signed in"},
		{"a session that is closing", func(w *world) { w.session("c2", map[string]string{"STATE": "closing"}) }, api.CodeNoSession, "Nobody is signed in"},
		{"not on seat0", func(w *world) { w.session("c2", map[string]string{"SEAT": "-"}) }, api.CodeNoSession, "Nobody is signed in"},
		{"a text login", func(w *world) { w.session("c2", map[string]string{"TYPE": "tty"}) }, api.CodeNoGraphicalSession, "text console"},
		{"an unspecified type", func(w *world) { w.session("c2", map[string]string{"TYPE": "unspecified"}) }, api.CodeNoGraphicalSession, "text console"},
		{"root", func(w *world) {
			w.session("c2", map[string]string{"UID": "0", "USER": "root"})
			w.proc(100, 1, 0, cg, nil)
			w.proc(101, 100, 0, cg, map[string]string{"DISPLAY": ":0"})
		}, api.CodeOtherUser, "never started as root"},
		{"a user nobody knows", func(w *world) { w.session("c2", map[string]string{"UID": "4242"}) }, api.CodeNoGraphicalSession, "unknown"},
		{"no display yet", func(w *world) {
			w.proc(101, 100, w.uid, cg, map[string]string{"LANG": "C"})
		}, api.CodeNoGraphicalSession, "no display yet"},
		{"an environment that can't be read", func(w *world) {
			if os.Getuid() == 0 {
				t.Skip("root reads everything")
			}
			w.proc(101, 100, w.uid, cg, map[string]string{"DISPLAY": ":0"})
			os.Chmod(w.root+"/proc/101/environ", 0)
			os.Chmod(w.root+"/proc/100/environ", 0)
		}, api.CodeNoGraphicalSession, "can't be looked at"},
		{"a leader that is gone", func(w *world) { os.RemoveAll(w.root + "/proc/100") }, api.CodeNoGraphicalSession, "not ready"},
		{"a leader in another cgroup than the scope", func(w *world) {
			w.proc(100, 1, w.uid, "/user.slice/user-1000.slice/session-c9.scope", nil)
		}, api.CodeNoGraphicalSession, "not ready"},
	} {
		w := newWorld(t)
		w.graphical()
		tc.set(w)
		_, err := w.m.Resolve(context.Background(), Options{})
		if err == nil {
			t.Errorf("%s: no refusal", tc.name)
			continue
		}
		r := refusalOf(t, err)
		if r.Code != tc.code || !strings.Contains(r.Msg, tc.want) {
			t.Errorf("%s: %s: %s", tc.name, r.Code, r.Msg)
		}
	}
}

func TestACommandStartsOnlyInTheMachinesOwnUsersSession(t *testing.T) {
	w := newWorld(t)
	w.graphical()
	for _, tc := range []struct {
		cmdUser string
		ok      bool
	}{{"dev", true}, {"", false}, {"alice", false}} {
		_, err := w.m.Resolve(context.Background(), Options{Command: true, CommandUser: tc.cmdUser})
		if (err == nil) != tc.ok {
			t.Errorf("command user %q: %v", tc.cmdUser, err)
		}
		if err != nil && refusalOf(t, err).Code != api.CodeOtherUser {
			t.Errorf("command user %q: %v", tc.cmdUser, err)
		}
	}
	// an application of the menu starts for whoever is signed in
	if _, err := w.m.Resolve(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
}

func TestALockedScreenIsNeverStartedInButItsMenuIsListed(t *testing.T) {
	w := newWorld(t)
	w.graphical()
	for _, tc := range []struct {
		hint     any
		start    bool
		wantLock string
	}{{false, true, lockedNo}, {true, false, lockedYes}} {
		bus := newFakeBus(t, func(m *message) (string, []any, string) {
			switch m.member {
			case "Hello":
				return "s", []any{":1.7"}, ""
			case "GetSession":
				return "o", []any{"/org/freedesktop/login1/session/c2"}, ""
			case "Get":
				return "v", []any{Variant{"b", tc.hint}}, ""
			}
			return "", nil, "org.freedesktop.DBus.Error.UnknownMethod"
		})
		w.m.SystemBus = bus.path
		tg, err := w.m.Resolve(context.Background(), Options{})
		if tc.start {
			if err != nil || tg.Locked != tc.wantLock {
				t.Fatalf("%v %+v", err, tg)
			}
		} else if err == nil || refusalOf(t, err).Code != api.CodeSecureDesktop {
			t.Fatalf("it went ahead behind the lock: %v", err)
		}
		// the menu is listed in either case
		if tg, err := w.m.Resolve(context.Background(), Options{Locked: true}); err != nil || tg.Locked != tc.wantLock {
			t.Fatalf("%v %+v", err, tg)
		}
		// and it is asked again just before a start
		first, _ := w.m.Resolve(context.Background(), Options{Locked: true})
		if err := w.m.Recheck(context.Background(), first, Options{}); (err == nil) != tc.start {
			t.Errorf("recheck: %v", err)
		}
		<-bus.calls // it was asked
	}
}

// A desktop that never tells logind about its lock, a logind that doesn't
// answer, and one that answers nonsense are all "not known": the start goes
// ahead, and the target says so.
func TestALockThatLogindCannotSayIsUnknownNotInvented(t *testing.T) {
	w := newWorld(t)
	w.graphical()
	for name, reply := range map[string]func(m *message) (string, []any, string){
		"an error": func(m *message) (string, []any, string) { return "", nil, "org.freedesktop.login1.NoSessionForPID" },
		"a string for a bool": func(m *message) (string, []any, string) {
			if m.member == "GetSession" {
				return "o", []any{"/org/freedesktop/login1/session/c2"}, ""
			}
			return "v", []any{Variant{"s", "yes"}}, ""
		},
		"a path outside login1": func(m *message) (string, []any, string) {
			if m.member == "Hello" {
				return "s", []any{":1.7"}, ""
			}
			if m.member == "GetSession" {
				return "o", []any{"/etc/passwd"}, ""
			}
			return "v", []any{Variant{"b", true}}, ""
		},
	} {
		bus := newFakeBus(t, reply)
		w.m.SystemBus = bus.path
		tg, err := w.m.Resolve(context.Background(), Options{})
		if err != nil || tg.Locked != lockedUnknown {
			t.Errorf("%s: %v %+v", name, err, tg)
		}
	}
	w.m.SystemBus = w.root + "/no-bus-here"
	if tg, err := w.m.Resolve(context.Background(), Options{}); err != nil || tg.Locked != lockedUnknown {
		t.Errorf("no bus: %v %+v", err, tg)
	}
}

func TestTheSessionChangingBeforeTheStartIsRefused(t *testing.T) {
	w := newWorld(t)
	w.graphical()
	tg, err := w.m.Resolve(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	// somebody else's session takes the screen
	cg := "/user.slice/user-2000.slice/session-c3.scope"
	w.session("c3", map[string]string{"UID": "2000", "USER": "alice", "LEADER": "200"})
	w.seat("c3")
	w.proc(200, 1, 2000, cg, map[string]string{"DISPLAY": ":1"})
	w.scope(cg, 200)
	err = w.m.Recheck(context.Background(), tg, Options{})
	if err == nil || !strings.Contains(refusalOf(t, err).Msg, "changed") {
		t.Fatalf("%v", err)
	}
	// the screen is gone
	os.Remove(w.root + "/run/systemd/seats/seat0")
	if err := w.m.Recheck(context.Background(), tg, Options{}); err == nil || refusalOf(t, err).Code != api.CodeNoSession {
		t.Fatalf("%v", err)
	}
}

func TestHostileFilesAndValuesAreRefusedOrLeftOut(t *testing.T) {
	cg := "/user.slice/user-1000.slice/session-c2.scope"
	t.Run("a seat that names a session by a path", func(t *testing.T) {
		w := newWorld(t)
		w.graphical()
		w.write("run/systemd/seats/seat0", kv(map[string]string{"ACTIVE": "../../etc/passwd"}))
		if _, err := w.m.Resolve(context.Background(), Options{}); err == nil {
			t.Fatal("it followed the path")
		}
	})
	t.Run("a session file that is far too big", func(t *testing.T) {
		w := newWorld(t)
		w.graphical()
		w.write("run/systemd/sessions/c2", "UID=1\n"+strings.Repeat("A=b\n", 100000))
		if _, err := w.m.Resolve(context.Background(), Options{}); err == nil {
			t.Fatal("it read it")
		}
	})
	t.Run("uids that are not numbers", func(t *testing.T) {
		for _, v := range []string{"-1", "1x", "99999999999999999999", "", " 1000"} {
			w := newWorld(t)
			w.graphical()
			w.session("c2", map[string]string{"UID": v})
			if _, err := w.m.Resolve(context.Background(), Options{}); err == nil {
				t.Errorf("uid %q was taken", v)
			}
		}
	})
	t.Run("values of the environment that are not what they say", func(t *testing.T) {
		for k, v := range map[string]string{
			"DISPLAY":                  ":0; reboot",
			"XAUTHORITY":               "relative/path",
			"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/../../etc/x",
			"XDG_RUNTIME_DIR":          "/run/user/0",
			"WAYLAND_DISPLAY":          "../../etc/passwd",
			"XDG_DATA_DIRS":            "/usr/share:relative",
			"LANG":                     "de_DE\n",
			"PATH":                     "bin:/usr/bin",
		} {
			w := newWorld(t)
			w.graphical()
			w.proc(101, 100, w.uid, cg, map[string]string{"DISPLAY": ":0", k: v})
			tg, err := w.m.Resolve(context.Background(), Options{})
			if k == "DISPLAY" {
				// a display that is not one is no display
				if err == nil || refusalOf(t, err).Code != api.CodeNoGraphicalSession {
					t.Errorf("DISPLAY=%q was taken over: %v", v, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s: %v", k, err)
			}
			if got, ok := tg.Env[k]; ok && got == v {
				t.Errorf("%s=%q was taken over", k, v)
			}
		}
	})
	t.Run("a pid in the scope that is another user's, or has gone", func(t *testing.T) {
		w := newWorld(t)
		w.graphical()
		w.proc(400, 1, 0, cg, map[string]string{"XAUTHORITY": "/root/.Xauthority"})
		w.scope(cg, 100, 101, 400, 999999)
		tg, err := w.m.Resolve(context.Background(), Options{})
		if err != nil || tg.Env["XAUTHORITY"] != "/run/user/1000/gdm/Xauthority" {
			t.Fatalf("%v %v", err, tg)
		}
	})
}
