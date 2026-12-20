package incustest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/obi"
)

// OBI of a fake machine (.agents/docs/design/obi.md, internal/agent/api/obi.go). The fake agent does what the real one does with the
// protocol: it checks the request, answers "unsupported" for a machine that can't run OBI (a Windows machine always can't), keeps the program
// by its SHA-256 as the real one does (so a second stream asks for no bytes), reads exactly the size, refuses bytes that are not of the SHA-256
// the host stated, and lets one stream run at a time. What a test chooses is in OBIScript.

// OBIScript is what the fake agent of one instance does when the host opens OBI. The zero value is a machine that can run OBI: the first stream
// asks for the program ("need"), says "ready" and then "starting" and "running".
type OBIScript struct {
	// Unsupported, when set, is the reason the machine can't run OBI: the agent answers "unsupported" and ends the stream.
	Unsupported string
	// Fail, when set, makes the agent answer "failing" with this reason after it has the program (a full disk, a checksum, a start that fails).
	Fail string
	// Forget makes the agent keep no program between streams: each stream asks for the bytes.
	Forget bool
	// States are what the agent says after "ready", in this order; nil means "starting" then "running".
	States []agentapi.OBIState
}

type fakeOBI struct {
	w    *World
	name string
	ch   chan agentapi.OBIState
	done chan struct{}
	once sync.Once
}

func (s *fakeOBI) Next() (agentapi.OBIState, error) {
	select {
	case st := <-s.ch:
		return st, nil
	case <-s.done:
		// whatever was said before the end is read first
		select {
		case st := <-s.ch:
			return st, nil
		default:
		}
		return agentapi.OBIState{}, io.EOF
	}
}

func (s *fakeOBI) Close() error {
	s.finish()
	return nil
}

func (s *fakeOBI) finish() { s.once.Do(func() { close(s.done) }) }

func (s *fakeOBI) isDone() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// OpenOBI implements incus.OBIAgent.
func (a *agentConn) OpenOBI(ctx context.Context, open agentapi.OBIOpen, program func() (io.ReadCloser, error)) (host.OBIStream, error) {
	if _, err := a.guest(); err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	old := a.w.oldOBI
	script := a.w.obiScripts[a.name]
	held := a.w.obiHeld[a.name]
	running := false
	for _, s := range a.w.obiStreams {
		if s.name == a.name && !s.isDone() {
			running = true
		}
	}
	if a.w.obiOpens == nil {
		a.w.obiOpens = map[string][]agentapi.OBIOpen{}
	}
	a.w.obiOpens[a.name] = append(a.w.obiOpens[a.name], open)
	a.w.mu.Unlock()
	if old {
		return nil, fmt.Errorf("%w: the agent in the machine is older than this", host.ErrOBIUnsupported)
	}
	open.V = agentapi.OBIProto
	switch {
	case open.Version == "" || len(open.Version) > 32:
		return nil, &host.OBIFailedError{Reason: "version: not a short plain string"}
	case !obi.ValidSHA256(open.SHA256):
		return nil, &host.OBIFailedError{Reason: "sha256: not 64 hexadecimal digits"}
	case open.Size < obi.MinSize || open.Size > obi.MaxSize:
		return nil, &host.OBIFailedError{Reason: fmt.Sprintf("size: %d is outside %d..%d", open.Size, obi.MinSize, obi.MaxSize)}
	case open.Arch != "amd64" && open.Arch != "arm64":
		return nil, &host.OBIFailedError{Reason: "arch: " + host.OBIReason(open.Arch) + " is not amd64 or arm64"}
	}
	if a.isWindows() {
		return nil, &host.OBIUnsupportedError{Reason: obi.Check(obi.Probe{OS: "windows"}, open.Arch)}
	}
	if script.Unsupported != "" {
		return nil, &host.OBIUnsupportedError{Reason: host.OBIReason(script.Unsupported)}
	}
	if running {
		return nil, &host.OBIFailedError{Reason: "OBI is already running in this machine"}
	}
	if held != open.SHA256 {
		h := sha256.New()
		cw := &countWriter{w: h}
		err := host.CopyOBIProgram(cw, open.Size, program)
		a.w.mu.Lock()
		if a.w.obiBytes == nil {
			a.w.obiBytes = map[string]int64{}
		}
		a.w.obiBytes[a.name] += cw.n
		a.w.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if hex.EncodeToString(h.Sum(nil)) != open.SHA256 {
			return nil, &host.OBIFailedError{Reason: "the program does not match the checksum the daemon stated"}
		}
		if !script.Forget {
			a.w.mu.Lock()
			if a.w.obiHeld == nil {
				a.w.obiHeld = map[string]string{}
			}
			a.w.obiHeld[a.name] = open.SHA256
			a.w.mu.Unlock()
		}
	}
	if script.Fail != "" {
		return nil, &host.OBIFailedError{Reason: host.OBIReason(script.Fail)}
	}
	states := script.States
	if states == nil {
		states = []agentapi.OBIState{{State: agentapi.OBIStarting}, {State: agentapi.OBIRunning}}
	}
	s := &fakeOBI{w: a.w, name: a.name, ch: make(chan agentapi.OBIState, 64+len(states)), done: make(chan struct{})}
	for _, st := range states {
		st.Reason = host.OBIReason(st.Reason)
		s.ch <- st
	}
	a.w.mu.Lock()
	a.w.obiStreams = append(a.w.obiStreams, s)
	a.w.mu.Unlock()
	return s, nil
}

