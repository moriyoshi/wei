package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"

	"github.com/moriyoshi/wei/api"
)

// MaxRecordSize bounds one event-log record, so a damaged file can't make a
// reader allocate without limit.
const MaxRecordSize = 1 << 20

// OpRecord is an operation's metadata file. Params is whatever the engine
// needs to resume the operation after a restart.
type OpRecord struct {
	Operation api.Operation   `json:"operation"`
	Params    json.RawMessage `json:"params,omitempty"`
	// CancelRequested is set as soon as someone cancels a running operation,
	// so a daemon that stops before the operation has wound down doesn't
	// resume work the user asked to stop.
	CancelRequested bool `json:"cancel_requested,omitempty"`
	// Committed is set by the operation itself (Op.Commit) when it has passed
	// the point after which its work is carried through instead of undone.
	// Nothing else sets it: the engine reads it back after a restart to tell
	// "finish what was begun" from "take back what was begun".
	Committed bool `json:"committed,omitempty"`
}

func (s *Store) opPath(id, ext string) (string, error) {
	if _, err := uuid.Parse(id); err != nil || len(id) != 36 {
		return "", ErrNotFound
	}
	return filepath.Join(s.root, "operations", id+ext), nil
}

// SaveOperation writes an operation's metadata atomically.
func (s *Store) SaveOperation(rec OpRecord) error {
	p, err := s.opPath(rec.Operation.ID, ".json")
	if err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeFileAtomic(p, data)
}

// LoadOperations returns every stored operation, oldest first. Damaged
// records are skipped and reported in the error.
func (s *Store) LoadOperations() ([]OpRecord, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "operations"))
	if err != nil {
		return nil, err
	}
	var out []OpRecord
	var errs []error
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p, err := s.opPath(id, ".json")
		if err != nil {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var rec OpRecord
		if err := json.Unmarshal(data, &rec); err != nil || rec.Operation.ID != id {
			errs = append(errs, fmt.Errorf("state: corrupt operation record %s", e.Name()))
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Operation.CreatedAt.Before(out[j].Operation.CreatedAt) })
	return out, errors.Join(errs...)
}

// DeleteOperation removes an operation's metadata and event log.
func (s *Store) DeleteOperation(id string) error {
	meta, err := s.opPath(id, ".json")
	if err != nil {
		return ErrNotFound
	}
	events, _ := s.opPath(id, ".events")
	err1 := os.Remove(events)
	err2 := os.Remove(meta)
	for _, e := range []error{err1, err2} {
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	return nil
}

// EventLog is an append-only file of newline-terminated records.
//
// Readers may follow it while it is written. Appends are single write calls,
// and Size only grows after a record is completely written, so a reader that
// stops at Size never sees half a record. Anything past the last newline at
// open time (a crash mid-write) is cut off.
type EventLog struct {
	path string
	size atomic.Int64

	mu sync.Mutex
	f  *os.File // nil for read-only logs
}

// OpenEventLog opens an operation's log for appending, creating it.
func (s *Store) OpenEventLog(id string) (*EventLog, error) {
	p, err := s.opPath(id, ".events")
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	size, err := committedSize(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	if st, err := f.Stat(); err == nil && st.Size() != size {
		if err := f.Truncate(size); err != nil {
			f.Close()
			return nil, err
		}
	}
	l := &EventLog{path: p, f: f}
	l.size.Store(size)
	return l, nil
}

// OpenEventLogReadOnly opens a log that nothing is appending to.
func (s *Store) OpenEventLogReadOnly(id string) (*EventLog, error) {
	p, err := s.opPath(id, ".events")
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size, err := committedSize(f)
	if err != nil {
		return nil, err
	}
	l := &EventLog{path: p}
	l.size.Store(size)
	return l, nil
}

// committedSize returns the offset just past the last newline.
func committedSize(f *os.File) (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	end := st.Size()
	buf := make([]byte, 64<<10)
	for pos := end; pos > 0; {
		n := int64(len(buf))
		if pos < n {
			n = pos
		}
		pos -= n
		if _, err := f.ReadAt(buf[:n], pos); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return pos + int64(i) + 1, nil
		}
	}
	return 0, nil
}

// Append writes one record. It must not contain a newline (JSON never does).
func (l *EventLog) Append(record []byte) error {
	if bytes.IndexByte(record, '\n') >= 0 {
		return errors.New("state: record contains a newline")
	}
	if len(record) >= MaxRecordSize {
		return errors.New("state: record too large")
	}
	line := make([]byte, 0, len(record)+1)
	line = append(append(line, record...), '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return errors.New("state: log is read-only or closed")
	}
	n, err := l.f.Write(line)
	if err != nil {
		// A short write leaves a partial tail. Cut it so later records stay
		// parseable; Size was never advanced, so readers didn't see it.
		if n > 0 {
			_ = l.f.Truncate(l.size.Load())
		}
		return err
	}
	l.size.Add(int64(n))
	return nil
}

// Size is the number of bytes in complete records.
func (l *EventLog) Size() int64 { return l.size.Load() }

// Sync flushes the log to disk.
func (l *EventLog) Sync() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	return l.f.Sync()
}

