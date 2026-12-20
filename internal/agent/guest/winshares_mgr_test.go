package guest

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// fakeShareSys runs "programs" that are goroutines: it records what was started
// and lets a test end one by hand.
type fakeShareSys struct {
	mu        sync.Mutex
	locateErr error
	started   [][]string
	procs     []*fakeProc
	files     map[string]bool
	visible   bool
	// stale are mount points left over from a mount that was cut off. Like the
	// real ones they can't be opened (not there for Exists, not empty), a
	// folder can't be made in their place, and virtiofs.exe stops with "path
	// not found" (exit status 3) for as long as one is there.
	stale map[string]bool
}

type fakeProc struct {
	end    chan error
	killed bool
	mu     sync.Mutex
}

func (p *fakeProc) wasKilled() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.killed }
func (p *fakeProc) Wait() error     { return <-p.end }
func (p *fakeProc) Kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.killed {
		p.killed = true
		p.end <- errors.New("killed")
	}
	return nil
}

func (f *fakeShareSys) Locate() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.locateErr != nil {
		return "", f.locateErr
	}
	return `C:\fake\virtiofs.exe`, nil
}

func (f *fakeShareSys) Start(exe string, args []string, out io.Writer) (shareProc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, append([]string{exe}, args...))
	p := &fakeProc{end: make(chan error, 1)}
	f.procs = append(f.procs, p)
	for i, a := range args {
		if a == "-m" && i+1 < len(args) && f.stale[args[i+1]] {
			p.end <- errors.New("exit status 3")
			return p, nil
		}
	}
	io.WriteString(out, "the tag was not found\n")
	return p, nil
}
func (f *fakeShareSys) Exists(p string) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.files[p] }
func (f *fakeShareSys) Empty(p string) bool  { f.mu.Lock(); defer f.mu.Unlock(); return !f.stale[p] }
func (f *fakeShareSys) Stale(p string) bool  { f.mu.Lock(); defer f.mu.Unlock(); return f.stale[p] }
func (f *fakeShareSys) MkdirAll(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[p] = true
	return nil
}
func (f *fakeShareSys) Mkdir(p string) error {
	f.mu.Lock()
	stale := f.stale[p]
	f.mu.Unlock()
	if stale {
		return errors.New("Cannot create a file when that file already exists.")
	}
	return f.MkdirAll(p)
}
func (f *fakeShareSys) Remove(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, p)
	delete(f.stale, p)
	return nil
}
func (f *fakeShareSys) Visible(string) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.visible }

func (f *fakeShareSys) argv(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.started[i], " ")
}

func (f *fakeShareSys) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.started) }
func (f *fakeShareSys) proc(i int) *fakeProc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.procs[i]
}

