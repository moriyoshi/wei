//go:build windows

package guest

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/vdagent"
)

// The SPICE agent of the console (internal/agent/vdagent) on Windows: the
// virtio serial port the vioserial driver makes of QEMU's "com.redhat.spice.0"
// is \\.\Global\com.redhat.spice.0. It is opened for overlapped I/O, because a
// read that waits on a handle opened otherwise holds up every write to it. The
// file `no-spice-agent` in the agent's state directory turns this off (for a
// machine where the SPICE guest tools are wanted instead); a port that someone
// else holds open is left to them.

const spicePortPath = `\\.\Global\com.redhat.spice.0`

func (s *Server) startSpiceAgent(ctx context.Context, wg *sync.WaitGroup) {
	if _, err := os.Stat(filepath.Join(s.opts.StateDir, "no-spice-agent")); err == nil {
		s.opts.Log.Printf("SPICE agent: switched off (the file no-spice-agent is there)")
		return
	}
	in := newInputManager(activeConsoleSession, startInputProc)
	b := &sessionBackend{d: s.desk, c: s.desk, p: in}
	ag := vdagent.New(vdagent.Options{Backend: b, Clipboard: true, Logf: s.opts.Log.Printf})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer in.Close()
		ag.Run(ctx, openSpicePort, 30*time.Second)
	}()
}

// overlappedPort is a handle opened with FILE_FLAG_OVERLAPPED, with reads and writes that can be cancelled by Close.
// One read and one write may be in flight at a time (the agent has one reader and one writer).
type overlappedPort struct {
	h      windows.Handle
	mu     sync.Mutex
	active int
	closed bool
	// What the system writes to when an operation ends, which may be after a goroutine's stack has moved: it is
	// kept in the port, which is on the heap, and never on a stack.
	rd, wr opState
}

type opState struct {
	ov windows.Overlapped
	n  uint32
	ev windows.Handle
}

func openSpicePort() (io.ReadWriteCloser, error) {
	name, err := windows.UTF16PtrFromString(spicePortPath)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, vdagent.ErrNoPort
		}
		return nil, err
	}
	p := &overlappedPort{h: h}
	for _, st := range []*opState{&p.rd, &p.wr} {
		if st.ev, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
			windows.CloseHandle(h)
			return nil, err
		}
	}
	return p, nil
}

func (p *overlappedPort) begin() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return os.ErrClosed
	}
	p.active++
	return nil
}

func (p *overlappedPort) end() {
	p.mu.Lock()
	p.active--
	if p.closed && p.active == 0 {
		p.release()
	}
	p.mu.Unlock()
}

func (p *overlappedPort) do(buf []byte, write bool) (int, error) {
	if err := p.begin(); err != nil {
		return 0, err
	}
	defer p.end()
	st := &p.rd
	if write {
		st = &p.wr
	}
	st.ov = windows.Overlapped{HEvent: st.ev}
	st.n = 0
	var err error
	if write {
		err = windows.WriteFile(p.h, buf, &st.n, &st.ov)
	} else {
		err = windows.ReadFile(p.h, buf, &st.n, &st.ov)
	}
	if err == windows.ERROR_IO_PENDING {
		err = windows.GetOverlappedResult(p.h, &st.ov, &st.n, true)
	}
	n := st.n
	if err != nil {
		if errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
			return int(n), os.ErrClosed
		}
		return int(n), err
	}
	if !write && n == 0 {
		return 0, io.EOF
	}
	return int(n), nil
}

func (p *overlappedPort) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	return p.do(b, false)
}

func (p *overlappedPort) Write(b []byte) (int, error) {
	total := 0
	for total < len(b) {
		n, err := p.do(b[total:], true)
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}

// Close cancels what is waiting and closes the handle when the last of it has ended.
func (p *overlappedPort) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	if p.active == 0 {
		p.release()
		return nil
	}
	_ = windows.CancelIoEx(p.h, nil) // the operations in flight end with ERROR_OPERATION_ABORTED, the last one closes the handle
	return nil
}

// release closes the handle and the events; no operation is in flight.
func (p *overlappedPort) release() {
	windows.CloseHandle(p.h)
	windows.CloseHandle(p.rd.ev)
	windows.CloseHandle(p.wr.ev)
}
