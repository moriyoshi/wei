// Package changelog is the daemon's one permanent log of what changed: operations, volumes, egress rules. It is a file of lines of
// JSON in the state directory, rotated by size, that survives restarts. Traffic decisions are not here (the egress audit has them),
// and neither are the steps of an operation (the operation's own log).
//
// What goes in is names and short text, never a secret's value: the callers pass what they would show a person, and every text is
// cleaned (control characters, invalid UTF-8) and shortened here, since some of it comes from a guest.
package changelog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
)

// The defaults: four files of 16 MiB.
const (
	DefaultFileSize = 16 << 20
	DefaultFiles    = 4
	// FileName is the active file's name; the older ones are FileName.1 (the newest of them) to FileName.<files-1>.
	FileName = "changes.jsonl"

	ringSize   = 1000
	maxLine    = 1 << 20 // a line longer than this is skipped when read (a damaged file); an entry is far shorter
	readChunk  = 64 << 10
	maxDefault = 500
)

// Limits on the text of an entry.
const (
	maxSubject = 200
	maxDetail  = 600
	maxBy      = 100
	maxMachine = 63
)

// Options configures a Log.
type Options struct {
	// Dir is the state directory. "" keeps the entries in memory only (tests of other packages).
	Dir string
	// FileSize is the size at which the active file is rotated (0: DefaultFileSize), Files how many files are kept, the active one
	// and the older ones (0: DefaultFiles). The log never takes more than FileSize x Files (and one entry).
	FileSize int64
	Files    int
	Now      func() time.Time
	Log      *slog.Logger
}

// Log is the change log. A nil *Log accepts entries and keeps nothing, so a service that is given none needs no check.
type Log struct {
	o   Options
	log *slog.Logger

	mu   sync.Mutex
	f    *os.File
	size int64
	seq  uint64
	// ring holds the newest entries, so that the usual question (the last few of an environment) is not a read of the files.
	// complete says that it holds everything the log has (nothing older is in a file).
	ring     []rec
	complete bool
	failed   bool // a write failed and was said once

	subMu sync.Mutex
	subs  map[chan struct{}]struct{}
}

type rec struct {
	seq uint64
	e   api.ChangeEntry
}

// Open opens the log: the files are read for the newest entries and the next number.
func Open(o Options) (*Log, error) {
	if o.FileSize <= 0 {
		o.FileSize = DefaultFileSize
	}
	if o.Files <= 0 {
		o.Files = DefaultFiles
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	l := &Log{o: o, log: o.Log, subs: map[chan struct{}]struct{}{}, complete: true}
	if l.log == nil {
		l.log = slog.New(slog.DiscardHandler)
	}
	if o.Dir == "" {
		return l, nil
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, err
	}
	// Load the newest entries, newest first, from every file until the ring is full.
	var loaded []rec
	l.complete = true
	for i := 0; i < o.Files; i++ {
		f, err := os.Open(l.path(i))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		st, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		full := false
		err = eachReverse(f, st.Size(), func(line []byte) bool {
			if r, ok := parse(line); ok {
				if len(loaded) >= ringSize {
					full = true
					return false
				}
				loaded = append(loaded, r)
			}
			return true
		})
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		if full {
			l.complete = false
			break
		}
	}
	slices.Reverse(loaded)
	l.ring = loaded
	if n := len(loaded); n > 0 {
		l.seq = loaded[n-1].seq
	}
	f, size, err := openActive(l.path(0))
	if err != nil {
		return nil, err
	}
	l.f, l.size = f, size
	return l, nil
}

func (l *Log) path(i int) string {
	p := filepath.Join(l.o.Dir, FileName)
	if i > 0 {
		p += "." + strconv.Itoa(i)
	}
	return p
}

func openActive(p string) (*os.File, int64, error) {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	size := st.Size()
	if size > 0 {
		// A write that was cut off (a crash) left a line without its end: the next entry starts on a line of its own.
		var last [1]byte
		if rf, err := os.Open(p); err == nil {
			_, rerr := rf.ReadAt(last[:], size-1)
			_ = rf.Close()
			if rerr == nil && last[0] != '\n' {
				if n, werr := f.Write([]byte{'\n'}); werr == nil {
					size += int64(n)
				}
			}
		}
	}
	return f, size, nil
}

// Close closes the file.
func (l *Log) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
}

// Subscribe returns a channel that is signalled (not for every entry: once is enough) after entries were added, and a function that
// ends the subscription.
func (l *Log) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	if l == nil {
		return ch, func() {}
	}
	l.subMu.Lock()
	l.subs[ch] = struct{}{}
	l.subMu.Unlock()
	return ch, func() {
		l.subMu.Lock()
		delete(l.subs, ch)
		l.subMu.Unlock()
	}
}

func (l *Log) notify() {
	l.subMu.Lock()
	for ch := range l.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	l.subMu.Unlock()
}

// Latest is the id of the newest entry ("" when there is none).
func (l *Log) Latest() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seq == 0 {
		return ""
	}
	return strconv.FormatUint(l.seq, 10)
}