// Close syncs and closes the writer. Readers keep working.
func (l *EventLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Sync()
	if cerr := l.f.Close(); err == nil {
		err = cerr
	}
	l.f = nil
	return err
}

// LastRecord returns the final record, or nil for an empty log.
func (l *EventLog) LastRecord() ([]byte, error) {
	size := l.Size()
	if size == 0 {
		return nil, nil
	}
	f, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Read backwards until the newline that precedes the last record.
	var tail []byte
	chunk := make([]byte, 16<<10)
	for pos := size - 1; pos > 0; { // size-1 is the final newline
		n := int64(len(chunk))
		if pos < n {
			n = pos
		}
		pos -= n
		if _, err := f.ReadAt(chunk[:n], pos); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if i := bytes.LastIndexByte(chunk[:n], '\n'); i >= 0 {
			tail = append(append([]byte{}, chunk[i+1:n]...), tail...)
			return tail, nil
		}
		tail = append(append([]byte{}, chunk[:n]...), tail...)
		if len(tail) > MaxRecordSize {
			return nil, errors.New("state: record too large")
		}
	}
	return tail, nil
}

// LogReader reads records from an EventLog independently of other readers.
type LogReader struct {
	l   *EventLog
	f   *os.File
	pos int64  // bytes of the file read into buf so far
	buf []byte // read but not yet returned
}

// NewReader returns a reader positioned at the start of the log. Close it.
func (l *EventLog) NewReader() (*LogReader, error) {
	f, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	return &LogReader{l: l, f: f}, nil
}

// Next returns the next complete record, or io.EOF when the reader has caught
// up with what was written so far. EOF isn't final for a log still being
// written: call Next again after more has been appended.
func (r *LogReader) Next() ([]byte, error) {
	for {
		if i := bytes.IndexByte(r.buf, '\n'); i >= 0 {
			rec := r.buf[:i:i]
			r.buf = r.buf[i+1:]
			return rec, nil
		}
		size := r.l.Size()
		if r.pos >= size {
			return nil, io.EOF
		}
		if len(r.buf) >= MaxRecordSize {
			return nil, errors.New("state: record too large")
		}
		chunk := make([]byte, min(size-r.pos, 64<<10))
		got, err := r.f.ReadAt(chunk, r.pos)
		if got == 0 && err != nil {
			return nil, err
		}
		r.pos += int64(got)
		r.buf = append(r.buf, chunk[:got]...)
	}
}

// Close releases the file handle.
func (r *LogReader) Close() error { return r.f.Close() }

// PruneOperations keeps the newest `keep` finished operations and deletes the rest,
// returning the deleted IDs. Running operations are never deleted.
func (s *Store) PruneOperations(keep int) ([]string, error) {
	recs, err := s.LoadOperations()
	var finished []OpRecord
	for _, r := range recs {
		if r.Operation.Status != api.OpRunning {
			finished = append(finished, r)
		}
	}
	var removed []string
	if len(finished) > keep {
		for _, r := range finished[:len(finished)-keep] {
			if derr := s.DeleteOperation(r.Operation.ID); derr == nil {
				removed = append(removed, r.Operation.ID)
			} else {
				err = errors.Join(err, derr)
			}
		}
	}
	return removed, err
}
