//go:build linux

package console

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// userManager is a fake systemd of a user, on the private socket the Manager
// looks for. states are what ActiveState says in turn (the last one stays).
type userManager struct {
	bus          *fakeBus
	mu           sync.Mutex
	states       []string
	status       int32 // ExecMainStatus
	code         int32 // ExecMainCode
	gone         bool  // GetUnit says there is no such unit
	queued       int   // how often the unit is looked at before its start job runs
	invalidFirst bool
	starts       []*message
	badPath      bool
}

func (w *world) userManager(states ...string) *userManager {
	u := &userManager{states: states, code: 1}
	sock := filepath.Join(w.root, "run/user", strconv.Itoa(w.uid), "systemd", "private")
	u.bus = newFakeBusAt(w.t, sock, func(m *message) (string, []any, string) {
		u.mu.Lock()
		defer u.mu.Unlock()
		switch m.member {
		case "StartTransientUnit":
			u.starts = append(u.starts, m)
			if u.invalidFirst && len(u.starts) == 1 {
				return "", nil, "org.freedesktop.DBus.Error.InvalidArgs"
			}
			// as systemd does: the program has the output file open at once
			if p := propString(m, "StandardOutputFileToAppend"); p != "" {
				if f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0); err == nil {
					f.WriteString("hello from the program\n")
					f.Close()
				}
			}
			return "o", []any{"/org/freedesktop/systemd1/job/1"}, ""
		case "GetUnit":
			if u.gone {
				return "", nil, "org.freedesktop.systemd1.NoSuchUnit"
			}
			if u.badPath {
				return "o", []any{"/etc/passwd"}, ""
			}
			return "o", []any{"/org/freedesktop/systemd1/unit/x_2eservice"}, ""
		case "GetAll":
			iface, _ := m.body[0].(string)
			code, mainPID := u.code, uint32(4321)
			if u.queued > 0 {
				// as systemd does: StartTransientUnit answers when the job is queued, and until the job runs the
				// unit is inactive and its process has no pid and no exit code
				code, mainPID = 0, 0
				if iface == "org.freedesktop.systemd1.Unit" {
					return "a{sv}", []any{[]any{[2]any{"ActiveState", Variant{"s", "inactive"}}}}, ""
				}
				u.queued--
			}
			if iface == "org.freedesktop.systemd1.Unit" {
				st := u.states[0]
				if len(u.states) > 1 {
					u.states = u.states[1:]
				}
				return "a{sv}", []any{[]any{[2]any{"ActiveState", Variant{"s", st}}}}, ""
			}
			return "a{sv}", []any{[]any{[2]any{"MainPID", Variant{"u", mainPID}}, [2]any{"ExecMainStatus", Variant{"i", u.status}}, [2]any{"ExecMainCode", Variant{"i", code}}}}, ""
		case "ResetFailedUnit":
			return "", nil, ""
		}
		return "", nil, "org.freedesktop.DBus.Error.UnknownMethod"
	})
	return u
}

// propString is a string property of a StartTransientUnit call.
func propString(m *message, name string) string {
	if len(m.body) < 3 {
		return ""
	}
	props, _ := m.body[2].([]any)
	for _, p := range props {
		st, _ := p.([]any)
		if len(st) == 2 && st[0] == name {
			v, _ := st[1].(Variant)
			s, _ := v.Val.(string)
			return s
		}
	}
	return ""
}

func propList(m *message, name string) []string {
	props, _ := m.body[2].([]any)
	for _, p := range props {
		st, _ := p.([]any)
		if len(st) == 2 && st[0] == name {
			v, _ := st[1].(Variant)
			var out []string
			if l, ok := v.Val.([]any); ok {
				for _, x := range l {
					if s, ok := x.(string); ok {
						out = append(out, s)
					}
				}
			}
			return out
		}
	}
	return nil
}

func (w *world) target() *Target {
	w.t.Helper()
	w.graphical()
	tg, err := w.m.Resolve(context.Background(), Options{})
	if err != nil {
		w.t.Fatal(err)
	}
	tg.User.Uid = strconv.Itoa(w.uid)
	tg.User.Gid = strconv.Itoa(os.Getgid())
	tg.Home = w.root
	return tg
}

