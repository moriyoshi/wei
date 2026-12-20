package guest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/journal"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The guest's two parts of the session (package mux):
//
//   - `wei-agent mux` (RunMux) is the process the host starts with
//     one `incus exec`. It speaks the session protocol on its stdin and
//     stdout, and for every stream the host opens it dials the agent's own
//     socket and copies bytes. While the session lives it holds one request
//     (POST /v1/mux/attach) to the agent, so the agent knows a session is
//     connected.
//   - the agent (this file's muxState) counts the attached sessions and, on
//     Windows, a watchdog (watchdog.go) acts when none is connected for long.

// muxState is the agent's knowledge of the sessions.
type muxState struct {
	mu       sync.Mutex
	attached int
	lastGone time.Time // when the last session detached (or the agent started)
	// stopBye is set when the last session ended with a goodbye that says the
	// host will not be back for a while; cleared when a session attaches.
	stopBye *api.MuxBye
	// everAttached is set when a session attached since the agent started.
	everAttached bool
	attaches     int           // how many sessions attached since the agent started
	changed      chan struct{} // closed and replaced at every change
}

func newMuxState(start time.Time) *muxState {
	return &muxState{lastGone: start, changed: make(chan struct{})}
}

func (m *muxState) notifyLocked() {
	close(m.changed)
	m.changed = make(chan struct{})
}

func (m *muxState) attach() {
	m.mu.Lock()
	m.attached++
	m.attaches++
	m.everAttached = true
	m.stopBye = nil
	m.notifyLocked()
	m.mu.Unlock()
}

func (m *muxState) detach() {
	m.mu.Lock()
	m.attached--
	m.lastGone = time.Now()
	m.notifyLocked()
	m.mu.Unlock()
}

func (m *muxState) bye(b api.MuxBye) {
	m.mu.Lock()
	if b.Reason == mux.ByeStopped || b.Reason == mux.ByeHalting {
		m.stopBye = &b
	}
	m.notifyLocked()
	m.mu.Unlock()
}

// snapshot is what the watchdog decides on.
type muxSnapshot struct {
	Attached int
	LastGone time.Time
	StopBye  *api.MuxBye
	Ever     bool
	Attaches int
}

func (m *muxState) snapshot() muxSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return muxSnapshot{m.attached, m.lastGone, m.stopBye, m.everAttached, m.attaches}
}

// hMuxAttach holds the request open until the program goes away.
func (s *Server) hMuxAttach(w http.ResponseWriter, r *http.Request) {
	s.mux.attach()
	defer s.mux.detach()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	// The program never sends a body and does not read: the end of the
	// connection ends the request's context.
	<-r.Context().Done()
}

func (s *Server) hMuxBye(w http.ResponseWriter, r *http.Request) {
	var b api.MuxBye
	if err := readBody(w, r, &b); err != nil {
		fail(w, err)
		return
	}
	s.mux.bye(b)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) muxInfo() *api.MuxInfo {
	sn := s.mux.snapshot()
	mi := &api.MuxInfo{Sessions: sn.Attached}
	if s.wd != nil {
		mi.WatchdogEnabled = s.wd.enabled()
		mi.Restarts, mi.LastRestart, mi.GivenUp = s.wd.stats()
	}
	return mi
}

// ---- the program the host starts ----

// MuxOptions are what RunMux needs from its caller.
type MuxOptions struct {
	// Dial opens a connection to the agent's socket (starting the agent if it
	// isn't running).
	Dial func() (net.Conn, error)
	// Terminal starts a shell for the target "shell"; the system's own when nil.
	Terminal TerminalStarter
	// Logs follows the journal for the target "logs"; the system's own when nil
	// (tests give another).
	Logs journal.Runner
	// OTLPAddr is where the target "otlp" listens (empty: 127.0.0.1:4318; tests give another).
	OTLPAddr string
	// OBI is where the target "obi" keeps its program and how it looks at the machine (the zero value is this machine's).
	OBI     OBIOptions
	Version string
	Logf    func(format string, a ...any)
	// Config of the session (tests shorten the timers).
	Session mux.Config
}

// guestPing is how long the guest is silent before it pings: on Linux longer than the host (mux.PingHost), which asks first, so that an idle session
// has two frames in a round and not four; 0 (the default, 5 s) on Windows.
func guestPing(goos string) time.Duration {
	if goos == "windows" {
		return 0
	}
	return mux.PingGuest
}

