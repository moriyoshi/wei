package memstore

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// Memory is a Store in memory, for tests of everything that uses a Store. It is
// not for a product: nothing survives the process. It has the retention of the
// interface (age, bytes, and a share for each machine), so that what depends on
// it is testable.
type Memory struct {
	o logstore.Options

	mu     sync.Mutex
	closed bool
	next   uint64
	total  int64
	m      map[logstore.Key]*mem
	tels   map[logstore.Key]*memTel // traces and metrics (memtelemetry.go)
	// ErrNext, when set, is returned by the next Append (tests of a failing
	// store). It is cleared by use.
	errNext error
	// scanBudget, when above 0, is how many records one Query looks at before it hands back what it
	// has (maybe fewer than asked for, maybe none) with a Next: the way the store program of the
	// packages behaves when a search runs out of its time. For tests of what reads the pages.
	scanBudget int
}

// SetScanBudget makes Query stop after looking at n records (0: no limit), as a search that ran out of time.
func (s *Memory) SetScanBudget(n int) {
	s.mu.Lock()
	s.scanBudget = n
	s.mu.Unlock()
}

type mem struct {
	recs  []stored // in ID order
	bytes int64
	cp    *logstore.Checkpoint
}

type stored struct {
	r    api.LogRecord
	seq  uint64
	size int64
}

// New makes a store with the retention of o.
func New(o logstore.Options) *Memory {
	return &Memory{o: o.WithDefaults(), m: map[logstore.Key]*mem{}}
}

// FailNext makes the next Append return err.
func (s *Memory) FailNext(err error) {
	s.mu.Lock()
	s.errNext = err
	s.mu.Unlock()
}

func idOf(n uint64) string { return fmt.Sprintf("%016x", n) }

func seqOf(id string) (uint64, bool) {
	if len(id) != 16 {
		return 0, false
	}
	b, err := hex.DecodeString(id)
	if err != nil {
		return 0, false
	}
	var n uint64
	for _, c := range b {
		n = n<<8 | uint64(c)
	}
	return n, true
}

func (s *Memory) Append(ctx context.Context, k logstore.Key, recs []api.LogRecord, cp *logstore.Checkpoint) ([]api.LogRecord, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, 0, logstore.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if s.errNext != nil {
		err := s.errNext
		s.errNext = nil
		return nil, 0, err
	}
	m := s.m[k]
	if m == nil {
		m = &mem{}
		s.m[k] = m
	}
	kept := make([]api.LogRecord, 0, len(recs))
	notKept := 0
	for _, r := range recs {
		size := logstore.Size(r)
		if size > s.o.MaxBytes/2 {
			notKept++
			continue
		}
		s.next++
		r.ID = idOf(s.next)
		m.recs = append(m.recs, stored{r: r, seq: s.next, size: size})
		m.bytes += size
		s.total += size
		kept = append(kept, r)
	}
	if cp != nil {
		c := *cp
		m.cp = &c
	}
	s.enforceLocked(k)
	return kept, notKept, nil
}

// enforceLocked applies the retention: age first, then bytes, taking from the
// machine that holds the most (its oldest records) until the total fits, so that
// a noisy machine pays before a quiet one. A machine under its fair share
// (the limit over the number of machines) keeps what it has as long as
// another is over.
func (s *Memory) enforceLocked(k logstore.Key) {
	cut := s.o.Now().Add(-s.o.Retention)
	for _, m := range s.m {
		i := 0
		for i < len(m.recs) && m.recs[i].r.ReceivedAt.Before(cut) {
			m.bytes -= m.recs[i].size
			s.total -= m.recs[i].size
			i++
		}
		m.recs = m.recs[i:]
	}
	for s.total > s.o.MaxBytes {
		var big *mem
		var bigKey logstore.Key
		for key, m := range s.m {
			if len(m.recs) == 0 {
				continue
			}
			if big == nil || m.bytes > big.bytes || m.bytes == big.bytes && (key.Env+"/"+key.Machine) < (bigKey.Env+"/"+bigKey.Machine) {
				big, bigKey = m, key
			}
		}
		if big == nil {
			return
		}
		big.bytes -= big.recs[0].size
		s.total -= big.recs[0].size
		big.recs = big.recs[1:]
	}
}

func (s *Memory) Checkpoint(ctx context.Context, k logstore.Key) (logstore.Checkpoint, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return logstore.Checkpoint{}, false, logstore.ErrClosed
	}
	if m := s.m[k]; m != nil && m.cp != nil {
		return *m.cp, true, nil
	}
	return logstore.Checkpoint{}, false, nil
}

// pageToken ties a page to the position it continues from.
func pageToken(seq uint64) string { return "p" + strconv.FormatUint(seq, 36) }

