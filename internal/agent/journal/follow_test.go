package journal_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/moriyoshi/wei/internal/agent/journal"
	jt "github.com/moriyoshi/wei/internal/agent/journal/journaltest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

type sink struct {
	mu   sync.Mutex
	msgs []agentapi.LogsMsg
	gate chan struct{}
	fail error
}

func (s *sink) send(m agentapi.LogsMsg) error {
	if s.gate != nil {
		<-s.gate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	s.msgs = append(s.msgs, m)
	return nil
}

func (s *sink) all() []agentapi.LogsMsg {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agentapi.LogsMsg(nil), s.msgs...)
}

// texts are the messages of the entries so far, in order.
func (s *sink) texts() []string {
	var out []string
	for _, m := range s.all() {
		if m.T == agentapi.LogsEntry {
			out = append(out, m.Msg)
		}
	}
	return out
}

func (s *sink) of(t string) []agentapi.LogsMsg {
	var out []agentapi.LogsMsg
	for _, m := range s.all() {
		if m.T == t {
			out = append(out, m)
		}
	}
	return out
}

func (s *sink) lastCursor() string {
	c := ""
	for _, m := range s.all() {
		if m.C != "" {
			c = m.C
		}
	}
	return c
}

type running struct {
	s      *sink
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// end waits for the follower to end and gives its error.
func (r *running) end(t *testing.T) error {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the follower did not end")
	}
	return r.err
}