// RunMux speaks the session protocol on in and out until the host ends it,
// and returns the exit status of the program.
func RunMux(ctx context.Context, in io.Reader, out io.WriteCloser, o MuxOptions) int {
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cfg := o.Session
	cfg.Agent = o.Version
	if cfg.PingEvery <= 0 {
		cfg.PingEvery = guestPing(runtime.GOOS)
	}
	cfg.Guest = machineID()
	cfg.Boot = bootID()
	cfg.Features = append([]string{api.CapMux, api.CapLogs, api.CapOTLP, api.CapOBI}, sshWatchFeatures()...)
	cfg.Features = append(cfg.Features, lifecycleFeatures()...)
	sweepOBI(o.OBI.dir(), logf) // an OBI that an agent before this one left running is stopped now
	if o.Terminal == nil {
		o.Terminal = startPlatformTerminal
	}
	o.Terminal = limitTerminals(o.Terminal, api.MaxTerminals)
	sess, err := mux.Server(in, out, out, cfg)
	if err != nil {
		logf("mux: %v", err)
		return 1
	}
	defer func() { _ = sess.Close() }()

	// Tell the agent a session is connected, for as long as it is.
	attach := attachToAgent(o.Dial, logf)
	defer attach.stop()

	go func() {
		<-ctx.Done()
		_ = sess.Close()
	}()
	var wg sync.WaitGroup
	acceptCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-sess.Done()
		cancel()
	}()
	for {
		st, target, err := sess.Accept(acceptCtx)
		if err != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveStream(st, target, o.Dial, o.Terminal, o.Logs, o.OTLPAddr, o.OBI, logf)
		}()
	}
	if b := sess.Bye(); b != nil {
		attach.bye(api.MuxBye{Reason: b.Reason, Text: b.Text})
		logf("mux: the host closed the session: %d %s", b.Reason, b.Text)
	} else if err := sess.Err(); err != nil {
		logf("mux: session lost: %v", err)
	}
	_ = sess.Close()
	wg.Wait()
	return 0
}

func serveStream(st *mux.Stream, target string, dial func() (net.Conn, error), term TerminalStarter, logs journal.Runner, otlpAddr string, obiOpts OBIOptions, logf func(string, ...any)) {
	switch target {
	case api.MuxTargetShell:
		serveShell(st, term, logf)
	case api.MuxTargetLogs:
		serveLogs(st, logs, logf)
	case api.MuxTargetOTLP:
		serveOTLP(st, otlpAddr, logf)
	case api.MuxTargetOBI:
		serveOBI(st, obiOpts, logf)
	case api.MuxTargetSSHWatch:
		serveSSHWatch(st, logf)
	case api.MuxTargetLifecycle:
		serveLifecycle(st, logf)
	case api.MuxTargetAPI:
		c, err := dial()
		if err != nil {
			logf("mux: stream %q: %v", target, err)
			_ = st.Close()
			return
		}
		mux.Bridge(st, c)
	case api.MuxTargetTCP:
		serveTCP(st, logf)
	default:
		logf("mux: unknown target %q", target)
		_ = st.Close()
	}
}

// attacher keeps one request to the agent open.
type attacher struct {
	dial func() (net.Conn, error)
	logf func(string, ...any)
	mu   sync.Mutex
	conn net.Conn
	done chan struct{}
}

func attachToAgent(dial func() (net.Conn, error), logf func(string, ...any)) *attacher {
	a := &attacher{dial: dial, logf: logf, done: make(chan struct{})}
	go a.run()
	return a
}

func (a *attacher) run() {
	defer close(a.done)
	c, err := a.dial()
	if err != nil {
		a.logf("mux: attach: %v", err)
		return
	}
	a.mu.Lock()
	a.conn = c
	a.mu.Unlock()
	_, err = fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: agent\r\nContent-Length: 0\r\n\r\n", api.PathMuxAttach)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, c) // until the agent or we close it
}

func (a *attacher) stop() {
	a.mu.Lock()
	if a.conn != nil {
		_ = a.conn.Close()
	}
	a.mu.Unlock()
	select {
	case <-a.done:
	case <-time.After(time.Second):
	}
}

// bye tells the agent the host closed the session on purpose.
func (a *attacher) bye(b api.MuxBye) {
	c, err := a.dial()
	if err != nil {
		return
	}
	defer c.Close()
	body, _ := json.Marshal(b)
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: agent\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", api.PathMuxBye, len(body), body)
	_, _ = io.Copy(io.Discard, c)
}

var _ = os.Getpid