func (w *world) exe(name string) string {
	bin := filepath.Join(w.root, "bin")
	os.MkdirAll(bin, 0o755)
	p := filepath.Join(bin, name)
	os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755)
	return p
}

func TestAProgramStartsAsATransientUnitOfTheUsersOwnManager(t *testing.T) {
	w := newWorld(t)
	um := w.userManager("activating", "active")
	tg := w.target()
	prog := w.exe("myapp")
	ctx := context.Background()
	p, err := w.m.Start(ctx, tg, Spec{Name: "My App", Argv: []string{prog, "--flag", "a b"}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if len(um.starts) != 1 {
		t.Fatalf("%d starts", len(um.starts))
	}
	m := um.starts[0]
	if got := m.body[0].(string); !strings.HasPrefix(got, "wei-app-") || !strings.HasSuffix(got, ".service") {
		t.Errorf("unit name %q", got)
	}
	for name, want := range map[string]string{"Slice": "app.slice", "Type": "exec", "WorkingDirectory": w.root, "CollectMode": "inactive"} {
		if got := propString(m, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	env := propList(m, "Environment")
	for _, want := range []string{"DISPLAY=:0", "HOME=" + w.root, "USER=dev", "XDG_CURRENT_DESKTOP=GNOME", "XDG_RUNTIME_DIR=/run/user/" + strconv.Itoa(w.uid)} {
		found := false
		for _, e := range env {
			found = found || e == want
		}
		if !found {
			t.Errorf("%s is not in the environment %v", want, env)
		}
	}
	for _, e := range env {
		if strings.Contains(e, "hunter2") || strings.HasPrefix(e, "SECRET") {
			t.Errorf("a variable that was never asked for: %s", e)
		}
	}
	p.Status(ctx) // still activating: the file keeps its name
	st := p.Status(ctx)
	if !st.Running || st.PID != 4321 || st.Where != "user-manager" {
		t.Fatalf("%+v", st)
	}
	// the output file's name is gone once the program runs: it has the file open
	entries, _ := os.ReadDir(filepath.Join(w.root, "run/user", strconv.Itoa(w.uid)))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "wei-launch-") {
			t.Errorf("%s is left", e.Name())
		}
	}
}

func TestAProgramThatFailsIsReportedWithItsStatusAndOutput(t *testing.T) {
	w := newWorld(t)
	um := w.userManager("activating", "failed")
	um.status = 3
	tg := w.target()
	p, err := w.m.Start(context.Background(), tg, Spec{Name: "x", Argv: []string{w.exe("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	_ = p.Status(context.Background())
	st := p.Status(context.Background())
	if !st.Exited || st.ExitCode != 3 || !strings.Contains(st.Output, "hello from the program") {
		t.Fatalf("%+v", st)
	}
	// a program killed by a signal
	um.states, um.status, um.code = []string{"failed"}, int32(syscall.SIGSEGV), 3
	p2, _ := w.m.Start(context.Background(), tg, Spec{Name: "y", Argv: []string{w.exe("x")}})
	defer p2.Close()
	if st := p2.Status(context.Background()); !st.Exited || st.ExitCode != -1 || st.Signal != "segmentation fault" {
		t.Fatalf("%+v", st)
	}
}

// Seen on the first real VM: a program looked at before systemd had run its start job was reported as ended, status 0.
func TestAUnitWhoseStartIsStillQueuedHasNotEnded(t *testing.T) {
	w := newWorld(t)
	um := w.userManager("active")
	um.queued = 2
	tg := w.target()
	ctx := context.Background()
	p, err := w.m.Start(ctx, tg, Spec{Name: "x", Argv: []string{w.exe("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for i := range 3 {
		if st := p.Status(ctx); st.Exited || !st.Running {
			t.Fatalf("look %d: %+v", i, st)
		}
	}
	um.mu.Lock()
	um.states, um.code, um.status = []string{"inactive"}, 1, 0
	um.mu.Unlock()
	if st := p.Status(ctx); !st.Exited || st.ExitCode != 0 || st.Signal != "" {
		t.Fatalf("after it ended: %+v", st)
	}
}

func TestAUnitThatIsGoneEndedWell(t *testing.T) {
	w := newWorld(t)
	um := w.userManager("active")
	um.gone = true
	tg := w.target()
	p, err := w.m.Start(context.Background(), tg, Spec{Name: "x", Argv: []string{w.exe("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if st := p.Status(context.Background()); !st.Exited || st.ExitCode != 0 || st.Running {
		t.Fatalf("%+v", st)
	}
}

func TestAManagerThatPredatesAPropertyIsAskedForLess(t *testing.T) {
	w := newWorld(t)
	um := w.userManager("active")
	um.invalidFirst = true
	tg := w.target()
	p, err := w.m.Start(context.Background(), tg, Spec{Name: "x", Argv: []string{w.exe("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if len(um.starts) != 2 || propString(um.starts[1], "Type") != "" || propString(um.starts[1], "StandardOutputFileToAppend") != "" {
		t.Fatalf("%d starts; the second has Type %q", len(um.starts), propString(um.starts[len(um.starts)-1], "Type"))
	}
}

func TestAManagerThatSaysOddThingsIsNotBelieved(t *testing.T) {
	w := newWorld(t)
	um := w.userManager("active")
	um.badPath = true
	tg := w.target()
	p, err := w.m.Start(context.Background(), tg, Spec{Name: "x", Argv: []string{w.exe("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	// a unit path outside systemd1's: it is not asked about, the start stands
	if st := p.Status(context.Background()); !st.Running || st.Exited {
		t.Fatalf("%+v", st)
	}
}

func TestWithoutAUserManagerTheProgramStartsInTheSession(t *testing.T) {
	w := newWorld(t)
	tg := w.target()
	sh, _ := exec.LookPath("sh")
	ctx := context.Background()
	p, err := w.m.Start(ctx, tg, Spec{Name: "fails", Argv: []string{sh, "-c", "echo oops; exit 4"}, Dir: "/"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var st Status
	for i := 0; i < 100 && !st.Exited; i++ {
		time.Sleep(20 * time.Millisecond)
		st = p.Status(ctx)
	}
	if !st.Exited || st.ExitCode != 4 || strings.TrimSpace(st.Output) != "oops" || st.Where != "session" {
		t.Fatalf("%+v", st)
	}
	long, err := w.m.Start(ctx, tg, Spec{Name: "long", Argv: []string{sh, "-c", "sleep 30"}})
	if err != nil {
		t.Fatal(err)
	}
	defer long.Close()
	st = long.Status(ctx)
	if !st.Running || st.PID == 0 {
		t.Fatalf("%+v", st)
	}
	syscall.Kill(st.PID, syscall.SIGKILL)
	for i := 0; i < 100 && !st.Exited; i++ {
		time.Sleep(20 * time.Millisecond)
		st = long.Status(ctx)
	}
	if !st.Exited || st.Signal != "killed" {
		t.Fatalf("%+v", st)
	}
}

func TestAProgramThatIsNotThereIsRefusedBeforeAnythingStarts(t *testing.T) {
	w := newWorld(t)
	um := w.userManager("active")
	tg := w.target()
	for _, argv := range [][]string{{"no-such-program-anywhere"}, {"../x"}, {""}, {}} {
		if _, err := w.m.Start(context.Background(), tg, Spec{Name: "x", Argv: argv}); err == nil {
			t.Errorf("%q started", argv)
		}
	}
	// a file that is not executable
	p := filepath.Join(w.root, "bin")
	os.MkdirAll(p, 0o755)
	os.WriteFile(filepath.Join(p, "plain"), []byte("x"), 0o644)
	if _, err := w.m.Start(context.Background(), tg, Spec{Name: "x", Argv: []string{filepath.Join(p, "plain")}}); err == nil {
		t.Error("a file that is not executable started")
	}
	if len(um.starts) != 0 {
		t.Errorf("the manager was asked %d times", len(um.starts))
	}
}

func TestNothingIsEverStartedAsRoot(t *testing.T) {
	w := newWorld(t)
	tg := w.target()
	tg.User.Uid = "0"
	if _, err := w.m.startProcess(tg, Spec{Name: "x", Argv: []string{"x"}}, "/bin/true", "/", nil, nil); err == nil {
		t.Fatal("it started as root")
	}
}