func start(t *testing.T, j *jt.Journal, open agentapi.LogsOpen, mod func(*journal.Config)) *running {
	t.Helper()
	c := journal.Config{Runner: j, BackoffMin: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond, PosEvery: time.Hour}
	if mod != nil {
		mod(&c)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &sink{}
	r := &running{s: s, cancel: cancel, done: make(chan struct{})}
	go func() { r.err = journal.New(c).Run(ctx, open, s.send); close(r.done) }()
	t.Cleanup(func() {
		cancel()
		r.end(t)
	})
	return r
}

func (r *running) want(t *testing.T, what string, cond func() bool) {
	t.Helper()
	if !jt.WaitFor(5*time.Second, cond) {
		t.Fatalf("waiting for %s; got %v", what, r.s.texts())
	}
}

func eq(a []string, b ...string) bool { return strings.Join(a, "|") == strings.Join(b, "|") }

func TestAFirstStartFollowsFromTheEndOfTheJournal(t *testing.T) {
	j := jt.NewJournal()
	j.Add("old 1")
	j.Add("old 2")
	r := start(t, j, agentapi.LogsOpen{V: 1}, nil)
	r.want(t, "hello", func() bool { return len(r.s.of(agentapi.LogsHello)) == 1 && j.Follows() == 1 })
	if m := r.s.all()[0]; m.T != agentapi.LogsHello || m.Reader != "systemd journal" || m.Boot != j.Boot() {
		t.Errorf("first message %+v", m)
	}
	j.Add("new 1")
	j.Add("new 2")
	r.want(t, "new entries", func() bool { return eq(r.s.texts(), "new 1", "new 2") })
	m := r.s.of(agentapi.LogsEntry)[0]
	if m.Pri == nil || *m.Pri != 6 || m.C == "" || m.TS == 0 || m.Boot != j.Boot() {
		t.Errorf("%+v", m)
	}
}

func TestFromStartReadsWhatTheJournalHolds(t *testing.T) {
	j := jt.NewJournal()
	j.Add("a")
	j.Add("b")
	r := start(t, j, agentapi.LogsOpen{V: 1, FromStart: true}, nil)
	r.want(t, "all", func() bool { return eq(r.s.texts(), "a", "b") })
}

func TestAResumeGoesOnAfterTheCursorNeitherLosingNorRepeating(t *testing.T) {
	j := jt.NewJournal()
	j.Add("1")
	c2 := j.Add("2")
	j.Add("3")
	r := start(t, j, agentapi.LogsOpen{V: 1, Cursor: c2}, nil)
	r.want(t, "3", func() bool { return eq(r.s.texts(), "3") })
	j.Add("4")
	r.want(t, "4", func() bool { return eq(r.s.texts(), "3", "4") })
	if len(r.s.of(agentapi.LogsGap)) != 0 {
		t.Errorf("a gap where there is none: %+v", r.s.of(agentapi.LogsGap))
	}
	if a := j.LastFollow(); a.After != c2 {
		t.Errorf("%+v", a)
	}
}

func TestJournalctlThatEndsIsStartedAgainFromTheLastCursor(t *testing.T) {
	j := jt.NewJournal()
	r := start(t, j, agentapi.LogsOpen{V: 1}, nil)
	r.want(t, "started", func() bool { return j.Follows() == 1 })
	j.Add("a")
	r.want(t, "a", func() bool { return eq(r.s.texts(), "a") })
	j.Kill() // journald restarted, or journalctl was killed
	j.Add("b while away")
	j.Add("c while away")
	r.want(t, "the ones that came while it was away", func() bool { return eq(r.s.texts(), "a", "b while away", "c while away") })
	if j.Follows() < 2 {
		t.Errorf("%d starts", j.Follows())
	}
	if len(r.s.of(agentapi.LogsGap)) != 0 {
		t.Errorf("a gap: %+v", r.s.of(agentapi.LogsGap))
	}
}

func TestAnEntryThatJournalctlGivesAgainIsLeftOut(t *testing.T) {
	j := jt.NewJournal()
	j.Inclusive = true
	j.Add("1")
	c2 := j.Add("2")
	j.Add("3")
	r := start(t, j, agentapi.LogsOpen{V: 1, Cursor: c2}, nil)
	r.want(t, "3", func() bool { return eq(r.s.texts(), "3") })
	time.Sleep(50 * time.Millisecond)
	if !eq(r.s.texts(), "3") {
		t.Errorf("%v", r.s.texts())
	}
}

func TestEntriesTheJournalNoLongerHadAreAGapWithTheirNumber(t *testing.T) {
	j := jt.NewJournal()
	c3 := ""
	for i := 1; i <= 20; i++ {
		c := j.Add(fmt.Sprint("e", i))
		if i == 3 {
			c3 = c
		}
	}
	j.Vacuum(12) // entries 4 to 12 are gone: 9 of them
	r := start(t, j, agentapi.LogsOpen{V: 1, Cursor: c3, Time: 1_700_000_003_000_000}, nil)
	r.want(t, "the rest", func() bool { return len(r.s.texts()) == 8 })
	g := r.s.of(agentapi.LogsGap)
	if len(g) != 1 || g[0].Kind != "gap" || g[0].Entries != 9 || g[0].From != 1_700_000_003_000_000 || g[0].To == 0 || !strings.Contains(g[0].Reason, "vacuumed") {
		t.Fatalf("%+v", g)
	}
	// The gap comes before the entry after it.
	all := r.s.all()
	var gi, ei int
	for i, m := range all {
		if m.T == agentapi.LogsGap {
			gi = i
		}
		if m.T == agentapi.LogsEntry && ei == 0 {
			ei = i
		}
	}
	if gi > ei {
		t.Errorf("the gap is after the first entry")
	}
}

// A machine restored from a snapshot has a journal that is behind the host's
// position: journalctl would say nothing until the numbers passed it. The
// current boot is read from its beginning. The agent says nothing of the restore:
// the host knows it from the instance's generation.
func TestARestoredMachineReadsItsCurrentBootNotSilence(t *testing.T) {
	j := jt.NewJournal()
	for i := 1; i <= 50; i++ {
		j.Add(fmt.Sprint("before ", i))
	}
	c50 := jt.CursorOf(j.Series(), 50, j.Boot())
	j.Restore(20, "cccc3333cccc3333cccc3333cccc3333") // the snapshot had 20 entries
	j.Add("after restore 1")
	j.Add("after restore 2")
	r := start(t, j, agentapi.LogsOpen{V: 1, Cursor: c50, Time: 1_700_000_050_000_000}, nil)
	r.want(t, "the entries of the new boot", func() bool { return eq(r.s.texts(), "after restore 1", "after restore 2") })
	if g := r.s.of(agentapi.LogsGap); len(g) != 0 {
		t.Fatalf("the agent says something of the restore: %+v", g)
	}
	if a := j.LastFollow(); !a.CurrentBoot || a.After != "" {
		t.Errorf("%+v", a)
	}
	// Entries that come later are followed as usual.
	j.Add("later")
	r.want(t, "later", func() bool { return eq(r.s.texts(), "after restore 1", "after restore 2", "later") })
	if len(r.s.of(agentapi.LogsGap)) != 0 {
		t.Errorf("gaps: %+v", r.s.of(agentapi.LogsGap))
	}
}

func TestAJournalOfAnotherSeriesIsAGapAndTheCurrentBootIsRead(t *testing.T) {
	j := jt.NewJournal()
	c := j.Add("old")
	j.Replace("dddd4444dddd4444dddd4444dddd4444", "eeee5555eeee5555eeee5555eeee5555")
	j.Add("new 1")
	j.Add("new 2")
	r := start(t, j, agentapi.LogsOpen{V: 1, Cursor: c}, nil)
	r.want(t, "the new journal", func() bool { return eq(r.s.texts(), "new 1", "new 2") })
	g := r.s.of(agentapi.LogsGap)
	if len(g) != 1 || g[0].Kind != "gap" {
		t.Fatalf("%+v", g)
	}
}

// The position the host has is gone from the journal (another series: it was cleared) but the boot is the same and its
// entries are still there: what the host already holds of that boot is not sent again, found by the monotonic clock, so
// that a wall clock that was set back (NTP after the start) loses nothing.
func TestAGoneCursorOfTheSameBootDoesNotSendTheEntriesTheHostHasEvenIfTheClockWasSetBack(t *testing.T) {
	j := jt.NewJournal()
	var last string
	for i := 0; i < 5; i++ {
		last = j.Add(fmt.Sprint("had ", i))
	}
	lastTime, lastMono := int64(1_700_000_000_000_000+5*1_000_000), int64(5_000_000)
	boot := j.Boot()
	// The journal is made again (a new series) with the same entries of the boot (the same monotonic times), and two
	// that the host never saw; the wall clock went back an hour in between.
	j.Replace("dddd4444dddd4444dddd4444dddd4444", boot)
	j.SetMono(0)
	j.SetTime(1_700_000_000_000_000 - 3_600_000_000)
	for i := 0; i < 5; i++ {
		j.Add(fmt.Sprint("had ", i))
	}
	j.Add("new 1")
	j.Add("new 2")
	r := start(t, j, agentapi.LogsOpen{V: 1, Cursor: last, Boot: boot, Time: lastTime, Mono: lastMono}, nil)
	r.want(t, "only what is new", func() bool { return eq(r.s.texts(), "new 1", "new 2") })
	if g := r.s.of(agentapi.LogsGap); len(g) != 1 || g[0].Kind != "gap" {
		t.Errorf("%+v", g)
	}
}

func TestACursorThatIsNotOneAndAnEmptyJournalAreGaps(t *testing.T) {
	j := jt.NewJournal()
	j.Add("x")
	r := start(t, j, agentapi.LogsOpen{V: 1, Cursor: "garbage"}, nil)
	r.want(t, "x", func() bool { return eq(r.s.texts(), "x") })
	if g := r.s.of(agentapi.LogsGap); len(g) != 1 {
		t.Errorf("%+v", g)
	}
	j2 := jt.NewJournal()
	r2 := start(t, j2, agentapi.LogsOpen{V: 1, Cursor: jt.CursorOf(j2.Series(), 5, j2.Boot())}, nil)
	r2.want(t, "a gap", func() bool { return len(r2.s.of(agentapi.LogsGap)) == 1 })
	if g := r2.s.of(agentapi.LogsGap)[0]; !strings.Contains(g.Reason, "empty") {
		t.Errorf("%+v", g)
	}
}

func TestNoEntryOfTheCurrentBootMeansTheOldestThereIs(t *testing.T) {
	j := jt.NewJournal()
	c := j.Add("old")
	j.Replace("dddd4444dddd4444dddd4444dddd4444", "eeee5555eeee5555eeee5555eeee5555")
	j.Add("kept")
	j.BootFails = true
	r := start(t, j, agentapi.LogsOpen{V: 1, Cursor: c}, nil)
	r.want(t, "the oldest", func() bool { return eq(r.s.texts(), "kept") })
}

func TestTheRateLimitDropsAndCountsAndTheCursorMovesOn(t *testing.T) {
	j := jt.NewJournal()
	r := start(t, j, agentapi.LogsOpen{V: 1}, func(c *journal.Config) { c.RatePerSecond, c.Burst = 5, 5 })
	r.want(t, "started", func() bool { return j.Follows() == 1 })
	last := ""
	for i := 0; i < 200; i++ {
		last = j.Add(fmt.Sprint("n", i))
	}
	r.want(t, "all entries to be dealt with", func() bool {
		n := int64(len(r.s.of(agentapi.LogsEntry)))
		for _, d := range r.s.of(agentapi.LogsDrop) {
			n += d.D.Rate
		}
		return n == 200 && r.s.lastCursor() == last
	})
	got := len(r.s.of(agentapi.LogsEntry))
	if got < 5 || got > 60 {
		t.Errorf("%d entries passed a limit of 5 a second", got)
	}
}

func TestTheHostPacesTheAgentAndTheJournalIsTheBuffer(t *testing.T) {
	j := jt.NewJournal()
	r := start(t, j, agentapi.LogsOpen{V: 1}, nil)
	r.want(t, "started", func() bool { return j.Follows() == 1 })
	r.s.gate = make(chan struct{}) // the host does not take anything
	for i := 0; i < 100; i++ {
		j.Add(fmt.Sprint("n", i))
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(r.s.texts()); n != 0 {
		t.Fatalf("%d entries were sent while the host did not take any", n)
	}
	// What journalctl wrote: the pipe is not buffered, so at most the entry that
	// is being sent (and the next one, being parsed) were taken out of the journal.
	written := j.Written()
	if written > 3 {
		t.Errorf("%d entries were taken out of the journal while the host took none", written)
	}
	close(r.s.gate)
	r.want(t, "all in order", func() bool {
		got := r.s.texts()
		if len(got) != 100 {
			return false
		}
		for i, m := range got {
			if m != fmt.Sprint("n", i) {
				return false
			}
		}
		return true
	})
}

func TestEndingTheStreamEndsJournalctl(t *testing.T) {
	j := jt.NewJournal()
	r := start(t, j, agentapi.LogsOpen{V: 1}, nil)
	r.want(t, "started", func() bool { return j.Follows() == 1 })
	r.cancel()
	r.end(t)
	if !jt.WaitFor(2*time.Second, j.AllClosed) {
		t.Error("a journalctl was left running")
	}
}

func TestAHostThatIsGoneEndsTheFollower(t *testing.T) {
	j := jt.NewJournal()
	r := start(t, j, agentapi.LogsOpen{V: 1}, nil)
	r.want(t, "started", func() bool { return j.Follows() == 1 })
	r.s.mu.Lock()
	r.s.fail = errors.New("stream closed")
	r.s.mu.Unlock()
	j.Add("x")
	if err := r.end(t); err == nil || err.Error() != "stream closed" {
		t.Errorf("%v", err)
	}
}

func TestAMachineWithoutAJournalSaysSo(t *testing.T) {
	j := jt.NewJournal()
	j.Missing = "this machine has no journalctl"
	r := start(t, j, agentapi.LogsOpen{V: 1}, nil)
	if err := r.end(t); err != nil {
		t.Error(err)
	}
	m := r.s.all()
	if len(m) != 1 || m[0].T != agentapi.LogsState || m[0].State != string(api.LogsNoJournal) || m[0].Reason == "" {
		t.Errorf("%+v", m)
	}
}

func TestAJournalctlThatNeverStartsIsFailingAfterSomeTries(t *testing.T) {
	j := jt.NewJournal()
	j.FollowFail = 1000
	r := start(t, j, agentapi.LogsOpen{V: 1}, nil)
	if err := r.end(t); err == nil {
		t.Error("no error")
	}
	st := r.s.of(agentapi.LogsState)
	if len(st) != 1 || st[0].State != string(api.LogsFailing) {
		t.Errorf("%+v", r.s.all())
	}
}

func TestPositionsSayWhetherTheEndWasReached(t *testing.T) {
	j := jt.NewJournal()
	j.Add("old")
	r := start(t, j, agentapi.LogsOpen{V: 1}, nil)
	r.want(t, "an up position", func() bool {
		for _, m := range r.s.of(agentapi.LogsPos) {
			if m.Up {
				return true
			}
		}
		return false
	})
}

func TestEntriesCarryTheFlagsOfWhatWasLeftOut(t *testing.T) {
	j := jt.NewJournal()
	j.Add(strings.Repeat("x", api.LogMaxMessage+10))
	j.AddRaw(func(cursor string, seq uint64, rt int64, series, boot string) []byte {
		return jt.ExportBytes(jt.Field{"__CURSOR", cursor}, jt.Field{"__REALTIME_TIMESTAMP", fmt.Sprint(rt)}, jt.Field{"__SEQNUM", fmt.Sprint(seq)},
			jt.Field{"__SEQNUM_ID", series}, jt.Field{"_BOOT_ID", boot}, jt.Field{"MESSAGE", "esc\x1b[0m \xff"})
	})
	r := start(t, j, agentapi.LogsOpen{V: 1, FromStart: true}, nil)
	r.want(t, "two entries", func() bool { return len(r.s.of(agentapi.LogsEntry)) == 2 })
	e := r.s.of(agentapi.LogsEntry)
	if !e[0].Trunc || len(e[0].Msg) != api.LogMaxMessage {
		t.Errorf("trunc %v len %d", e[0].Trunc, len(e[0].Msg))
	}
	if e[1].Ctl != 1 || !e[1].Bin || e[1].Pri != nil {
		t.Errorf("%+v", e[1])
	}
}

// journalctl of systemd before 254 (Rocky 9, Debian 12, Ubuntu 22.04) has no sequence numbers in its output: the cursor can't
// be judged, so journalctl is asked to go on after it, with no gap record and nothing sent twice.
func TestAJournalWithoutSequenceNumbersGoesOnAfterTheCursor(t *testing.T) {
	j := jt.NewJournal()
	j.NoSeq = true
	var last string
	for i := 0; i < 5; i++ {
		last = j.Add(fmt.Sprint("had ", i))
	}
	j.Add("new 1")
	j.Add("new 2")
	r := start(t, j, agentapi.LogsOpen{V: 1, Cursor: last, Boot: j.Boot(), Time: 1_700_000_000_000_000 + 5*1_000_000, Mono: 5_000_000}, nil)
	r.want(t, "only what is new", func() bool { return eq(r.s.texts(), "new 1", "new 2") })
	if g := r.s.of(agentapi.LogsGap); len(g) != 0 {
		t.Errorf("a gap where nothing is known to be missing: %+v", g)
	}
	if a := j.LastFollow(); a.After != last {
		t.Errorf("%+v", a)
	}
}