// SetOBI chooses what the fake agent of an instance does when OBI is opened.
func (w *World) SetOBI(instance string, s OBIScript) {
	w.mu.Lock()
	if w.obiScripts == nil {
		w.obiScripts = map[string]OBIScript{}
	}
	w.obiScripts[instance] = s
	w.mu.Unlock()
}

// OldOBI makes the agents the ones before OBI: they don't say CapOBI.
func (w *World) OldOBI(v bool) { w.mu.Lock(); w.oldOBI = v; w.mu.Unlock() }

// OBIRunning says whether OBI runs in the instance: whether a stream is open.
func (w *World) OBIRunning(instance string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.obiStreams {
		if s.name == instance && !s.isDone() {
			return true
		}
	}
	return false
}

// OBIOpens are the requests the agent of the instance got, in order (also those it refused).
func (w *World) OBIOpens(instance string) []agentapi.OBIOpen {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]agentapi.OBIOpen(nil), w.obiOpens[instance]...)
}

// OBIBytesReceived is how many bytes of the program the agent of the instance has been given, in all.
func (w *World) OBIBytesReceived(instance string) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.obiBytes[instance]
}

// OBIForget empties the program the agent keeps (a machine that was reinstalled): the next stream asks for the bytes.
func (w *World) OBIForget(instance string) {
	w.mu.Lock()
	delete(w.obiHeld, instance)
	w.mu.Unlock()
}

// ErrNoOBIStream is what OBISend says when no stream is open.
var ErrNoOBIStream = errors.New("no OBI stream is open in the instance")

// OBISend makes the agent of the instance say a state of the OBI in the machine (a crash and its restart, say).
func (w *World) OBISend(instance string, st agentapi.OBIState) error {
	w.mu.Lock()
	var open []*fakeOBI
	for _, s := range w.obiStreams {
		if s.name == instance && !s.isDone() {
			open = append(open, s)
		}
	}
	w.mu.Unlock()
	if len(open) == 0 {
		return ErrNoOBIStream
	}
	for _, s := range open {
		select {
		case s.ch <- st:
		case <-s.done:
		}
	}
	return nil
}

// OBIEnd ends the streams of the instance from the agent's side, as a machine that stops or a session that is replaced does: the host's
// Next returns io.EOF after the states already said.
func (w *World) OBIEnd(instance string) {
	w.mu.Lock()
	var open []*fakeOBI
	for _, s := range w.obiStreams {
		if s.name == instance && !s.isDone() {
			open = append(open, s)
		}
	}
	w.mu.Unlock()
	for _, s := range open {
		s.finish()
	}
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
