package obihost

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config is what a Supervisor needs; the zero values of the durations are the defaults.
type Config struct {
	// Command makes the command that runs OBI for an instance (the real one is Launch.Argv with the environment of obi.Env; tests give a fake program). The
	// supervisor sets the process group and the death signal, and reads its output.
	Command func(in Instance) (*exec.Cmd, error)
	// Proc is where the instance and the processes are looked at (default: /proc).
	Proc Proc
	// MaxInstances is the most OBIs at once (default MaxInstances).
	MaxInstances int

	BackoffMin   time.Duration // 1 s
	BackoffMax   time.Duration // 60 s
	StableAfter  time.Duration // a run this long resets the backoff: 5 minutes
	RunningAfter time.Duration // alive this long is "running": 3 s
	VerifyRetry  time.Duration // how often an instance that does not verify is looked at again: 3 s
	StopGrace    time.Duration // SIGTERM, then SIGKILL after this: 5 s
	WatchEvery   time.Duration // the memory check and the lease check: 2 s
	Now          func() time.Time
	Logf         func(format string, args ...any)
}

func (c *Config) defaults() {
	if c.Proc.Root == "" {
		c.Proc = DefaultProc
	}
	if c.MaxInstances <= 0 {
		c.MaxInstances = MaxInstances
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&c.BackoffMin, time.Second)
	def(&c.BackoffMax, time.Minute)
	def(&c.StableAfter, 5*time.Minute)
	def(&c.RunningAfter, 3*time.Second)
	def(&c.VerifyRetry, 3*time.Second)
	def(&c.StopGrace, 5*time.Second)
	def(&c.WatchEvery, 2*time.Second)
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
}

// Supervisor runs one OBI for each instance it was told about, keeps it running with a backoff, and stops it when the instance is no longer wanted, is gone, or the
// daemon has not renewed the lease.
type Supervisor struct {
	c   Config
	ctx context.Context

	mu         sync.Mutex
	items      map[string]*item // by Instance.ID
	leaseUntil time.Time
	wg         sync.WaitGroup
}

type item struct {
	in     Instance
	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	state    State
	reason   string
	restarts int
	since    time.Time
}

func (it *item) set(now time.Time, st State, reason string) {
	it.mu.Lock()
	if it.state != st {
		it.since = now
	}
	it.state, it.reason = st, truncate(reason, 400)
	it.mu.Unlock()
}

// NewSupervisor makes a supervisor whose processes end when ctx does.
func NewSupervisor(ctx context.Context, c Config) *Supervisor {
	c.defaults()
	return &Supervisor{c: c, ctx: ctx, items: map[string]*item{}}
}

// Sync makes the running set the one given, and renews the lease. A request with an invalid instance, a duplicate or too many is refused as a whole, naming the
// field, and changes nothing. An instance that is already running with the same PID, port and token is left alone.
func (s *Supervisor) Sync(want []Instance, lease time.Duration) error {
	if len(want) > s.c.MaxInstances {
		return fmt.Errorf("instances: at most %d at a time (%d were asked for)", s.c.MaxInstances, len(want))
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for i, in := range want {
		if err := in.Validate(); err != nil {
			return fmt.Errorf("instances[%d].%v", i, err)
		}
		if ids[in.ID] || names[in.Name] {
			return fmt.Errorf("instances[%d]: id or name given twice", i)
		}
		ids[in.ID], names[in.Name] = true, true
	}
	if lease <= 0 {
		lease = DefaultLease
	}
	if lease > MaxLease {
		lease = MaxLease
	}
	now := s.c.Now()
	var stopping []*item
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return fmt.Errorf("the helper is stopping")
	}
	s.leaseUntil = now.Add(lease)
	for id, it := range s.items {
		keep := false
		for _, in := range want {
			if in.ID == id && in == it.in {
				keep = true
			}
		}
		if !keep {
			stopping = append(stopping, it)
			delete(s.items, id)
		}
	}
	for _, in := range want {
		if _, ok := s.items[in.ID]; ok {
			continue
		}
		ctx, cancel := context.WithCancel(s.ctx)
		it := &item{in: in, cancel: cancel, done: make(chan struct{}), state: StateStarting, since: now}
		s.items[in.ID] = it
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer close(it.done)
			s.run(ctx, it)
		}()
	}
	s.mu.Unlock()
	// The ones that go are stopped now, so that a changed PID's old OBI never runs beside its new one.
	for _, it := range stopping {
		it.cancel()
	}
	for _, it := range stopping {
		<-it.done
	}
	return nil
}

