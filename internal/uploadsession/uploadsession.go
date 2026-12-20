// Package uploadsession takes a large file in pieces, so that a page that is
// reloaded, or a connection that breaks, loses at most one piece.
//
// A session declares the size of the file. Pieces are appended in order to a
// file in the state directory's temporary uploads folder while the SHA-256 is
// computed on the way; at the end the file is stored as POST /uploads stores
// one (see state.Store.AdoptUpload). Sessions are in memory: when the daemon
// starts, state.Open removes what the previous one left, and a session that
// nobody wrote to for 24 hours is removed by Expire.
//
// A piece is read whole before anything is written (at most api.UploadPieceMax
// bytes), so that a piece is in the file completely or not at all. Out-of-order
// pieces are refused with the offset to go on from, not buffered: the sender
// is one program that goes in order, and resending is cheap.
package uploadsession

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/state"
)

// Kind classifies an Error.
type Kind int

const (
	KindNotFound   Kind = iota + 1 // no such session (also for another caller's)
	KindInvalid                    // a request that can't work (400)
	KindTooLarge                   // a piece or file over the limit (413)
	KindOffset                     // not the next offset (409, with Received)
	KindDiffers                    // a piece sent again with other bytes (409)
	KindIncomplete                 // finish before all bytes arrived (409)
	KindLimit                      // too many sessions or bytes (429)
	KindNoSpace                    // the disk is too full (507)
)

// Error is a refusal; the REST layer maps Kind to a status.
type Error struct {
	Kind     Kind
	Message  string
	Received int64
}

func (e *Error) Error() string { return e.Message }

func refuse(k Kind, format string, args ...any) *Error {
	return &Error{Kind: k, Message: fmt.Sprintf(format, args...)}
}

// Options configures a Manager. Zero values mean the defaults.
type Options struct {
	Store *state.Store
	Now   func() time.Time
	// FreeSpace measures the disk; nil is the real one.
	FreeSpace box.FreeSpace
	// MaxSize is the most bytes one file may have (default 8 GiB).
	MaxSize int64
	// MaxSessions and MaxBytes bound what one caller may hold at once
	// (default 3 sessions and 32 GiB declared).
	MaxSessions int
	MaxBytes    int64
	// Margin is the free space that must stay beyond the file (default 1 GiB).
	Margin int64
	// Idle is how long a session lives without a piece (default 24 hours).
	Idle time.Duration
}

type session struct {
	id     string
	caller string
	name   string
	size   int64

	received atomic.Int64
	mu       sync.Mutex // orders pieces, finish and drop
	f        *os.File
	path     string
	h        hash.Hash
	last     time.Time
	done     bool
}

// Manager holds the sessions.
type Manager struct {
	o  Options
	mu sync.Mutex
	m  map[string]*session
}

// New returns a Manager.
func New(o Options) *Manager {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MaxSize <= 0 {
		o.MaxSize = 8 << 30
	}
	if o.MaxSessions <= 0 {
		o.MaxSessions = 3
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = 32 << 30
	}
	if o.Margin <= 0 {
		o.Margin = 1 << 30
	}
	if o.Idle <= 0 {
		o.Idle = state.UploadMaxAge
	}
	return &Manager{o: o, m: map[string]*session{}}
}

// info describes s; s.mu is held.
func (m *Manager) info(s *session) api.UploadSession {
	return api.UploadSession{ID: s.id, Size: s.size, Received: s.received.Load(), PieceMax: api.UploadPieceMax,
		Name: s.name, ExpiresAt: s.last.Add(m.o.Idle)}
}

// Create starts a session for a file of size bytes. caller says who is asking
// (limits and ownership are per caller).
func (m *Manager) Create(caller string, size int64, name string) (api.UploadSession, error) {
	if size < 1 {
		return api.UploadSession{}, refuse(KindInvalid, "the size must be at least 1")
	}
	if size > m.o.MaxSize {
		return api.UploadSession{}, refuse(KindTooLarge, "the file is too large: at most %d bytes", m.o.MaxSize)
	}
	m.Expire(m.o.Now())

	m.mu.Lock()
	defer m.mu.Unlock()
	var n int
	var declared, pending int64
	for _, s := range m.m {
		if s.caller == caller {
			n++
			declared += s.size
		}
		pending += s.size - s.received.Load()
	}
	if n >= m.o.MaxSessions {
		return api.UploadSession{}, refuse(KindLimit, "too many uploads in progress (%d); finish or delete one first", n)
	}
	if declared+size > m.o.MaxBytes {
		return api.UploadSession{}, refuse(KindLimit, "too many bytes in uploads in progress: at most %d GiB at once", m.o.MaxBytes>>30)
	}
	dir := m.o.Store.UploadTempDir()
	if err := box.CheckSpace(m.o.FreeSpace, dir, pending+size+m.o.Margin, "this upload"); err != nil {
		return api.UploadSession{}, refuse(KindNoSpace, "%s", err.Error())
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return api.UploadSession{}, err
	}
	id := hex.EncodeToString(raw[:])
	path := filepath.Join(dir, state.SessionPrefix+id)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return api.UploadSession{}, err
	}
	s := &session{id: id, caller: caller, name: name, size: size, f: f, path: path, h: sha256.New(), last: m.o.Now()}
	m.m[id] = s
	return m.info(s), nil
}

