package incustest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
)

// OTLP of a fake machine: while the daemon holds a stream (telemetry on), "an application in the machine" can send
// a request with World.OTLPSend, which arrives as a frame of the agent. With no stream open, nothing listens and
// OTLPSend says so, as a connection refused would.

type otlpFrame struct {
	typ, flags byte
	payload    []byte
}

type fakeOTLP struct {
	w    *World
	name string
	ch   chan otlpFrame
	done chan struct{}
	once sync.Once
}

func (s *fakeOTLP) Next() (byte, byte, []byte, error) {
	select {
	case f := <-s.ch:
		return f.typ, f.flags, f.payload, nil
	case <-s.done:
		return 0, 0, nil, io.EOF
	}
}

func (s *fakeOTLP) Close() error { s.finish(); return nil }

func (s *fakeOTLP) finish() { s.once.Do(func() { close(s.done) }) }

func (s *fakeOTLP) isDone() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// OpenOTLP implements incus.OTLPAgent.
func (a *agentConn) OpenOTLP(ctx context.Context, open agentapi.OTLPOpen) (host.OTLPStream, error) {
	if _, err := a.guest(); err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	old := a.w.oldOTLP
	port := a.w.otlpPortTaken[a.name]
	a.w.mu.Unlock()
	if old && !a.isWindows() {
		return nil, fmt.Errorf("%w: the agent in the machine is older than this", host.ErrOTLPUnsupported)
	}
	s := &fakeOTLP{w: a.w, name: a.name, ch: make(chan otlpFrame, 64), done: make(chan struct{})}
	if port {
		b, _ := json.Marshal(agentapi.OTLPState{State: "failing", Reason: "can't listen for OTLP on 127.0.0.1:4318: address already in use"})
		s.ch <- otlpFrame{typ: agentapi.OTLPFrameState, payload: b}
		return s, nil
	}
	b, _ := json.Marshal(agentapi.OTLPHello{Listen: []string{"127.0.0.1:4318"}})
	s.ch <- otlpFrame{typ: agentapi.OTLPFrameHello, payload: b}
	a.w.mu.Lock()
	a.w.otlpStreams = append(a.w.otlpStreams, s)
	a.w.mu.Unlock()
	return s, nil
}

// OTLPListening says whether something listens for OTLP in the instance: whether a stream is open.
func (w *World) OTLPListening(instance string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.otlpStreams {
		if s.name == instance && !s.isDone() {
			return true
		}
	}
	return false
}

// ErrNothingListens is what OTLPSend says when no stream is open (the application's connection would be refused).
var ErrNothingListens = errors.New("connection refused: nothing listens on 127.0.0.1:4318 in the machine")

// OTLPSend delivers a frame as the agent would hand over an application's request (typ is agentapi.OTLPFrameLogs,
// OTLPFrameTraces or OTLPFrameMetrics, or any other frame type).
func (w *World) OTLPSend(instance string, typ, flags byte, payload []byte) error {
	w.mu.Lock()
	var open []*fakeOTLP
	for _, s := range w.otlpStreams {
		if s.name == instance && !s.isDone() {
			open = append(open, s)
		}
	}
	w.mu.Unlock()
	if len(open) == 0 {
		return ErrNothingListens
	}
	for _, s := range open {
		select {
		case s.ch <- otlpFrame{typ: typ, flags: flags, payload: payload}:
		case <-s.done:
		}
	}
	return nil
}

// OldOTLP makes the Linux agents the ones before OTLP: they don't say CapOTLP.
func (w *World) OldOTLP(v bool) { w.mu.Lock(); w.oldOTLP = v; w.mu.Unlock() }

// OTLPPortTaken makes the next streams of an instance fail the way a port that something else holds does.
func (w *World) OTLPPortTaken(instance string, v bool) {
	w.mu.Lock()
	if w.otlpPortTaken == nil {
		w.otlpPortTaken = map[string]bool{}
	}
	w.otlpPortTaken[instance] = v
	w.mu.Unlock()
}
