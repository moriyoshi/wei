package guest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// shareSys is what the supervisor needs from the system, so that a test can run
// it with a program that is no virtiofs.exe on any system.
type shareSys interface {
	// Locate finds virtiofs.exe (see findVirtiofs).
	Locate() (string, error)
	// Start runs the program; what it writes goes to out. A program that is
	// still running when the agent ends must end with it.
	Start(exe string, args []string, out io.Writer) (shareProc, error)
	Exists(p string) bool
	Empty(p string) bool
	MkdirAll(p string) error
	Mkdir(p string) error
	Remove(p string) error
	// Stale reports whether p is a mount point that leads nowhere any more: a
	// reparse point whose volume is gone, which Remove takes away.
	Stale(p string) bool
	// Visible reports whether the mount point can be opened.
	Visible(mountPoint string) bool
}

type shareProc interface {
	Wait() error
	Kill() error
}

// shareManager keeps the shares of the host mounted: one program for each, run
// again when it stops. The list is written to disk and mounted again when the
// agent starts, before the supervisor has said anything.
type shareManager struct {
	sys  shareSys
	path string
	log  logger

	// Timings; tests make them short.
	poll    time.Duration // how often a running share is looked at
	settle  time.Duration // how long a program must run before a share counts as mounted
	healthy time.Duration // a program that ran this long starts the back-off again
	wait    func(attempt int) time.Duration

	mu   sync.Mutex
	ctx  context.Context
	cur  api.ShareConfig
	runs map[string]*shareRun // by tag
}

type shareRun struct {
	share  api.Share
	cancel context.CancelFunc
	done   chan struct{}

	mu    sync.Mutex
	state api.ShareState
}

func (r *shareRun) set(f func(*api.ShareState)) {
	r.mu.Lock()
	f(&r.state)
	r.mu.Unlock()
}

func (r *shareRun) get() api.ShareState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

func newShareManager(sys shareSys, stateDir string, log logger) *shareManager {
	m := &shareManager{
		sys: sys, path: filepath.Join(stateDir, "shares.json"), log: log,
		poll: 500 * time.Millisecond, settle: 3 * time.Second, healthy: time.Minute,
		wait: func(n int) time.Duration { return time.Duration(backoff(n)) * time.Second },
		runs: map[string]*shareRun{},
	}
	if b, err := os.ReadFile(m.path); err == nil {
		if err := json.Unmarshal(b, &m.cur); err != nil || validateShares(&m.cur) != nil {
			log.Printf("shares state unreadable, ignoring: %v", err)
			m.cur = api.ShareConfig{}
		}
	}
	return m
}

// start mounts what was saved, and keeps the manager running until ctx ends.
func (m *shareManager) start(ctx context.Context) {
	m.mu.Lock()
	m.ctx = ctx
	for _, s := range m.cur.Shares {
		m.startLocked(s)
	}
	m.mu.Unlock()
	go func() {
		<-ctx.Done()
		m.mu.Lock()
		runs := m.runs
		m.runs = map[string]*shareRun{}
		m.mu.Unlock()
		for _, r := range runs {
			r.cancel()
			<-r.done
		}
	}()
}

// set replaces the list: shares that went or changed are stopped, new ones
// started, the same ones left alone.
func (m *shareManager) set(cfg api.ShareConfig) (*api.ShareStatus, error) {
	if err := validateShares(&cfg); err != nil {
		return nil, badf("%v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx == nil {
		return nil, fmt.Errorf("the agent is not serving yet")
	}
	want := map[string]api.Share{}
	for _, s := range cfg.Shares {
		want[s.Tag] = s
	}
	var stopped []*shareRun
	for tag, r := range m.runs {
		if w, ok := want[tag]; !ok || w != r.share {
			delete(m.runs, tag)
			r.cancel()
			stopped = append(stopped, r)
		}
	}
	for _, r := range stopped {
		<-r.done // the mount point is free again
	}
	for _, s := range cfg.Shares {
		if _, ok := m.runs[s.Tag]; !ok {
			m.startLocked(s)
		}
	}
	m.cur = cfg
	st := m.statusLocked()
	if err := m.saveLocked(); err != nil {
		st.Warnings = append(st.Warnings, "shares not persisted: "+err.Error())
	}
	return st, nil
}

func (m *shareManager) status() *api.ShareStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *shareManager) statusLocked() *api.ShareStatus {
	st := &api.ShareStatus{Shares: []api.ShareState{}}
	for _, s := range m.cur.Shares {
		if r := m.runs[s.Tag]; r != nil {
			st.Shares = append(st.Shares, r.get())
		}
	}
	return st
}