func (m *Manager) find(caller, id string) (*session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.m[id]
	if s == nil || s.caller != caller {
		return nil, refuse(KindNotFound, "no such upload session")
	}
	return s, nil
}

// Get returns a session.
func (m *Manager) Get(caller, id string) (api.UploadSession, error) {
	s, err := m.find(caller, id)
	if err != nil {
		return api.UploadSession{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return api.UploadSession{}, refuse(KindNotFound, "no such upload session")
	}
	return m.info(s), nil
}

// Piece takes one piece starting at offset from r. See the package comment
// and the API for what is accepted.
func (m *Manager) Piece(caller, id string, offset int64, r io.Reader) (api.UploadSession, error) {
	s, err := m.find(caller, id)
	if err != nil {
		return api.UploadSession{}, err
	}
	buf, err := io.ReadAll(io.LimitReader(r, api.UploadPieceMax+1))
	if err != nil {
		return api.UploadSession{}, err
	}
	if len(buf) > api.UploadPieceMax {
		return api.UploadSession{}, refuse(KindTooLarge, "a piece has at most %d bytes", api.UploadPieceMax)
	}
	if len(buf) == 0 {
		return api.UploadSession{}, refuse(KindInvalid, "a piece has at least one byte")
	}
	n := int64(len(buf))

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return api.UploadSession{}, refuse(KindNotFound, "no such upload session")
	}
	if offset < 0 {
		return api.UploadSession{}, refuse(KindInvalid, "the offset can't be negative")
	}
	got := s.received.Load()
	switch {
	case offset+n <= got:
		// Sent again: the same bytes are a no-op.
		have := make([]byte, n)
		if _, err := s.f.ReadAt(have, offset); err != nil {
			return api.UploadSession{}, err
		}
		if !bytes.Equal(have, buf) {
			return api.UploadSession{}, refuse(KindDiffers, "bytes %d to %d were received already, with other content", offset, offset+n)
		}
	case offset != got:
		e := refuse(KindOffset, "the next piece starts at byte %d, not %d", got, offset)
		e.Received = got
		return api.UploadSession{}, e
	case offset+n > s.size:
		return api.UploadSession{}, refuse(KindInvalid, "the piece runs past the declared size of %d bytes", s.size)
	default:
		if _, err := s.f.WriteAt(buf, offset); err != nil {
			_ = s.f.Truncate(got)
			if errors.Is(err, syscall.ENOSPC) {
				return api.UploadSession{}, refuse(KindNoSpace, "the disk is full")
			}
			return api.UploadSession{}, err
		}
		s.h.Write(buf)
		s.received.Add(n)
	}
	s.last = m.o.Now()
	return m.info(s), nil
}

// Delete gives a session up and removes what it received.
func (m *Manager) Delete(caller, id string) error {
	s, err := m.find(caller, id)
	if err != nil {
		return err
	}
	m.drop(s)
	return nil
}

func (m *Manager) drop(s *session) {
	m.mu.Lock()
	delete(m.m, s.id)
	m.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.done {
		s.done = true
		_ = s.f.Close()
		_ = os.Remove(s.path)
	}
}

// Finish ends a session whose bytes are all there and stores the file.
func (m *Manager) Finish(caller, id string) (api.UploadResult, error) {
	s, err := m.find(caller, id)
	if err != nil {
		return api.UploadResult{}, err
	}
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return api.UploadResult{}, refuse(KindNotFound, "no such upload session")
	}
	if got := s.received.Load(); got != s.size {
		e := refuse(KindIncomplete, "%d of %d bytes were received", got, s.size)
		e.Received = got
		s.mu.Unlock()
		return api.UploadResult{}, e
	}
	sum := hex.EncodeToString(s.h.Sum(nil))
	syncErr := s.f.Sync()
	closeErr := s.f.Close()
	s.done = true
	size, path := s.size, s.path
	s.mu.Unlock()
	m.mu.Lock()
	delete(m.m, id)
	m.mu.Unlock()
	if err := errors.Join(syncErr, closeErr); err != nil {
		_ = os.Remove(path)
		return api.UploadResult{}, err
	}
	if err := m.o.Store.AdoptUpload(path, sum, m.o.Now()); err != nil {
		return api.UploadResult{}, err
	}
	return api.UploadResult{ID: api.UploadID(sum), Size: size}, nil
}

// Expire removes the sessions that nobody wrote to for Idle, and returns how
// many.
func (m *Manager) Expire(now time.Time) int {
	m.mu.Lock()
	var old []*session
	for _, s := range m.m {
		if s.mu.TryLock() {
			if now.Sub(s.last) > m.o.Idle {
				old = append(old, s)
			}
			s.mu.Unlock()
		}
	}
	m.mu.Unlock()
	for _, s := range old {
		m.drop(s)
	}
	return len(old)
}

// Count returns the number of sessions, for tests and the log.
func (m *Manager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.m)
}
