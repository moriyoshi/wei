package diskwatch

import (
	"context"
	"errors"
	"testing"
	"time"
)

const (
	kib = 1 << 10
	mib = 1 << 20
	gib = 1 << 30
)

// fake is a clock, a pool and a counter in one: a count takes `cost` of the clock's time and finds `folders` (what the plugin really holds).
type fake struct {
	now     time.Time
	used    uint64 // what the pool's file system uses
	usedErr error
	folders []int64
	cost    time.Duration
	counts  int
	err     error
	inc     bool
	state   string
	dirty   bool // an event came since the last count
}

func (f *fake) Count(context.Context, time.Time) (Result, error) {
	f.counts++
	f.now = f.now.Add(f.cost)
	if f.err != nil {
		return Result{}, f.err
	}
	r := Result{Full: true, Incomplete: f.inc}
	for i, b := range f.folders {
		r.Folders = append(r.Folders, FolderCount{Name: []string{"root", "data"}[i], Bytes: b, Incomplete: f.inc})
	}
	return r, nil
}
func (f *fake) watchState() (string, int, string) {
	if f.state == "" {
		return WatchWatching, 3, ""
	}
	return f.state, 0, "because"
}
func (f *fake) changed() bool { return f.dirty }
func (f *fake) close()        {}

type rig struct {
	t    *testing.T
	f    *fake
	w    *Watcher
	over []Over
	sts  []Status
}

