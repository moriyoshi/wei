package mux

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

type addr struct{}

func (addr) Network() string { return "mux" }
func (addr) String() string  { return "mux" }

// Stream is one byte stream of a session. It is a net.Conn.
//
// Flow control: a sender may send only as many bytes as the receiver granted
// (credit); the receiver grants more as its reader consumes. So a reader that
// stops reading stops only its own stream: the sender of that stream waits,
// and the session's reader never waits for a stream.
type Stream struct {
	s      *Session
	id     uint32
	target string
	cond   *sync.Cond // on s.mu

	// receive side
	rbuf       []byte
	recvCredit int // what the peer may still send
	consumed   int // read but not yet returned as credit
	finRecv    bool

	// send side
	sendCredit int
	slot       []byte // the one frame waiting for the writer
	finSent    bool

	closedLocal bool
	err         error // set when the stream or session ended abnormally
	done        chan struct{}

	rdl, wdl       time.Time
	rtimer, wtimer *time.Timer
}

func (s *Session) newStream(id uint32) *Stream {
	st := &Stream{s: s, id: id, recvCredit: s.cfg.Window, sendCredit: s.Peer.Window}
	st.cond = sync.NewCond(&s.mu)
	st.done = make(chan struct{})
	return st
}

// endLocked marks the stream as ended with err.
func (st *Stream) endLocked(err error) {
	if st.err == nil {
		st.err = err
		close(st.done)
	}
	st.rbuf = nil
	st.cond.Broadcast()
}

// Done is closed when the peer reset the stream or the session ended: what the
// reader of a stream would see as an error, for code that is not reading at
// the moment (a Close of this side does not close it).
func (st *Stream) Done() <-chan struct{} { return st.done }

// Target is the name the client opened the stream with.
func (st *Stream) Target() string { return st.target }

func (st *Stream) streamErr() error {
	if st.err == ErrClosed {
		return io.ErrClosedPipe
	}
	return st.err
}

// Read implements net.Conn. It returns io.EOF after the peer's fin.
func (st *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if len(st.rbuf) > 0 {
			n := copy(p, st.rbuf)
			st.rbuf = st.rbuf[n:]
			if len(st.rbuf) == 0 {
				st.rbuf = nil
			}
			st.consumed += n
			// Return credit in batches, so a small read doesn't cost a frame.
			if st.consumed >= s.cfg.Window/4 || (st.consumed > 0 && len(st.rbuf) == 0 && st.recvCredit < s.cfg.Window/2) {
				st.grantLocked()
			}
			return n, nil
		}
		if st.closedLocal {
			return 0, io.ErrClosedPipe
		}
		if st.err != nil {
			return 0, st.streamErr()
		}
		if st.finRecv {
			return 0, io.EOF
		}
		if !st.rdl.IsZero() && !time.Now().Before(st.rdl) {
			return 0, os.ErrDeadlineExceeded
		}
		st.cond.Wait()
	}
}

func (st *Stream) grantLocked() {
	if st.consumed == 0 || st.s.err != nil || st.err != nil || st.finRecv && st.closedLocal {
		return
	}
	var p [4]byte
	binary.LittleEndian.PutUint32(p[:], uint32(st.consumed))
	st.recvCredit += st.consumed
	st.consumed = 0
	st.s.ctrl = append(st.s.ctrl, appendFrame(nil, tCredit, st.id, p[:]))
	st.s.wake()
}

// Write implements net.Conn. It blocks while the peer has granted no credit,
// and returns once every byte is queued behind the frames of the other streams.
func (st *Stream) Write(p []byte) (int, error) {
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	written := 0
	for len(p) > 0 {
		for {
			if st.closedLocal || st.finSent {
				return written, io.ErrClosedPipe
			}
			if st.err != nil {
				return written, st.streamErr()
			}
			if !st.wdl.IsZero() && !time.Now().Before(st.wdl) {
				return written, os.ErrDeadlineExceeded
			}
			if st.sendCredit > 0 && st.slot == nil {
				break
			}
			st.cond.Wait()
		}
		n := min(len(p), st.sendCredit, s.Peer.MaxFrame)
		st.sendCredit -= n
		st.slot = append([]byte(nil), p[:n]...)
		s.dataQ = append(s.dataQ, st)
		s.wake()
		p = p[n:]
		written += n
	}
	return written, nil
}

