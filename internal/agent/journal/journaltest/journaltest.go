// Package journaltest is a journal that behaves like journalctl where the
// follower depends on it, for tests of the follower and of the fake machines
// of incustest. It speaks the export format through journal.Runner.
package journaltest

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"github.com/moriyoshi/wei/internal/agent/journal"
	"io"
	"strings"
	"sync"
	"time"
)

// expEntry writes an entry as journalctl --output=export does: a text field
// when the value has no newline and is printable, else the binary form.
// Field is one field of an entry.
type Field [2]string // name, value

func ExportBytes(fields ...Field) []byte {
	var b bytes.Buffer
	for _, f := range fields {
		text := !strings.ContainsAny(f[1], "\n") && !strings.ContainsFunc(f[1], func(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f })
		if text && !strings.Contains(f[1], "\xff") {
			fmt.Fprintf(&b, "%s=%s\n", f[0], f[1])
			continue
		}
		b.WriteString(f[0])
		b.WriteByte('\n')
		var sz [8]byte
		binary.LittleEndian.PutUint64(sz[:], uint64(len(f[1])))
		b.Write(sz[:])
		b.WriteString(f[1])
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.Bytes()
}

func CursorOf(series string, seq uint64, boot string) string {
	return fmt.Sprintf("s=%s;i=%x;b=%s;m=1;t=1;x=1", series, seq, boot)
}

// Journal is a journal that fakeRunner follows. It has the behaviour of the
// journalctl of systemd 255 where the follower depends on it: --after-cursor of
// a cursor beyond the end of the series says nothing; of an unknown series it
// goes on from entries by time (here: from the start), and --lines=0 follows
// from the end.
type Journal struct {
	mu      sync.Mutex
	series  string
	boot    string
	entries []fjEntry
	seq     uint64
	rt      int64
	wake    chan struct{}
	// TailErr makes Tail fail.
	TailErr error
	// followErr makes Follow fail (n times).
	FollowFail int
	follows    []journal.Args
	procs      []*fakeProc
	Missing    string
	// Inclusive: --after-cursor with a cursor it can't match exactly goes on from
	// the entry of that number, not after it (what systemd 255 does when the
	// rest of the cursor doesn't match).
	Inclusive bool
	// NoSeq: the entries have no __SEQNUM and __SEQNUM_ID (what journalctl of systemd before 254 gives).
	NoSeq bool
	// BootFails: --boot=0 ends at once with an error (no entry of this boot).
	BootFails bool
	// mono is the monotonic clock of the boot, microseconds: it only grows within a boot (SetMono, Reboot).
	mono int64
	// written counts the entries journalctl's pipe took.
	written int
}

type fjEntry struct {
	series, boot string
	seq          uint64
	rt           int64
	raw          func(cursor string) []byte
}

func NewJournal() *Journal {
	return &Journal{series: "aaaa1111aaaa1111aaaa1111aaaa1111", boot: "bbbb2222bbbb2222bbbb2222bbbb2222", rt: 1_700_000_000_000_000, wake: make(chan struct{})}
}

// add appends an entry with the message and returns its cursor.
func (j *Journal) Add(msg string, extra ...Field) string {
	j.mu.Lock()
	j.mono += 1_000_000
	mono := j.mono
	j.mu.Unlock()
	return j.AddRaw(func(cursor string, seq uint64, rt int64, series, boot string) []byte {
		f := []Field{{"__CURSOR", cursor}, {"__REALTIME_TIMESTAMP", fmt.Sprint(rt)}, {"__MONOTONIC_TIMESTAMP", fmt.Sprint(mono)}, {"__SEQNUM", fmt.Sprint(seq)}, {"__SEQNUM_ID", series}, {"_BOOT_ID", boot}, {"MESSAGE", msg}}
		if j.NoSeq {
			// systemd before 254 doesn't put the sequence number and its id in the export format.
			f = append(f[:3:3], f[5:]...)
		}
		hasPri := false
		for _, e := range extra {
			hasPri = hasPri || e[0] == "PRIORITY"
		}
		if !hasPri {
			f = append(f, Field{"PRIORITY", "6"})
		}
		return ExportBytes(append(f, extra...)...)
	})
}

func (j *Journal) AddRaw(mk func(cursor string, seq uint64, rt int64, series, boot string) []byte) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.seq++
	j.rt += 1_000_000
	c := CursorOf(j.series, j.seq, j.boot)
	series, boot, seq, rt := j.series, j.boot, j.seq, j.rt
	j.entries = append(j.entries, fjEntry{series, boot, seq, rt, func(cursor string) []byte { return mk(cursor, seq, rt, series, boot) }})
	close(j.wake)
	j.wake = make(chan struct{})
	return c
}

// SetTime sets the clock the entries are stamped by: the next entry is a second after rt (microseconds).
func (j *Journal) SetTime(rt int64) { j.mu.Lock(); j.rt = rt; j.mu.Unlock() }

// reboot: a new boot id, the same series (a persistent journal).
func (j *Journal) Reboot(newBoot string) { j.mu.Lock(); j.boot, j.mono = newBoot, 0; j.mu.Unlock() }

// SetMono sets the monotonic clock of the boot: the next entry is a second after it.
func (j *Journal) SetMono(m int64) { j.mu.Lock(); j.mono = m; j.mu.Unlock() }

// vacuum removes the entries with a sequence number up to and including n.
func (j *Journal) Vacuum(n uint64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var keep []fjEntry
	for _, e := range j.entries {
		if e.seq > n {
			keep = append(keep, e)
		}
	}
	j.entries = keep
}

