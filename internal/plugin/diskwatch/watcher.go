package diskwatch

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// The schedule of the exact count (the owner's rule, 2026-12-28): a count is expensive, so a walk takes at most 5 % of the time (the next one at
// least 20 times the last one's duration after it); it comes sooner when the guess says the plugin grew a lot (the pool's use passed 90 % of a
// folder's limit if all of the growth was the folder's, or the growth is more than half of the headroom the folder had at the last count), and
// otherwise it backs off: the wait doubles, up to an hour, for as long as the counts find little change.
const (
	// GuessEvery is how often the pool's use is read (statvfs): a read is a few microseconds.
	GuessEvery = 2 * time.Second
	// BaseInterval is the wait after a count that found a change; it doubles after each that did not, up to MaxInterval.
	BaseInterval = 15 * time.Second
	MaxInterval  = time.Hour
	// DutyRatio: the next count starts at least this many times the last one's duration after the last one ended (5 % of the time).
	DutyRatio = 20
	// MinGap is the least wait between two counts, however short the last one was.
	MinGap = time.Second
	// DefaultBudget is how long one count may take before it stops and says it is incomplete.
	DefaultBudget = 30 * time.Second
	// DefaultWatches is the budget of watches of a plugin.
	DefaultWatches = 4096
	// minChange and maxChange bound what an exact count has to differ from the one before by to count as "a change" (and keep the wait short):
	// 1/32 of the least headroom, but not less than 64 KiB and not more than 1 MiB.
	minChange = 64 << 10
	maxChange = 1 << 20
)

// counterAPI is what the Watcher needs of the thing that counts (the real one is in walk_linux.go; tests give another).
type counterAPI interface {
	Count(ctx context.Context, deadline time.Time) (Result, error)
	watchState() (state string, n int, why string)
	// changed says whether a watched tree had an event since the last count.
	changed() bool
	close()
}

// Config is what a Watcher is given.
type Config struct {
	Folders []Folder
	// Used returns how much of the pool's file system is in use, in bytes (statvfs). An error means no guess this time.
	Used func() (uint64, error)
	// MaxWatches is the budget of inotify watches of the plugin (0 or less: none, every count walks everything).
	MaxWatches int
	// Budget is how long one count may take (default DefaultBudget).
	Budget time.Duration
	// GuessEvery is how often the pool's use is read (default GuessEvery).
	GuessEvery time.Duration
	// Now is the clock (default time.Now).
	Now func() time.Time
	// OnStatus is told when something people see changed: a count was made, the watch state changed. (Not for each guess.)
	OnStatus func(Status)
	// OnOver is told, once, when an exact count finds a folder over its limit; the watcher stops after it.
	OnOver func(Over, Status)

	// the counter, for tests.
	counter counterAPI
}

// Watcher keeps one plugin's soft limit.
type Watcher struct {
	cfg Config
	ctr counterAPI

	mu sync.Mutex
	st Status
	// The schedule.
	have      bool
	exact     []FolderCount
	base      uint64 // the pool's use at the last count, lowered whenever it is seen lower (so that the guess only overstates)
	baseKnown bool
	nextAt    time.Time // the earliest the schedule wants the next count
	floorAt   time.Time // the earliest the 5 % rule allows it
	interval  time.Duration
	pull      string // why the next count was brought forward ("" when it was not)
	done      bool
}

// New makes a Watcher; nothing runs until Tick or Run.
func New(cfg Config) (*Watcher, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.GuessEvery <= 0 {
		cfg.GuessEvery = GuessEvery
	}
	if cfg.Budget <= 0 {
		cfg.Budget = DefaultBudget
	}
	if cfg.Used == nil {
		return nil, fmt.Errorf("diskwatch: no way to read the pool's use")
	}
	if len(cfg.Folders) == 0 {
		return nil, fmt.Errorf("diskwatch: no folder to watch")
	}
	w := &Watcher{cfg: cfg, ctr: cfg.counter}
	if w.ctr == nil {
		c, err := newRealCounter(cfg.Folders, cfg.MaxWatches)
		if err != nil {
			return nil, err
		}
		w.ctr = c
	}
	for _, f := range cfg.Folders {
		w.st.Limit += f.Limit
		w.st.Folders = append(w.st.Folders, FolderStatus{Name: f.Name, Limit: f.Limit})
	}
	w.st.Watch, w.st.Watches, w.st.WatchWhy = w.ctr.watchState()
	w.interval = BaseInterval
	return w, nil
}