func newTestShares(t *testing.T, sys *fakeShareSys, dir string) (*shareManager, context.CancelFunc) {
	t.Helper()
	m := newShareManager(sys, dir, log.New(io.Discard, "", 0))
	m.poll, m.settle, m.healthy = 5*time.Millisecond, 10*time.Millisecond, time.Hour
	m.wait = func(int) time.Duration { return 5 * time.Millisecond }
	ctx, cancel := context.WithCancel(context.Background())
	m.start(ctx)
	return m, cancel
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func TestSharesMountRestartAndStop(t *testing.T) {
	sys := &fakeShareSys{files: map[string]bool{}, visible: true}
	m, cancel := newTestShares(t, sys, t.TempDir())
	defer cancel()

	cfg := api.ShareConfig{Shares: []api.Share{{Tag: "incus_provision-folder-0", MountPoint: "c:/vagrant", UID: 1000, GID: 1000}}}
	st, err := m.set(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Shares) != 1 || st.Shares[0].MountPoint != `C:\vagrant` {
		t.Fatalf("%+v", st)
	}
	eventually(t, "mounted", func() bool { return m.mounted()[`c:\vagrant`] })
	if got := sys.argv(0); got != `C:\fake\virtiofs.exe -t incus_provision-folder-0 -m C:\vagrant -o 1000:1000` {
		t.Errorf("%s", got)
	}

	// The program stops: the share is not mounted, says why, and is started again.
	sys.proc(0).end <- errors.New("exit status 1")
	eventually(t, "restarted", func() bool { return sys.count() >= 2 })
	st = m.status()
	_ = st
	eventually(t, "mounted again", func() bool { return m.mounted()[`c:\vagrant`] })

	// The same list again changes nothing.
	n := sys.count()
	if _, err := m.set(cfg); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if sys.count() != n {
		t.Error("the same share was started again")
	}

	// A changed owner restarts it; a removed share stops it.
	cfg.Shares[0].UID = 1001
	if _, err := m.set(cfg); err != nil {
		t.Fatal(err)
	}
	if !sys.proc(n - 1).wasKilled() { // by its number: the new program may not have started yet
		t.Error("the old program was not ended before the new one started")
	}
	eventually(t, "restarted with the new ids", func() bool { return strings.HasSuffix(sys.argv(sys.count()-1), "-o 1001:1000") })
	if _, err := m.set(api.ShareConfig{}); err != nil {
		t.Fatal(err)
	}
	if !sys.proc(sys.count()-1).killed || len(m.mounted()) != 0 {
		t.Error("a removed share stays")
	}
}

// A machine that was stopped hard while a folder was mounted keeps the mount
// point, and virtiofs.exe stops with "path not found" on it until it is
// removed; found on a real Windows Server 2025 machine, where C:\vagrant stayed
// unmounted for as long as the machine lived.
func TestSharesMountOverAStaleMountPoint(t *testing.T) {
	sys := &fakeShareSys{files: map[string]bool{`C:\`: true}, stale: map[string]bool{`C:\vagrant`: true}}
	sys.visible = true
	m, cancel := newTestShares(t, sys, t.TempDir())
	defer cancel()
	if _, err := m.set(api.ShareConfig{Shares: []api.Share{{Tag: "incus_provision-folder-0", MountPoint: `C:\vagrant`}}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a program that is still running", func() bool {
		return sys.count() > 0 && m.mounted()[`c:\vagrant`]
	})
	if sys.count() != 1 {
		t.Errorf("the stale mount point was not removed before the first try: %d programs started", sys.count())
	}
}

func TestSharesReportWhyTheyFail(t *testing.T) {
	sys := &fakeShareSys{files: map[string]bool{}, locateErr: errors.New("virtiofs.exe was not found: install WinFsp")}
	m, cancel := newTestShares(t, sys, t.TempDir())
	defer cancel()
	if _, err := m.set(api.ShareConfig{Shares: []api.Share{{Tag: "incus_a", MountPoint: "Z:"}}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the reason", func() bool {
		s := m.status().Shares
		return len(s) == 1 && !s[0].Mounted && strings.Contains(s[0].Error, "install WinFsp")
	})
	sys.mu.Lock()
	sys.locateErr = nil
	sys.mu.Unlock()
	eventually(t, "the program stopped, with its words", func() bool {
		if sys.count() == 0 {
			return false
		}
		sys.proc(0).end <- errors.New("exit status 3")
		s := m.status().Shares
		return len(s) == 1 && strings.Contains(s[0].Error, "the tag was not found") && strings.Contains(s[0].Error, "exit status 3") &&
			strings.Contains(s[0].Error, "incus_a")
	})
}

func TestSharesAreMountedAgainAtStart(t *testing.T) {
	dir := t.TempDir()
	sys := &fakeShareSys{files: map[string]bool{}, visible: true}
	m, cancel := newTestShares(t, sys, dir)
	if _, err := m.set(api.ShareConfig{Shares: []api.Share{{Tag: "incus_a", MountPoint: `D:\data`, UID: 5, GID: 6}}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "started", func() bool { return sys.count() > 0 }) // stopping before that starts nothing
	cancel()                                                         // the agent stops: the program is ended with it
	eventually(t, "ended", func() bool { return sys.count() > 0 && sys.proc(0).wasKilled() })

	sys2 := &fakeShareSys{files: map[string]bool{}, visible: true}
	m2, cancel2 := newTestShares(t, sys2, dir)
	defer cancel2()
	eventually(t, "mounted by the new agent without a request", func() bool { return m2.mounted()[`d:\data`] })
	if !strings.HasSuffix(sys2.argv(0), "-o 5:6") {
		t.Errorf("%v", sys2.argv(0))
	}
}

func TestSharesRefuseBadListAndKeepTheOld(t *testing.T) {
	sys := &fakeShareSys{files: map[string]bool{}, visible: true}
	m, cancel := newTestShares(t, sys, t.TempDir())
	defer cancel()
	if _, err := m.set(api.ShareConfig{Shares: []api.Share{{Tag: "incus_a", MountPoint: `C:\a`}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.set(api.ShareConfig{Shares: []api.Share{{Tag: "incus_a", MountPoint: `C:\..\Windows`}}}); err == nil {
		t.Fatal("accepted")
	}
	if len(m.status().Shares) != 1 || m.status().Shares[0].MountPoint != `C:\a` {
		t.Errorf("%+v", m.status())
	}
}

func TestSharesStateFileUnreadable(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/shares.json", []byte(`{"shares":[{"tag":"x","mount_point":"/etc"}]}`), 0o600)
	m := newShareManager(&fakeShareSys{}, dir, log.New(io.Discard, "", 0))
	if len(m.cur.Shares) != 0 {
		t.Error("a saved list that is no longer valid was used")
	}
}