// CloseWrite sends the fin: nothing more will be written; reading goes on.
func (st *Stream) CloseWrite() error {
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.finSent || st.closedLocal || st.err != nil {
		return nil
	}
	// The fin must come after the data still waiting for the writer: wait
	// until the slot is empty, then queue it in the control lane (the data
	// frame was already taken by then).
	for st.slot != nil && st.err == nil && !st.closedLocal {
		st.cond.Wait()
	}
	if st.err != nil || st.closedLocal {
		return nil
	}
	st.finSent = true
	// A data frame taken by the writer is written before this control frame
	// only if it was taken earlier: the writer takes one item at a time, in
	// order, and the slot is emptied when it takes it, so the data frame is
	// already in the writer's hands.
	s.ctrl = append(s.ctrl, appendFrame(nil, tFin, st.id, nil))
	s.wake()
	s.maybeRemove(st)
	return nil
}

// Close ends the stream. Data not yet read is dropped; the peer is told with
// a fin if it had finished too, or a reset.
func (st *Stream) Close() error {
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.closedLocal {
		return nil
	}
	st.closedLocal = true
	st.rbuf = nil
	if st.timersLocked() {
		st.cond.Broadcast()
	}
	if s.err != nil || st.err != nil {
		s.removeLocked(st)
		st.cond.Broadcast()
		return nil
	}
	// Data we queued must still be delivered ahead of the close.
	for st.slot != nil && s.err == nil && st.err == nil {
		st.cond.Wait()
	}
	if s.err != nil {
		return nil
	}
	if st.finSent && st.finRecv {
		s.removeLocked(st)
	} else if st.finSent {
		// The peer may still be sending: tell it to stop.
		s.ctrl = append(s.ctrl, appendFrame(nil, tReset, st.id, []byte("closed")))
		s.removeLocked(st)
	} else {
		s.ctrl = append(s.ctrl, appendFrame(nil, tReset, st.id, []byte("closed")))
		s.removeLocked(st)
	}
	s.wake()
	st.cond.Broadcast()
	return nil
}

func (st *Stream) timersLocked() bool {
	if st.rtimer != nil {
		st.rtimer.Stop()
	}
	if st.wtimer != nil {
		st.wtimer.Stop()
	}
	return true
}

func (st *Stream) LocalAddr() net.Addr  { return addr{} }
func (st *Stream) RemoteAddr() net.Addr { return addr{} }

func (st *Stream) SetDeadline(t time.Time) error {
	_ = st.SetReadDeadline(t)
	return st.SetWriteDeadline(t)
}

func (st *Stream) SetReadDeadline(t time.Time) error {
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	st.rdl = t
	if st.rtimer != nil {
		st.rtimer.Stop()
		st.rtimer = nil
	}
	if !t.IsZero() {
		d := time.Until(t)
		if d <= 0 {
			st.cond.Broadcast()
		} else {
			st.rtimer = time.AfterFunc(d, func() { s.mu.Lock(); st.cond.Broadcast(); s.mu.Unlock() })
		}
	}
	return nil
}

func (st *Stream) SetWriteDeadline(t time.Time) error {
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	st.wdl = t
	if st.wtimer != nil {
		st.wtimer.Stop()
		st.wtimer = nil
	}
	if !t.IsZero() {
		d := time.Until(t)
		if d <= 0 {
			st.cond.Broadcast()
		} else {
			st.wtimer = time.AfterFunc(d, func() { s.mu.Lock(); st.cond.Broadcast(); s.mu.Unlock() })
		}
	}
	return nil
}

// Bridge copies both ways between a stream and a conn until both ends are
// done, passing the end of each direction on as a half-close where the conn
// can. It closes both at the end.
func Bridge(st *Stream, c net.Conn) {
	type closeWriter interface{ CloseWrite() error }
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // stream -> conn
		defer wg.Done()
		_, err := io.Copy(c, st)
		if err != nil {
			_ = c.Close() // the stream broke: nothing more will come, wake the other copy
		} else if cw, ok := c.(closeWriter); ok {
			_ = cw.CloseWrite()
		} else {
			_ = c.Close()
		}
	}()
	go func() { // conn -> stream
		defer wg.Done()
		if _, err := io.Copy(st, c); err != nil {
			_ = st.Close()
			return
		}
		_ = st.CloseWrite()
	}()
	wg.Wait()
	_ = st.Close()
	_ = c.Close()
}

var _ = fmt.Sprintf