// Status is what is known now.
func (w *Watcher) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cloneLocked()
}

func (w *Watcher) cloneLocked() Status {
	st := w.st
	st.Folders = append([]FolderStatus(nil), w.st.Folders...)
	if w.st.Over != nil {
		o := *w.st.Over
		st.Over = &o
	}
	return st
}

// Close ends the watching and gives the watches back.
func (w *Watcher) Close() {
	w.mu.Lock()
	w.done = true
	w.mu.Unlock()
	w.ctr.close()
}

// Run takes a guess every GuessEvery and counts when the schedule says, until ctx ends or a count finds the plugin over its limit.
func (w *Watcher) Run(ctx context.Context) {
	defer w.Close()
	t := time.NewTicker(w.cfg.GuessEvery)
	defer t.Stop()
	for {
		if w.Tick(ctx) || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick is one beat: it reads the pool's use, updates the guess, and runs an exact count when it is due. It reports whether the watching is over
// (a count found the plugin over its limit).
func (w *Watcher) Tick(ctx context.Context) (over bool) {
	now := w.cfg.Now()
	used, uerr := w.cfg.Used()
	w.mu.Lock()
	if w.done {
		w.mu.Unlock()
		return true
	}
	if uerr == nil {
		w.observeLocked(used)
	}
	due, why := w.dueLocked(now)
	w.refreshGuessLocked()
	if !due {
		w.mu.Unlock()
		return false
	}
	w.pull = why
	w.mu.Unlock()
	return w.count(ctx, used, uerr == nil)
}

// observeLocked folds the pool's use into the guess: growth is what the pool uses now beyond the least it was seen to use since the last exact
// count, so what another program frees does not hide what the plugin writes.
func (w *Watcher) observeLocked(used uint64) {
	if !w.baseKnown || used < w.base {
		w.base, w.baseKnown = used, true
	}
	w.growthLocked(used)
}

func (w *Watcher) growthLocked(used uint64) {
	w.st.Guess = w.st.Used + int64(used-w.base)
}

func (w *Watcher) refreshGuessLocked() {
	if !w.have {
		return
	}
	w.st.Next = maxTime(w.nextAtEffectiveLocked(), w.floorAt)
}

func (w *Watcher) nextAtEffectiveLocked() time.Time { return w.nextAt }

// growth is how much the pool's use grew since the last count (never negative).
func (w *Watcher) growth() int64 {
	if !w.have {
		return 0
	}
	return w.st.Guess - w.st.Used
}

// dueLocked says whether an exact count is due, and what brought it.
func (w *Watcher) dueLocked(now time.Time) (bool, string) {
	if !w.have {
		return true, "the first count"
	}
	if now.Before(w.floorAt) {
		return false, ""
	}
	if !now.Before(w.nextAt) {
		return true, "scheduled"
	}
	if w.ctr.changed() {
		// Something under the plugin's folders changed: a count of it is cheap (only what changed is read) and the 5 % rule above has said it may run.
		// The guess alone is not enough: other programs that free space in the same moments hide a growth from it.
		return true, "the watched folders changed"
	}
	g := w.growth()
	for i, fc := range w.exact {
		lim := w.cfg.Folders[i].Limit
		if lim <= 0 {
			continue
		}
		head := lim - fc.Bytes
		if fc.Bytes < lim*9/10 && fc.Bytes+g >= lim*9/10 {
			return true, fmt.Sprintf("the guess crossed 90 %% of the limit of %s", fc.Name)
		}
		if head > 0 && g*2 >= head {
			return true, fmt.Sprintf("the pool grew by more than half of the room %s had", fc.Name)
		}
	}
	return false, ""
}

// count runs the exact count and applies it.
func (w *Watcher) count(ctx context.Context, used uint64, haveUsed bool) bool {
	start := w.cfg.Now()
	res, err := w.ctr.Count(ctx, time.Now().Add(w.cfg.Budget))
	end := w.cfg.Now()
	took := end.Sub(start)
	var status Status
	var over *Over
	w.mu.Lock()
	w.st.Watch, w.st.Watches, w.st.WatchWhy = w.ctr.watchState()
	if err != nil {
		if ctx.Err() != nil {
			w.mu.Unlock()
			return false
		}
		w.st.Err = err.Error()
		// Not counted: try again soon, and at no more than the duty rule's pace.
		w.floorAt = end.Add(max(MinGap, DutyRatio*took))
		w.nextAt = end.Add(BaseInterval)
		w.st.Next = maxTime(w.nextAt, w.floorAt)
		status = w.cloneLocked()
		cb := w.cfg.OnStatus
		w.mu.Unlock()
		if cb != nil {
			cb(status)
		}
		return false
	}
	w.st.Err = ""
	prev := w.st.Used
	hadPrev := w.have
	var total int64
	minHead := int64(-1)
	w.exact = res.Folders
	w.st.Folders = w.st.Folders[:0]
	for i, fc := range res.Folders {
		lim := w.cfg.Folders[i].Limit
		total += fc.Bytes
		w.st.Folders = append(w.st.Folders, FolderStatus{Name: fc.Name, Used: fc.Bytes, Limit: lim, Incomplete: fc.Incomplete})
		if h := lim - fc.Bytes; minHead < 0 || h < minHead {
			minHead = h
		}
		if fc.Bytes > lim && over == nil {
			over = &Over{Folder: fc.Name, Used: fc.Bytes, Limit: lim}
		}
	}
	w.have = true
	w.st.Used, w.st.Counted, w.st.Took, w.st.Counts = total, end, took, w.st.Counts+1
	w.st.Entries, w.st.Dirs, w.st.Full = res.Entries, res.Dirs, res.Full
	w.st.Incomplete, w.st.Why = res.Incomplete, res.Why
	if haveUsed {
		w.base, w.baseKnown = used, true
	}
	w.st.Guess = total
	// What decides the next count.
	changed := !hadPrev || absInt(total-prev) > changeThreshold(minHead)
	switch {
	case res.Incomplete:
		// It did not reach everything: keep going as soon as the duty rule allows.
		w.interval = BaseInterval
		w.floorAt = end.Add(max(MinGap, DutyRatio*took))
		w.nextAt = w.floorAt
	case changed:
		w.interval = BaseInterval
		w.floorAt = end.Add(max(MinGap, DutyRatio*took))
		w.nextAt = end.Add(max(w.interval, DutyRatio*took))
	default:
		w.interval = min(w.interval*2, MaxInterval)
		w.floorAt = end.Add(max(MinGap, DutyRatio*took))
		w.nextAt = end.Add(max(w.interval, DutyRatio*took))
	}
	w.st.Next = maxTime(w.nextAt, w.floorAt)
	if over != nil {
		o := *over
		w.st.Over = &o
		w.done = true
	}
	status = w.cloneLocked()
	cb, ocb := w.cfg.OnStatus, w.cfg.OnOver
	w.mu.Unlock()
	if cb != nil {
		cb(status)
	}
	if over != nil {
		if ocb != nil {
			ocb(*over, status)
		}
		return true
	}
	return false
}

// changeThreshold is how far an exact count has to move from the last to count as "a change".
func changeThreshold(minHead int64) int64 {
	t := minHead / 32
	return min(max(t, minChange), maxChange)
}

func absInt(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
