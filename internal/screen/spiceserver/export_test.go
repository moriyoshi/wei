package spiceserver

import "github.com/moriyoshi/wei/internal/screen/compositor"

// TestGuestClipboardEvent behaves as if a guest program had taken the clipboard.
func (s *Server) TestGuestClipboardEvent(ev compositor.ClipboardEvent) {
	if m := s.curMain(); m != nil {
		m.clipboardEvent(ev)
	}
}

// TestCursorRect behaves as if the focused text field had moved.
func (s *Server) TestCursorRect(st compositor.TextInputState) {
	s.tiMu.Lock()
	s.tiState = st
	s.tiMu.Unlock()
	if m := s.curMain(); m != nil {
		m.sendCursorRect(st)
	}
}

// TestAgentMessage hands a message from the viewer's agent to the newest main channel.
func (s *Server) TestAgentMessage(typ uint32, data []byte) error {
	if m := s.curMain(); m != nil {
		return m.agentMessage(typ, data)
	}
	return nil
}

// TestTextInputChanged is what the compositor calls when a text field changes.
func (s *Server) TestTextInputChanged(st compositor.TextInputState) { s.textInputChanged(st) }

// TestSetLossyClock makes the lossy picture read now (nanoseconds, from 1 on) instead of the wall clock: what the
// classifier calls "still for a second" and the refinement's 250 ms delay and byte budget are then the test's time, not
// the machine's. It is set before the viewer connects. The refinement waits on a real timer of at most that delay, so a
// test that moves the clock on gets its refinement within a few hundred real milliseconds.
func (s *Server) TestSetLossyClock(now func() int64) { s.lossyClock = now }