func parsePage(t string) (uint64, bool) {
	if len(t) < 2 || t[0] != 'p' {
		return 0, false
	}
	n, err := strconv.ParseUint(t[1:], 36, 64)
	return n, err == nil
}

func (s *Memory) Query(ctx context.Context, k logstore.Key, q logstore.Query) (logstore.Page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return logstore.Page{}, logstore.ErrClosed
	}
	limit := q.Limit
	if limit <= 0 {
		limit = api.LogDefaultPageSize
	}
	limit = min(limit, api.LogMaxPageSize)
	m := s.m[k]
	if m == nil {
		return logstore.Page{}, nil
	}
	var after uint64
	if q.After != "" {
		n, ok := seqOf(q.After)
		if !ok {
			return logstore.Page{}, fmt.Errorf("%w: after", logstore.ErrBadPage)
		}
		after = n
	}
	var from uint64 // the position of a page, exclusive
	havePage := false
	if q.Page != "" {
		n, ok := parsePage(q.Page)
		if !ok {
			return logstore.Page{}, logstore.ErrBadPage
		}
		from, havePage = n, true
	}
	recs := m.recs
	var out []api.LogRecord
	var last uint64
	var lastAt time.Time
	more := false
	looked := 0
	var cand uint64
	var candAt time.Time
	// look counts a record seen, and says to stop when the budget is used: the search goes on from this one.
	look := func(st stored) bool {
		if s.scanBudget > 0 && looked == s.scanBudget {
			more = true
			return false
		}
		looked++
		cand, candAt = st.seq, st.r.ReceivedAt
		return true
	}
	// done says the record just looked at is part of what this answer covers.
	done := func() { last, lastAt = cand, candAt }
	take := func(st stored) bool {
		if len(out) == limit {
			more = true
			return false
		}
		out = append(out, st.r)
		return true
	}
	if q.Desc {
		for i := len(recs) - 1; i >= 0; i-- {
			st := recs[i]
			if havePage && st.seq >= from || st.seq <= after {
				continue
			}
			if len(out) < limit && !look(st) {
				break
			}
			if !q.Filter.Matches(st.r) {
				done()
				continue
			}
			if !take(st) {
				break
			}
			done()
		}
	} else {
		i := sort.Search(len(recs), func(i int) bool { return recs[i].seq > after })
		for ; i < len(recs); i++ {
			st := recs[i]
			if havePage && st.seq <= from {
				continue
			}
			if len(out) < limit && !look(st) {
				break
			}
			if !q.Filter.Matches(st.r) {
				done()
				continue
			}
			if !take(st) {
				break
			}
			done()
		}
	}
	p := logstore.Page{Records: out}
	if more {
		p.Next = pageToken(last)
		p.SearchedTo = lastAt
	}
	return p, nil
}

func (s *Memory) DeleteMachine(ctx context.Context, k logstore.Key) (logstore.Deleted, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return logstore.Deleted{}, logstore.ErrClosed
	}
	delete(s.tels, k)
	m := s.m[k]
	if m == nil {
		return logstore.Deleted{}, nil
	}
	d := logstore.Deleted{Records: int64(len(m.recs)), Bytes: m.bytes}
	s.total -= m.bytes
	delete(s.m, k)
	return d, nil
}

func (s *Memory) MachineUsage(ctx context.Context, k logstore.Key) (logstore.MachineUsage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return logstore.MachineUsage{}, logstore.ErrClosed
	}
	m := s.m[k]
	if m == nil || len(m.recs) == 0 {
		return logstore.MachineUsage{}, nil
	}
	return logstore.MachineUsage{Records: int64(len(m.recs)), Bytes: m.bytes, Oldest: m.recs[0].r.ReceivedAt, Newest: m.recs[len(m.recs)-1].r.ReceivedAt}, nil
}

func (s *Memory) Usage(ctx context.Context) (api.LogStoreUsage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return api.LogStoreUsage{}, logstore.ErrClosed
	}
	u := api.LogStoreUsage{Bytes: s.total, LimitBytes: s.o.MaxBytes, RetentionHours: int(s.o.Retention / time.Hour)}
	var oldest time.Time
	for _, m := range s.m {
		u.Records += int64(len(m.recs))
		if len(m.recs) > 0 && (oldest.IsZero() || m.recs[0].r.ReceivedAt.Before(oldest)) {
			oldest = m.recs[0].r.ReceivedAt
		}
	}
	if !oldest.IsZero() {
		u.Oldest = &oldest
	}
	return u, nil
}

func (s *Memory) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

var _ logstore.Store = (*Memory)(nil)

func init() {
	logstore.Register("memory", func(o logstore.OpenOptions) (logstore.Store, error) {
		m := New(logstore.Options{Retention: time.Duration(o.RetentionHours) * time.Hour, MaxBytes: int64(o.MaxMiB) << 20})
		m.SetScanBudget(o.ScanBudget)
		return m, nil
	})
}