// newRig: a root folder with a 512 MiB limit and a data folder with 64 MiB.
func newRig(t *testing.T) *rig {
	r := &rig{t: t, f: &fake{now: time.Unix(1_000_000, 0), used: 10 * gib, folders: []int64{100 * mib, 0}, cost: 50 * time.Millisecond}}
	w, err := New(Config{
		Folders:  []Folder{{Name: "root", Path: "/x", Limit: 512 * mib}, {Name: "data", Path: "/y", Limit: 64 * mib}},
		Used:     func() (uint64, error) { return r.f.used, r.f.usedErr },
		Now:      func() time.Time { return r.f.now },
		OnStatus: func(s Status) { r.sts = append(r.sts, s) },
		OnOver:   func(o Over, s Status) { r.over = append(r.over, o) },
		counter:  r.f,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.w = w
	return r
}

// advance moves the clock and takes a beat, as Run does every two seconds.
func (r *rig) tick(after time.Duration) bool {
	r.f.now = r.f.now.Add(after)
	return r.w.Tick(context.Background())
}

func TestTheFirstCountIsAtOnce(t *testing.T) {
	r := newRig(t)
	if r.tick(0) || r.f.counts != 1 {
		t.Fatalf("counts %d", r.f.counts)
	}
	st := r.w.Status()
	if st.Used != 100*mib || st.Counts != 1 || st.Took != 50*time.Millisecond || st.Limit != 576*mib || st.Watch != WatchWatching || st.Watches != 3 {
		t.Fatalf("%+v", st)
	}
	if len(st.Folders) != 2 || st.Folders[1].Limit != 64*mib {
		t.Fatalf("%+v", st.Folders)
	}
}

// The guess is the last exact count plus what the pool's use grew by since, measured from the lowest the pool was seen at (so what another program
// frees does not hide what the plugin writes), and it never acts.
func TestTheGuessOnlyOverstates(t *testing.T) {
	r := newRig(t)
	r.tick(0)
	r.f.used += 3 * mib
	r.tick(2 * time.Second)
	if g := r.w.Status().Guess; g != 103*mib {
		t.Fatalf("guess %d", g)
	}
	// Another program frees 1 GiB: the guess does not go below the count, and what grows after counts from the lower point.
	r.f.used -= gib
	r.tick(2 * time.Second)
	if g := r.w.Status().Guess; g != 100*mib {
		t.Fatalf("guess %d after a free", g)
	}
	r.f.used += 2 * mib
	r.tick(2 * time.Second)
	if g := r.w.Status().Guess; g != 102*mib {
		t.Fatalf("guess %d", g)
	}
	// A pool that can't be read gives no new guess, and does not stop the counting.
	r.f.usedErr = errors.New("no statvfs")
	r.tick(2 * time.Second)
	if g := r.w.Status().Guess; g != 102*mib {
		t.Fatalf("guess %d", g)
	}
}

// Another program fills the disk: the guess says the plugin grew by 30 GiB, so a count is brought forward, and it is the exact count that
// finds nothing wrong. No action. (The count is what is believed, the guess only asks for it.)
func TestAnotherProgramFillingTheDiskDoesNotStopAPlugin(t *testing.T) {
	r := newRig(t)
	r.tick(0)
	r.f.used += 30 * gib
	if r.tick(2 * time.Second) {
		t.Fatal("stopped")
	}
	if r.f.counts != 2 {
		t.Fatalf("the count was not brought forward: %d", r.f.counts)
	}
	if len(r.over) != 0 || r.w.Status().Over != nil {
		t.Fatal("acted on a guess")
	}
	if st := r.w.Status(); st.Guess != st.Used || st.Used != 100*mib {
		t.Fatalf("%+v", st)
	}
	// And when it keeps happening, the counts are no more often than the duty rule allows: 20 times the last count's duration (1 s here: the
	// floor MinGap is 1 s, 20 * 50 ms is 1 s).
	for range 5 {
		r.f.used += 30 * gib
		r.tick(10 * time.Millisecond)
	}
	if r.f.counts > 2 {
		t.Fatalf("%d counts inside a second", r.f.counts)
	}
}

func TestOnlyAnExactCountOverTheLimitActs(t *testing.T) {
	r := newRig(t)
	r.tick(0)
	r.f.folders[1] = 70 * mib // the data folder is over its 64 MiB
	r.f.used += 70 * mib
	if !r.tick(2 * time.Second) {
		t.Fatal("not over")
	}
	if len(r.over) != 1 || r.over[0] != (Over{Folder: "data", Used: 70 * mib, Limit: 64 * mib}) || r.over[0].By() != 6*mib {
		t.Fatalf("%+v", r.over)
	}
	if st := r.w.Status(); st.Over == nil || st.Used != 170*mib {
		t.Fatalf("%+v", st)
	}
	if !r.tick(time.Hour) || r.f.counts != 2 {
		t.Fatal("it goes on after it acted")
	}
	// The total is under the sum of the limits and the one folder is over: each folder has its own limit, as it would on a pool that enforces them.
	r2 := newRig(t)
	r2.f.folders = []int64{1 * mib, 65 * mib}
	if !r2.tick(0) || len(r2.over) != 1 || r2.over[0].Folder != "data" {
		t.Fatalf("%+v", r2.over)
	}
}

func TestACountIsAtMostFivePercentOfTheTime(t *testing.T) {
	r := newRig(t)
	r.f.cost = 30 * time.Second
	r.tick(0)
	end := r.f.now
	// The guess jumps: it asks for a count, and the 5 % rule says no until 20 * 30 s = 10 minutes after the last count ended.
	r.f.used += gib
	for _, d := range []time.Duration{2 * time.Second, time.Minute, 8 * time.Minute} {
		r.tick(d)
		if r.f.counts != 1 {
			t.Fatalf("a count after %v", r.f.now.Sub(end))
		}
	}
	r.tick(2*time.Minute + time.Second)
	if r.f.counts != 2 {
		t.Fatalf("no count at %v", r.f.now.Sub(end))
	}
	if r.f.now.Sub(end) < 10*time.Minute {
		t.Fatal("too early")
	}
	if got := r.w.Status().Next.Sub(r.f.now); got < 10*time.Minute {
		t.Fatalf("the next count is %v away", got)
	}
}

func TestTheCountIsBroughtForward(t *testing.T) {
	// 90 % of the limit: the data folder (64 MiB) had 10 MiB; the pool grows by 48 MiB, which would put the folder at 58 MiB (more than 57.6 = 90 %)
	// if the plugin did it all. Half the room (27 MiB) is passed first here, so use a folder that is nearer the limit.
	r := newRig(t)
	r.f.folders = []int64{100 * mib, 50 * mib} // room 14 MiB, 90 % is 57.6 MiB
	r.tick(0)
	r.f.used += 6 * mib
	r.tick(2 * time.Second)
	if r.f.counts != 1 {
		t.Fatalf("6 MiB: the folder would be at 56 MiB, under 90 %%: %d counts", r.f.counts)
	}
	r.f.used += 2 * mib // 8 MiB: 58 MiB, over 90 %
	r.tick(2 * time.Second)
	if r.f.counts != 2 {
		t.Fatalf("the 90 %% rule did not bring the count forward: %d", r.f.counts)
	}
	// Half the room: the root folder has 512 - 100 = 412 MiB; the data folder 64 - 50 = 14 MiB, half is 7 MiB.
	r.f.now = r.f.now.Add(time.Minute)
	r.f.folders = []int64{100 * mib, 20 * mib} // room 44 MiB; 90 % is 57.6: growth 38 MiB would cross 90 %, half the room is 22 MiB
	r.tick(0)
	n := r.f.counts
	r.f.used += 21 * mib
	r.tick(2 * time.Second)
	if r.f.counts != n {
		t.Fatalf("21 MiB is under half of 44")
	}
	r.f.used += 2 * mib
	r.tick(2 * time.Second)
	if r.f.counts != n+1 {
		t.Fatalf("23 MiB is over half of 44: %d counts", r.f.counts-n)
	}
}

// A plugin writes while another program frees as much (or more) in the same moments: the pool's use does not grow, so the guess says nothing. The watched
// folders had events, though, and the count follows them as soon as the 5 % rule allows. It acts on what it finds.
func TestAnEventInAWatchedFolderBringsACountForward(t *testing.T) {
	r := newRig(t)
	r.tick(0)
	// Quiet: nothing is counted for the whole wait, and the wait doubled once.
	r.f.cost = 500 * time.Millisecond
	r.tick(2 * time.Second)
	if r.f.counts != 1 {
		t.Fatalf("counts %d", r.f.counts)
	}
	r.f.dirty, r.f.used = true, r.f.used-gib   // an event; and the pool's use fell, which hides what the plugin wrote
	r.f.folders = []int64{100 * mib, 80 * mib} // what it wrote: over the 64 MiB of its volume
	r.tick(2 * time.Second)
	if r.f.counts != 2 || len(r.over) != 1 || r.over[0].Folder != "data" {
		t.Fatalf("counts %d over %+v", r.f.counts, r.over)
	}
}

// An event does not let a count break the 5 % rule: it waits for the floor.
func TestAnEventDoesNotBreakTheFivePercentRule(t *testing.T) {
	r := newRig(t)
	r.f.cost = 2 * time.Second // the floor is 40 s after the count
	r.tick(0)
	r.f.dirty = true
	r.tick(10 * time.Second)
	if r.f.counts != 1 {
		t.Fatalf("a count at 10 s: %d", r.f.counts)
	}
	r.tick(31 * time.Second)
	if r.f.counts != 2 {
		t.Fatalf("no count at the floor: %d", r.f.counts)
	}
}

// With nothing changing the wait doubles from 15 s to an hour, and a count that finds a change starts it over.
func TestTheWaitDoublesWhileNothingChanges(t *testing.T) {
	r := newRig(t)
	r.tick(0)
	next := func() time.Duration { return r.w.Status().Next.Sub(r.f.now) }
	want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	// After the first count the wait is the base, the next ones double.
	if g := next(); g != want[0] {
		t.Fatalf("first wait %v", g)
	}
	for i := 1; i < len(want); i++ {
		r.tick(next())
		if g := next(); g != want[i] {
			t.Fatalf("wait %d is %v, want %v", i, g, want[i])
		}
	}
	// Nothing happens in between: no count before it is due.
	n := r.f.counts
	r.tick(59 * time.Minute)
	if r.f.counts != n {
		t.Fatal("a count before its time")
	}
	// The plugin wrote 5 MiB: the count finds it, and the wait starts again.
	r.f.folders[0] += 5 * mib
	r.f.used += 5 * mib
	r.tick(2 * time.Minute)
	if r.f.counts != n+1 {
		t.Fatal("no count")
	}
	if g := next(); g != 15*time.Second {
		t.Fatalf("after a change the wait is %v", g)
	}
}

func TestACountThatDidNotFinishGoesOnAsSoonAsItMay(t *testing.T) {
	r := newRig(t)
	r.f.inc = true
	r.f.cost = 10 * time.Second
	r.tick(0)
	if st := r.w.Status(); !st.Incomplete || st.Next.Sub(r.f.now) != 200*time.Second {
		t.Fatalf("%+v", st)
	}
	r.f.inc, r.f.cost = false, time.Second
	r.tick(200 * time.Second)
	if r.f.counts != 2 || r.w.Status().Incomplete {
		t.Fatalf("%d %+v", r.f.counts, r.w.Status())
	}
}

func TestACountThatFailsIsSaidAndTriedAgain(t *testing.T) {
	r := newRig(t)
	r.f.err = errors.New("the folder is not there")
	r.tick(0)
	if st := r.w.Status(); st.Err == "" || st.Counts != 0 || st.Used != 0 {
		t.Fatalf("%+v", st)
	}
	r.f.err = nil
	r.tick(20 * time.Second)
	if st := r.w.Status(); st.Err != "" || st.Counts != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestTheWatchStateIsShown(t *testing.T) {
	r := newRig(t)
	r.f.state = WatchUnwatched
	r.tick(0)
	if st := r.w.Status(); st.Watch != WatchUnwatched || st.WatchWhy != "because" {
		t.Fatalf("%+v", st)
	}
}

func TestNewRefusesWhatIsNotUsable(t *testing.T) {
	if _, err := New(Config{Folders: []Folder{{Name: "a", Path: "/x"}}}); err == nil {
		t.Fatal("no way to read the pool")
	}
	if _, err := New(Config{Used: func() (uint64, error) { return 0, nil }}); err == nil {
		t.Fatal("no folder")
	}
}