// Clean makes text from a guest (or anything not trusted) fit for an entry: control characters and bytes that are not UTF-8 become a
// space (or a question mark), and it is cut to n bytes at a character's end.
func Clean(s string, n int) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= n {
			break
		}
		switch {
		case r == utf8.RuneError, r == 0xfffd:
			r = '?'
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029:
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > n {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Add writes an entry. The ID, the time (when zero) and the class of By are set here. Nothing that fails here may fail the change that
// is logged: a write error is said once in the daemon's log and the entry stays in memory.
func (l *Log) Add(e api.ChangeEntry) {
	if l == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = l.o.Now()
	}
	e.Time = e.Time.UTC()
	e.Environment = Clean(e.Environment, maxSubject)
	e.Kind = Clean(e.Kind, 40)
	e.Action = Clean(e.Action, 40)
	e.Subject = Clean(e.Subject, maxSubject)
	e.By = Clean(e.By, maxBy)
	if e.By == "" {
		e.By = api.ByDaemon
	}
	e.ByClass = api.ByClassOf(e.By)
	e.Outcome = Clean(e.Outcome, 20)
	e.Detail = Clean(e.Detail, maxDetail)
	e.Operation = Clean(e.Operation, 40)
	if len(e.Machines) > 0 {
		ms := make([]string, 0, len(e.Machines))
		for _, m := range e.Machines {
			if m = Clean(m, maxMachine); m != "" {
				ms = append(ms, m)
			}
		}
		e.Machines = ms
		if len(ms) == 0 {
			e.Machines = nil
		}
	}

	l.mu.Lock()
	l.seq++
	e.ID = strconv.FormatUint(l.seq, 10)
	r := rec{seq: l.seq, e: e}
	l.ring = append(l.ring, r)
	if len(l.ring) > ringSize {
		l.ring = append(l.ring[:0:0], l.ring[len(l.ring)-ringSize:]...)
		l.complete = false
	}
	if l.o.Dir != "" {
		l.writeLocked(e)
	}
	l.mu.Unlock()
	// The slog line carries what a person at the daemon's own log would want; it has the same cleaned text.
	l.log.Info("change", "environment", e.Environment, "kind", e.Kind, "action", e.Action, "subject", e.Subject, "by", e.By, "outcome", e.Outcome, "detail", e.Detail)
	l.notify()
}

func (l *Log) writeLocked(e api.ChangeEntry) {
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	b = append(b, '\n')
	if l.f != nil && l.size > 0 && l.size+int64(len(b)) > l.o.FileSize {
		l.rotateLocked()
	}
	if l.f == nil {
		f, size, err := openActive(l.path(0))
		if err != nil {
			l.failLocked(err)
			return
		}
		l.f, l.size = f, size
	}
	n, err := l.f.Write(b)
	l.size += int64(n)
	if err != nil {
		l.failLocked(err)
		return
	}
	l.failed = false
}

func (l *Log) failLocked(err error) {
	if !l.failed {
		l.failed = true
		l.log.Error("the change log can't be written; entries are kept in memory until the daemon stops", "error", err)
	}
}

// rotateLocked renames changes.jsonl.N-1 to .N and so on, drops the oldest and starts a new active file.
func (l *Log) rotateLocked() {
	_ = l.f.Close()
	l.f = nil
	// What is dropped leaves the ring too: the log says what the files hold.
	if f, err := os.Open(l.path(l.o.Files - 1)); err == nil {
		if st, err := f.Stat(); err == nil && st.Size() > 0 {
			var newest uint64
			_ = eachReverse(f, st.Size(), func(line []byte) bool {
				if r, ok := parse(line); ok {
					newest = r.seq
					return false
				}
				return true
			})
			l.ring = slices.DeleteFunc(l.ring, func(r rec) bool { return r.seq <= newest })
			l.complete = false
		}
		_ = f.Close()
	}
	if l.o.Files > 1 {
		_ = os.Remove(l.path(l.o.Files - 1))
		for i := l.o.Files - 2; i >= 0; i-- {
			if err := os.Rename(l.path(i), l.path(i+1)); err != nil && !errors.Is(err, os.ErrNotExist) {
				l.failLocked(err)
			}
		}
	} else {
		_ = os.Remove(l.path(0))
	}
	l.size = 0
	// Anything older than the ring may be gone now; the ring itself is still the newest entries.
	f, size, err := openActive(l.path(0))
	if err != nil {
		l.failLocked(err)
		return
	}
	l.f, l.size = f, size
}

// Query says which entries to return.
type Query struct {
	Environment string
	// Machine keeps the entries whose Machines has this name (empty: every entry). A machine is named in an environment, so
	// the caller gives Environment with it.
	Machine string
	// Kinds: any of these (empty: every kind).
	Kinds []string
	// ByClass is person, vagrantfile, machine or daemon ("" every class).
	ByClass string
	// Since keeps the entries at or after it, Until those before it (zero: no bound).
	Since, Until time.Time
	// Cursor is the id of the last entry of the page before: the entries older than it are returned. "" starts at the newest.
	Cursor string
	// Limit is how many (0: 50; at most 500).
	Limit int
}

// ErrBadCursor is the error of a cursor that is not one of ours.
var ErrBadCursor = errors.New("not a cursor of the change log")

func (q Query) match(e *api.ChangeEntry) bool {
	if q.Environment != "" && e.Environment != q.Environment {
		return false
	}
	if q.Machine != "" && !slices.Contains(e.Machines, q.Machine) {
		return false
	}
	if len(q.Kinds) > 0 && !slices.Contains(q.Kinds, e.Kind) {
		return false
	}
	if q.ByClass != "" && e.ByClass != q.ByClass {
		return false
	}
	if !q.Since.IsZero() && e.Time.Before(q.Since) {
		return false
	}
	if !q.Until.IsZero() && !e.Time.Before(q.Until) {
		return false
	}
	return true
}

// List returns the entries that match, newest first, and the cursor of the next page ("" when there is none).
func (l *Log) List(q Query) (api.ChangeList, error) {
	out := api.ChangeList{Entries: []api.ChangeEntry{}}
	if l == nil {
		return out, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, maxDefault)
	var before uint64
	if q.Cursor != "" {
		n, err := strconv.ParseUint(q.Cursor, 10, 64)
		if err != nil || n == 0 {
			return out, ErrBadCursor
		}
		before = n
	}

	l.mu.Lock()
	ring := slices.Clone(l.ring)
	complete := l.complete
	var files []*os.File
	var sizes []int64
	if l.o.Dir != "" {
		// Opened under the lock: a rotation that follows moves the files, but these stay what they were.
		for i := 0; i < l.o.Files; i++ {
			f, err := os.Open(l.path(i))
			if err != nil {
				continue
			}
			st, err := f.Stat()
			if err != nil {
				_ = f.Close()
				continue
			}
			files = append(files, f)
			sizes = append(sizes, st.Size())
		}
	}
	l.mu.Unlock()
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()

	// want one more than the page, to know whether there is a next one.
	var lowest uint64 // the number of the oldest entry the ring holds
	take := func(r rec) bool {
		if before != 0 && r.seq >= before {
			return true
		}
		if !q.Since.IsZero() && r.e.Time.Before(q.Since) {
			return false // the entries are in the order of time: the rest is older
		}
		if !q.match(&r.e) {
			return true
		}
		if len(out.Entries) == limit {
			out.NextCursor = out.Entries[len(out.Entries)-1].ID
			return false
		}
		out.Entries = append(out.Entries, r.e)
		return true
	}
	for i := len(ring) - 1; i >= 0; i-- {
		lowest = ring[i].seq
		if !take(ring[i]) {
			return out, nil
		}
	}
	if complete || len(files) == 0 {
		return out, nil
	}
	// The ring did not have enough: go on in the files, from the entries older than the ring.
	done := false
	for i, f := range files {
		err := eachReverse(f, sizes[i], func(line []byte) bool {
			r, ok := parse(line)
			if !ok || (lowest != 0 && r.seq >= lowest) {
				return true
			}
			if !take(r) {
				done = true
				return false
			}
			return true
		})
		if err != nil {
			return out, err
		}
		if done {
			break
		}
	}
	return out, nil
}

func parse(line []byte) (rec, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return rec{}, false
	}
	var e api.ChangeEntry
	if json.Unmarshal(line, &e) != nil {
		return rec{}, false
	}
	n, err := strconv.ParseUint(e.ID, 10, 64)
	if err != nil || n == 0 {
		return rec{}, false
	}
	return rec{seq: n, e: e}, true
}

