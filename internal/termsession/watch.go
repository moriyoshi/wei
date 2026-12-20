package termsession

import (
	"context"
	"io"

	"github.com/moriyoshi/wei/api"
)

// watchChunk is the most output one Next call returns.
const watchChunk = 32 << 10

// A Watcher follows a session live, as the web UI does for a person. It
// never holds the session back: it reads from the session's buffer, and one
// that falls behind is told how many bytes it missed.
type Watcher struct {
	s       *Session
	pos     int64
	ctlSeen uint64
	closed  bool
	ended   bool // the end has been reported

	// Of a viewer of a shared session: the size it wants, and what it has
	// been told.
	cols, rows int
	viewSeen   uint64
	sizeSeen   uint64
}

// EventKind says what a Watcher event is.
type EventKind int

// The kinds of event.
const (
	// EventOutput carries bytes of output.
	EventOutput EventKind = iota
	// EventController says who types now.
	EventController
	// EventEnd says the session ended; nothing follows it.
	EventEnd
	// EventViewers says how many viewers a shared session has (Viewers).
	EventViewers
	// EventSize says that a shared session's size is not the one this viewer
	// wanted (Cols, Rows).
	EventSize
)

// Event is what Next returns.
type Event struct {
	Kind EventKind
	// Data is the output (EventOutput). Lost counts the bytes the watcher
	// missed just before it.
	Data []byte
	Lost int64
	// Controller is who types (EventController).
	Controller api.TerminalController
	// ExitCode is set at the end of a shell that exited; Reason otherwise.
	ExitCode *int
	Reason   string
	// Viewers is the number attached (EventViewers).
	Viewers int
	// Cols and Rows are the terminal's size (EventSize).
	Cols, Rows int
}

// Watch starts following the session. The returned snapshot repaints what
// the terminal shows now; the events that follow continue from it.
func (s *Session) Watch() (w *Watcher, snapshot []byte) { return s.watch(false) }

// watch is Watch; withHistory puts the lines that have scrolled off the top
// of the screen before the snapshot, so that a viewer that comes back can
// scroll up to them.
func (s *Session) watch(withHistory bool) (w *Watcher, snapshot []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w = &Watcher{s: s, pos: s.ring.end, ctlSeen: s.ctlVersion}
	s.watchers[w] = struct{}{}
	s.viewersChangedLocked()
	if s.shared {
		s.touch()
	}
	w.viewSeen, w.sizeSeen = s.viewerVer, s.sizeVer
	s.changed()
	if s.emu != nil {
		if withHistory {
			snapshot = s.emu.History()
		}
		snapshot = append(snapshot, s.emu.Snapshot()...)
	}
	return w, snapshot
}

// Controller says who types now.
func (w *Watcher) Controller() api.TerminalController {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	return w.s.controller
}

// Next waits for the next event.
func (w *Watcher) Next(ctx context.Context) (Event, error) {
	s := w.s
	for {
		s.mu.Lock()
		if w.closed || w.ended {
			s.mu.Unlock()
			return Event{}, io.EOF
		}
		if w.ctlSeen != s.ctlVersion {
			w.ctlSeen = s.ctlVersion
			c := s.controller
			s.mu.Unlock()
			return Event{Kind: EventController, Controller: c}, nil
		}
		if s.shared && s.state == api.TerminalRunning {
			if w.viewSeen != s.viewerVer {
				w.viewSeen = s.viewerVer
				n := len(s.watchers)
				s.mu.Unlock()
				return Event{Kind: EventViewers, Viewers: n}, nil
			}
			if w.sizeSeen != s.sizeVer {
				w.sizeSeen = s.sizeVer
				if w.cols != 0 && (w.cols != s.cols || w.rows != s.rows) {
					c, r := s.cols, s.rows
					s.mu.Unlock()
					return Event{Kind: EventSize, Cols: c, Rows: r}, nil
				}
			}
		}
		if w.pos < s.ring.end {
			data, lost := s.ring.read(w.pos, watchChunk)
			w.pos = max2(w.pos, s.ring.start()) + int64(len(data))
			s.mu.Unlock()
			return Event{Kind: EventOutput, Data: data, Lost: lost}, nil
		}
		if s.state != api.TerminalRunning {
			w.ended = true
			ev := Event{Kind: EventEnd, Reason: s.reason}
			if s.exitCode != nil {
				c := *s.exitCode
				ev.ExitCode = &c
			}
			s.mu.Unlock()
			return ev, nil
		}
		notify := s.notify
		s.mu.Unlock()
		select {
		case <-notify:
		case <-ctx.Done():
			return Event{}, ctx.Err()
		}
	}
}

// TakeOver gives the keyboard to this watcher: from now on the client's
// input is refused and the watcher's is accepted.
func (w *Watcher) TakeOver() error {
	s := w.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != api.TerminalRunning || w.closed {
		return ErrEnded
	}
	s.touch()
	s.controller, s.ctlWatcher = api.ControllerPerson, w
	s.ctlVersion++
	s.changed()
	return nil
}

// Release gives the keyboard back to the client. It does nothing if this
// watcher doesn't have it.
func (w *Watcher) Release() {
	s := w.s
	s.mu.Lock()
	defer s.mu.Unlock()
	w.releaseLocked()
}

func (w *Watcher) releaseLocked() {
	s := w.s
	if s.ctlWatcher == w && s.state == api.TerminalRunning {
		s.controller, s.ctlWatcher = api.ControllerClient, nil
		s.ctlVersion++
		s.changed()
	}
}

// Write types data as this watcher. It is refused unless the watcher has the
// keyboard.
func (w *Watcher) Write(ctx context.Context, data []byte) error {
	s := w.s
	s.mu.Lock()
	if s.state != api.TerminalRunning {
		s.mu.Unlock()
		return ErrEnded
	}
	if !s.shared && s.ctlWatcher != w {
		s.mu.Unlock()
		return ErrNotController
	}
	s.touch()
	// In a shared session the size is that of the viewer who typed last: it
	// is the one looking at the screen that its keys change.
	resize := s.shared && w.cols != 0 && (w.cols != s.cols || w.rows != s.rows)
	cols, rows := w.cols, w.rows
	s.mu.Unlock()
	if resize {
		s.resizeTo(cols, rows)
	}
	return s.sendInput(ctx, data)
}

// ErrNotController is returned for input from a watcher that doesn't have the
// keyboard.
var ErrNotController = errorString("this watcher does not have the keyboard: take over first")

type errorString string

func (e errorString) Error() string { return string(e) }

// Resize changes the terminal's size, if this watcher has the keyboard.
func (w *Watcher) Resize(cols, rows int) error {
	s := w.s
	s.mu.Lock()
	ok := s.ctlWatcher == w
	if s.shared {
		ok = !w.closed
		w.cols, w.rows = clamp(cols, MinCols, maxCols), clamp(rows, MinRows, maxRows)
	}
	s.mu.Unlock()
	if !ok {
		return ErrNotController
	}
	s.resizeTo(clamp(cols, MinCols, maxCols), clamp(rows, MinRows, maxRows))
	return nil
}

// Close stops watching, and gives the keyboard back if this watcher had it.
func (w *Watcher) Close() {
	s := w.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	w.releaseLocked()
	delete(s.watchers, w)
	if s.shared && len(s.watchers) == 0 && s.state == api.TerminalRunning {
		s.detachedSince = s.m.now()
	}
	s.viewersChangedLocked()
	s.changed()
}