// Status is the state of each instance, by ID.
func (s *Supervisor) Status() []Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Status, 0, len(s.items))
	for id, it := range s.items {
		it.mu.Lock()
		out = append(out, Status{ID: id, State: it.state, Reason: it.reason, Restarts: it.restarts, Since: it.since})
		it.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// StopAll stops every OBI and waits until none is left.
func (s *Supervisor) StopAll() {
	s.mu.Lock()
	its := make([]*item, 0, len(s.items))
	for id, it := range s.items {
		its = append(its, it)
		delete(s.items, id)
	}
	s.mu.Unlock()
	for _, it := range its {
		it.cancel()
	}
	for _, it := range its {
		<-it.done
	}
}

// Wait waits for every goroutine of the supervisor to end (after its context was cancelled).
func (s *Supervisor) Wait() { s.wg.Wait() }

// Watch stops everything when the lease runs out, until the context ends.
func (s *Supervisor) Watch(ctx context.Context) {
	t := time.NewTicker(s.c.WatchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.mu.Lock()
		expired := len(s.items) > 0 && s.c.Now().After(s.leaseUntil)
		s.mu.Unlock()
		if expired {
			s.c.Logf("the daemon has not renewed the lease: stopping every OBI")
			s.StopAll()
		}
	}
}

// sleep waits d or until ctx ends, and says whether it was not cancelled.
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

func (s *Supervisor) run(ctx context.Context, it *item) {
	// Pdeathsig fires when the thread that started the process ends: keep this goroutine on one thread, so that it means "the helper's work for this instance ended".
	runtime.LockOSThread()
	backoff := s.c.BackoffMin
	for ctx.Err() == nil {
		now := s.c.Now()
		if err := s.c.Proc.Verify(it.in.Name, it.in.Pid); err != nil {
			it.set(now, StateWaiting, err.Error())
			if !sleep(ctx, s.c.VerifyRetry) {
				return
			}
			continue
		}
		cmd, err := s.c.Command(it.in)
		if err != nil {
			it.set(now, StateFailing, "can't make the command: "+err.Error())
			if !sleep(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, s.c.BackoffMax)
			continue
		}
		tail := &lineTail{}
		cmd.Stdout, cmd.Stderr = tail, tail
		setup(cmd)
		it.set(now, StateStarting, "")
		if err := cmd.Start(); err != nil {
			it.set(now, StateFailing, "can't start: "+err.Error())
			if !sleep(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, s.c.BackoffMax)
			continue
		}
		started := s.c.Now()
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		reason, ranFor := s.watch(ctx, it, cmd, exited, started, tail)
		if ctx.Err() != nil {
			return
		}
		it.mu.Lock()
		it.restarts++
		it.mu.Unlock()
		it.set(s.c.Now(), StateFailing, reason)
		s.c.Logf("OBI for %s: %s", it.in.Name, reason)
		if ranFor >= s.c.StableAfter {
			backoff = s.c.BackoffMin
		}
		if !sleep(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, s.c.BackoffMax)
	}
}

// watch follows one run of OBI until it exits, is stopped, or holds too much memory. It returns why the run ended and how long it lasted; when ctx ended,
// the process has been stopped and waited for.
func (s *Supervisor) watch(ctx context.Context, it *item, cmd *exec.Cmd, exited <-chan error, started time.Time, tail *lineTail) (string, time.Duration) {
	pid := cmd.Process.Pid
	runningAt := time.NewTimer(s.c.RunningAfter)
	defer runningAt.Stop()
	tick := time.NewTicker(s.c.WatchEvery)
	defer tick.Stop()
	limit := int64(it.in.MaxRSSMiB) << 20
	if limit == 0 {
		limit = int64(DefaultMaxRSSMiB) << 20
	}
	for {
		select {
		case err := <-exited:
			signalGroup(pid, sigKILL) // whatever of the group is left
			return exitReason(err, tail), s.c.Now().Sub(started)
		case <-ctx.Done():
			s.stop(pid, exited)
			return "stopped", s.c.Now().Sub(started)
		case <-runningAt.C:
			it.set(s.c.Now(), StateRunning, "")
		case <-tick.C:
			if rss, err := s.c.Proc.GroupRSS(pid); err == nil && rss > limit {
				s.stop(pid, exited)
				return fmt.Sprintf("it held %d MiB of memory, over the limit of %d MiB: stopped", rss>>20, limit>>20), s.c.Now().Sub(started)
			}
		}
	}
}

// stop ends the group: SIGTERM, then SIGKILL after the grace, and waits for the launcher to be reaped.
func (s *Supervisor) stop(pid int, exited <-chan error) {
	signalGroup(pid, sigTERM)
	select {
	case err := <-exited:
		_ = err
	case <-time.After(s.c.StopGrace):
		signalGroup(pid, sigKILL)
		select {
		case err := <-exited:
			_ = err
		case <-time.After(5 * time.Second):
		}
	}
	signalGroup(pid, sigKILL)
}

func exitReason(err error, tail *lineTail) string {
	what := "exited"
	if err != nil {
		what = "failed: " + err.Error()
	}
	if t := tail.String(); t != "" {
		what += ": " + t
	}
	return what
}

// lineTail keeps the last few lines OBI wrote, cut and made harmless: they can hold a path from a guest.
type lineTail struct {
	mu    sync.Mutex
	lines []string
	part  []byte
}

const (
	tailLines   = 3
	tailLineMax = 160
)

func (t *lineTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, b := range p {
		if b == '\n' {
			t.endLine()
			continue
		}
		if len(t.part) < tailLineMax {
			t.part = append(t.part, b)
		}
	}
	return len(p), nil
}

func (t *lineTail) endLine() {
	if s := strings.TrimSpace(truncate(string(t.part), tailLineMax)); s != "" {
		t.lines = append(t.lines, s)
		if len(t.lines) > tailLines {
			t.lines = t.lines[len(t.lines)-tailLines:]
		}
	}
	t.part = t.part[:0]
}

func (t *lineTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.part) > 0 {
		t.endLine()
	}
	return strings.Join(t.lines, " | ")
}

// GroupRSS is the resident memory of every process whose process group is pgid (the launcher and the OBI it started): /proc/<pid>/stat has the group in its
// fifth field, which is read after the command's closing bracket, because the command may hold spaces and brackets.
func (p Proc) GroupRSS(pgid int) (int64, error) {
	ents, err := os.ReadDir(p.Root)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid < 2 {
			continue
		}
		b, err := os.ReadFile(filepath.Join(p.Root, e.Name(), "stat"))
		if err != nil {
			continue
		}
		s := string(b)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(s[i+1:]) // state, ppid, pgrp, ...
		if len(f) < 3 {
			continue
		}
		if g, err := strconv.Atoi(f[2]); err != nil || g != pgid {
			continue
		}
		if r, err := p.RSS(pid); err == nil {
			total += r
		}
	}
	return total, nil
}