// eachReverse calls fn for each line of the first size bytes of f, the last first, until fn returns false.
func eachReverse(f *os.File, size int64, fn func(line []byte) bool) error {
	var carry []byte // the start of a line whose beginning is in an earlier chunk (the part read so far)
	skipping := false
	pos := size
	buf := make([]byte, readChunk)
	for pos > 0 {
		n := int64(len(buf))
		if pos < n {
			n = pos
		}
		pos -= n
		chunk := buf[:n]
		if _, err := f.ReadAt(chunk, pos); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for len(chunk) > 0 {
			i := bytes.LastIndexByte(chunk, '\n')
			if i < 0 {
				if !skipping {
					carry = append(append([]byte(nil), chunk...), carry...)
					if len(carry) > maxLine {
						carry, skipping = nil, true
					}
				}
				break
			}
			tail := chunk[i+1:]
			line := tail
			if len(carry) > 0 || skipping {
				if skipping {
					line = nil
				} else {
					line = append(append([]byte(nil), tail...), carry...)
				}
			}
			carry, skipping = nil, false
			if len(line) > 0 && !fn(line) {
				return nil
			}
			chunk = chunk[:i]
		}
	}
	if len(carry) > 0 && !skipping {
		if !fn(carry) {
			return nil
		}
	}
	return nil
}

// Describe is a one-line text of an entry, for the daemon's own messages and tests.
func Describe(e api.ChangeEntry) string {
	return fmt.Sprintf("%s %s/%s %s by %s: %s", e.Environment, e.Kind, e.Action, e.Subject, e.By, e.Outcome)
}