// restore goes back: only the entries up to and including n stay, and the
// numbers go on from there (a machine restored from a snapshot).
func (j *Journal) Restore(n uint64, newBoot string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var keep []fjEntry
	for _, e := range j.entries {
		if e.seq <= n {
			keep = append(keep, e)
		}
	}
	j.entries, j.seq, j.boot = keep, n, newBoot
}

// replace makes a new journal (a new series): what was there is gone.
func (j *Journal) Replace(series, boot string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entries, j.seq, j.series, j.boot = nil, 0, series, boot
}

func (j *Journal) Unavailable() string { j.mu.Lock(); defer j.mu.Unlock(); return j.Missing }
func (j *Journal) BootID() string      { j.mu.Lock(); defer j.mu.Unlock(); return j.boot }

func (j *Journal) Tail(ctx context.Context) (*journal.Entry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.TailErr != nil {
		return nil, j.TailErr
	}
	if len(j.entries) == 0 {
		return nil, nil
	}
	e := j.entries[len(j.entries)-1]
	return journal.NewReader(bytes.NewReader(e.raw(CursorOf(e.series, e.seq, e.boot))), journal.DefaultLimits()).Next()
}

type fakeProc struct {
	pr      *io.PipeReader
	pw      *io.PipeWriter
	cancel  context.CancelFunc
	done    chan struct{}
	closed  bool
	mu      sync.Mutex
	args    journal.Args
	waitErr error
}

func (p *fakeProc) Read(b []byte) (int, error) { return p.pr.Read(b) }
func (p *fakeProc) Wait() (string, error)      { <-p.done; return "", p.waitErr }
func (p *fakeProc) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.cancel()
	_ = p.pw.Close()
	<-p.done
}
func (p *fakeProc) isClosed() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.closed }

func (j *Journal) Follow(ctx context.Context, a journal.Args) (journal.Proc, error) {
	j.mu.Lock()
	j.follows = append(j.follows, a)
	if j.FollowFail > 0 {
		j.FollowFail--
		j.mu.Unlock()
		return nil, fmt.Errorf("fake journalctl failed to start")
	}
	// Where to start is fixed here, in the call that counts the follow, as a journalctl that has started has read its place: an entry
	// added once Follows() has counted it is read by --lines=0, one added before is not.
	cursor, haveCursor := journal.ParseCursor(a.After)
	var start uint64 // entries with seq > start (in the series), by index of j.entries
	idx := 0
	switch {
	case a.After != "" && haveCursor && strings.EqualFold(cursor.Series, j.series):
		start = cursor.Seq
		if j.Inclusive && start > 0 {
			start--
		}
		idx = len(j.entries)
		for i, e := range j.entries {
			if e.seq > start {
				idx = i
				break
			}
		}
	case a.After != "":
		idx = 0 // another series: from "the nearest time": here the start
	case a.Lines == "0":
		idx = len(j.entries)
	}
	if a.CurrentBoot {
		for idx < len(j.entries) && j.entries[idx].boot != j.boot {
			idx++
		}
	}
	BootFails := j.BootFails && a.CurrentBoot
	j.mu.Unlock()
	pr, pw := io.Pipe()
	pctx, cancel := context.WithCancel(ctx)
	p := &fakeProc{pr: pr, pw: pw, cancel: cancel, done: make(chan struct{}), args: a}
	if BootFails {
		p.waitErr = fmt.Errorf("exit status 1: No journal boot entry found from the specified boot offset")
		close(p.done)
		_ = pw.Close()
		return p, nil
	}
	j.mu.Lock()
	j.procs = append(j.procs, p)
	j.mu.Unlock()
	go func() {
		defer close(p.done)
		defer func() { _ = pw.Close() }()
		sentSeq := uint64(0)
		_ = sentSeq
		for {
			j.mu.Lock()
			if idx < len(j.entries) {
				e := j.entries[idx]
				idx++
				j.mu.Unlock()
				if _, err := pw.Write(e.raw(CursorOf(e.series, e.seq, e.boot))); err != nil {
					return
				}
				j.mu.Lock()
				j.written++
				j.mu.Unlock()
				continue
			}
			// a restore may have made the list shorter than idx
			if idx > len(j.entries) {
				idx = len(j.entries)
			}
			wake := j.wake
			j.mu.Unlock()
			select {
			case <-wake:
			case <-pctx.Done():
				return
			}
		}
	}()
	return p, nil
}

func (j *Journal) LastFollow() journal.Args {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.follows) == 0 {
		return journal.Args{}
	}
	return j.follows[len(j.follows)-1]
}

func (j *Journal) Follows() int { j.mu.Lock(); defer j.mu.Unlock(); return len(j.follows) }

// kill ends every journalctl that runs, as a journald restart does.
func (j *Journal) Kill() {
	j.mu.Lock()
	ps := append([]*fakeProc(nil), j.procs...)
	j.mu.Unlock()
	for _, p := range ps {
		if !p.isClosed() {
			p.Close()
		}
	}
}

func WaitFor(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// Boot is the boot id of the entries now written.
func (j *Journal) Boot() string { return j.BootID() }

// Series is the id of the journal's sequence numbers.
func (j *Journal) Series() string { j.mu.Lock(); defer j.mu.Unlock(); return j.series }

// Seq is the number of the last entry written.
func (j *Journal) Seq() uint64 { j.mu.Lock(); defer j.mu.Unlock(); return j.seq }

// Written counts the entries taken out of the journal by any journalctl.
func (j *Journal) Written() int { j.mu.Lock(); defer j.mu.Unlock(); return j.written }

// AllClosed says whether every journalctl started has ended.
func (j *Journal) AllClosed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, p := range j.procs {
		if !p.isClosed() {
			return false
		}
	}
	return true
}