// mounted lists the mount points that are mounted now, lower-case.
func (m *shareManager) mounted() map[string]bool {
	out := map[string]bool{}
	for _, s := range m.status().Shares {
		if s.Mounted {
			out[strings.ToLower(s.MountPoint)] = true
		}
	}
	return out
}

func (m *shareManager) saveLocked() error {
	b, err := json.MarshalIndent(m.cur, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}

func (m *shareManager) startLocked(s api.Share) {
	ctx, cancel := context.WithCancel(m.ctx)
	r := &shareRun{share: s, cancel: cancel, done: make(chan struct{}),
		state: api.ShareState{Tag: s.Tag, MountPoint: s.MountPoint, Error: "starting"}}
	m.runs[s.Tag] = r
	go func() {
		defer close(r.done)
		m.supervise(ctx, r)
	}()
}

// sleep waits for d or until ctx ends, and reports whether it was the time.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (m *shareManager) prepare(mp string, n int) {
	for _, op := range mountAttempt(mp, n, m.sys.Exists, m.sys.Empty, m.sys.Stale) {
		verb, p, _ := strings.Cut(op, " ")
		var err error
		switch verb {
		case "mkdirall":
			err = m.sys.MkdirAll(p)
		case "mkdir":
			err = m.sys.Mkdir(p)
		case "remove":
			err = m.sys.Remove(p)
		}
		if err != nil {
			m.log.Printf("share %s: %s: %v", mp, op, err)
		}
	}
}

// supervise runs the program of one share until ctx ends.
func (m *shareManager) supervise(ctx context.Context, r *shareRun) {
	s := r.share
	fail := 0
	for try := 0; ctx.Err() == nil; try++ {
		exe, err := m.sys.Locate()
		if err != nil {
			r.set(func(st *api.ShareState) { st.Mounted, st.Error = false, err.Error() })
			if !sleep(ctx, m.wait(5)) {
				return
			}
			continue
		}
		m.prepare(s.MountPoint, try)
		tail := &tailBuffer{max: 600}
		started := time.Now()
		p, err := m.sys.Start(exe, virtiofsArgs(s), tail)
		if err != nil {
			fail++
			r.set(func(st *api.ShareState) { st.Mounted, st.Error = false, "start virtiofs.exe: "+err.Error() })
			if !sleep(ctx, m.wait(fail)) {
				return
			}
			continue
		}
		exited := make(chan error, 1)
		go func() { exited <- p.Wait() }()
		var werr error
	watch:
		for {
			select {
			case <-ctx.Done():
				_ = p.Kill()
				<-exited //nolint:errcheck // waits for the goroutine; its error is of no use here
				r.set(func(st *api.ShareState) { st.Mounted = false })
				return
			case werr = <-exited:
				break watch
			case <-time.After(m.poll):
				up := time.Since(started) >= m.settle && m.sys.Visible(s.MountPoint)
				r.set(func(st *api.ShareState) {
					st.Mounted = up
					if up {
						st.Error = ""
					} else {
						st.Error = "virtiofs.exe is running but " + s.MountPoint + " can't be opened yet"
					}
				})
			}
		}
		msg := fmt.Sprintf("virtiofs.exe (tag %s) stopped", s.Tag)
		if werr != nil {
			msg += ": " + werr.Error()
		}
		if out := tail.String(); out != "" {
			msg += ": " + sanitizeOut(out)
		}
		msg += " (is the device attached with this tag, and are the virtio-win drivers and WinFsp installed?)"
		r.set(func(st *api.ShareState) { st.Mounted, st.Error = false, msg })
		m.log.Printf("share %s: %s", s.MountPoint, msg)
		if time.Since(started) >= m.healthy {
			fail = 0
		} else {
			fail++
		}
		if !sleep(ctx, m.wait(fail)) {
			return
		}
	}
}

// sanitizeOut makes what a program said fit one line of a message.
func sanitizeOut(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

var _ = slices.Contains[[]string]
