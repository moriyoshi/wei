package certauth

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// The kinds of an entry of the issuance log.
const (
	KindInspection = "inspection"
	KindCA         = "ca"
	KindTrust      = "trust"
	KindInternal   = "internal"
	KindGrant      = "grant"
)

// The log's limits: it is a file in the plugin's volume, and it does not grow without end.
const (
	logFile    = "issued.jsonl"
	maxLogSize = 4 << 20
	keepLines  = 5000
	// MaxRead is the most entries one read returns.
	MaxRead = 1000
)

// Entry is a line of the issuance log. It never holds a key, a certificate or a request: what was issued, for whom, when, until when.
type Entry struct {
	At       time.Time `json:"at"`
	Kind     string    `json:"kind"`
	Name     string    `json:"name,omitempty"`
	Names    []string  `json:"names,omitempty"`
	Machine  string    `json:"machine,omitempty"`
	Serial   string    `json:"serial,omitempty"`
	NotAfter time.Time `json:"not_after,omitzero"`
	By       string    `json:"by,omitempty"`
	Detail   string    `json:"detail,omitempty"`
}

// Filter says which entries a read returns.
type Filter struct {
	Kind  string
	Name  string
	Since time.Time
	Limit int
}

// Log is the append-only issuance log. A leaf for a name is recorded once for each day, not for each time one is asked for: the proxy's cache
// asks again for a name twice a day, and the machine that causes it is the first of the day.
type Log struct {
	path string
	now  func() time.Time

	mu   sync.Mutex
	last map[string]string // name -> the UTC day its last leaf was recorded
	size int64
}

// OpenLog opens the log in dir (it need not exist yet) and learns which names were recorded today.
func OpenLog(dir string, now func() time.Time) (*Log, error) {
	if now == nil {
		now = time.Now
	}
	l := &Log{now: now, last: map[string]string{}}
	if dir == "" {
		return l, nil // nothing is kept
	}
	l.path = filepath.Join(dir, logFile)
	if fi, err := os.Stat(l.path); err == nil {
		l.size = fi.Size()
	}
	today := l.day()
	for _, e := range l.readAll() {
		if e.Kind == KindInspection && e.Name != "" && e.At.UTC().Format("2006-01-02") == today {
			l.last[e.Name] = today
		}
	}
	return l, nil
}

func (l *Log) day() string { return l.now().UTC().Format("2006-01-02") }

func (l *Log) readAll() []Entry {
	if l.path == "" {
		return nil
	}
	f, err := os.Open(l.path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Kind != "" {
			out = append(out, e)
		}
	}
	return out
}

func (l *Log) appendLocked(e Entry) error {
	if l.path == "" {
		return nil
	}
	if e.At.IsZero() {
		e.At = l.now()
	}
	e.At = e.At.UTC()
	if len(e.Detail) > 400 {
		e.Detail = e.Detail[:400]
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	l.size += int64(n)
	if l.size > maxLogSize {
		l.compactLocked()
	}
	return nil
}

// compactLocked keeps the newest lines.
func (l *Log) compactLocked() {
	all := l.readAll()
	if len(all) > keepLines {
		all = all[len(all)-keepLines:]
	}
	var buf bytes.Buffer
	for _, e := range all {
		b, _ := json.Marshal(e)
		buf.Write(b)
		buf.WriteByte('\n')
	}
	tmp := l.path + ".tmp"
	if os.WriteFile(tmp, buf.Bytes(), 0o600) == nil && os.Rename(tmp, l.path) == nil {
		l.size = int64(buf.Len())
	}
}

// Add records an entry.
func (l *Log) Add(e Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.appendLocked(e)
}

// AddLeaf records a leaf, once for the name each day (the first one is the one that says which machine).
func (l *Log) AddLeaf(e Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	today := l.day()
	if l.last[e.Name] == today {
		return nil
	}
	if err := l.appendLocked(e); err != nil {
		return err
	}
	if len(l.last) > 8192 {
		clear(l.last)
	}
	l.last[e.Name] = today
	return nil
}

// Read returns the entries that match, newest first.
func (l *Log) Read(f Filter) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f.Limit <= 0 || f.Limit > MaxRead {
		f.Limit = 100
	}
	all := l.readAll()
	out := []Entry{}
	for i := len(all) - 1; i >= 0 && len(out) < f.Limit; i-- {
		e := all[i]
		if f.Kind != "" && e.Kind != f.Kind || f.Name != "" && e.Name != f.Name && !slices.Contains(e.Names, f.Name) || !f.Since.IsZero() && e.At.Before(f.Since) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// MaxLogSize is the size above which the log is compacted.
const MaxLogSize = maxLogSize

// Status says how the log stands, for the plugin's health: its size on disk, and whether a file can be made next to it (the log is appended
// to, and compacted by replacing it, so the folder must be writable). A log that keeps nothing (no folder) is writable and empty.
func (l *Log) Status() (size int64, writable bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.path == "" {
		return 0, true, nil
	}
	if fi, e := os.Stat(l.path); e == nil {
		size = fi.Size()
	} else if !errors.Is(e, os.ErrNotExist) {
		return 0, false, e
	}
	f, e := os.CreateTemp(filepath.Dir(l.path), ".health-*")
	if e != nil {
		return size, false, e
	}
	f.Close()
	_ = os.Remove(f.Name())
	return size, true, nil
}
