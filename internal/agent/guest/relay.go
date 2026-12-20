package guest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The generic relay (api/relay.go): Unix sockets in the machine, owned by the machine's user, whose connections the agent carries over a
// control session to the daemon. The agent forwards bytes and never reads the protocol: what the machine may do is the daemon's decision,
// made on the machine's identity as the daemon knows it from the session. The machine's MCP endpoint is the relay named "mcp".

// relayManager keeps the machine's relays.
type relayManager struct {
	// root, when set, is the folder the relays' folders are made under (tests); otherwise each is api.RelayDir(name).
	root string
	log  *log.Logger
	// muxCfg tunes the control sessions; openWait bounds how long a connection waits for a stream (tests).
	muxCfg   mux.Config
	openWait time.Duration
	// listen makes a socket (platform: relay_unix.go); nil where the platform can't.
	listen func(dir, name, user string) (net.Listener, string, func(), error)
	// hostsFile is the file a relay's name is written in ("" where the platform can't: Windows has no relay yet).
	hostsFile string
	// names is the agent's resolver, which answers a relay's host name itself while it covers the machine (the hosts line is then not written).
	names relayNames

	mu     sync.Mutex
	relays map[string]*relayEntry
}

// relayEntry is one relay: its socket, and the control session that carries its connections. Either may be there without the other for a
// moment: the host opens the session first, then asks for the socket.
type relayEntry struct {
	name     string
	user     string
	protocol string
	max      int
	port     int
	host     string
	// ln is nil until the host has asked for the socket.
	ln     net.Listener
	path   string
	clean  func()
	sess   *mux.Session
	open   map[net.Conn]struct{}
	closed bool
	conns  atomic.Int32
}

func newRelayManager(root string, lg *log.Logger) *relayManager {
	m := &relayManager{root: root, log: lg, listen: platformRelayListen, relays: map[string]*relayEntry{}, hostsFile: defaultHostsFile()}
	if m.listen == nil {
		m.hostsFile = ""
	}
	m.sweep()
	return m
}

func (m *relayManager) dir(name string) string {
	if m.root != "" {
		return filepath.Join(m.root, name)
	}
	return api.RelayDir(name)
}

// sweep removes what an agent that did not end well left: its connections are gone with its control sessions. Only the sockets of the
// relays the agent has a name for are looked at: it never lists a folder and never removes anything it did not name.
func (m *relayManager) sweep() {
	if m.listen == nil {
		return
	}
	for _, name := range []string{api.MCPRelay} {
		_ = os.Remove(api.RelaySocket(m.dir(name), name))
	}
	m.sweepRelayHosts()
}

func (m *relayManager) logf(f string, a ...any) {
	if m.log != nil {
		m.log.Printf(f, a...)
	}
}

func (m *relayManager) supported() bool { return m.listen != nil }

// getLocked finds the relay, or makes the record of it (create): a machine has at most api.MaxRelays.
func (m *relayManager) getLocked(name string, create bool) *relayEntry {
	if r := m.relays[name]; r != nil || !create {
		return r
	}
	if len(m.relays) >= api.MaxRelays {
		return nil
	}
	r := &relayEntry{name: name, open: map[net.Conn]struct{}{}}
	m.relays[name] = r
	return r
}

// dropLocked forgets a relay that has neither socket nor session.
func (m *relayManager) dropLocked(r *relayEntry) {
	if r.ln == nil && r.sess == nil && m.relays[r.name] == r {
		delete(m.relays, r.name)
	}
}

// put makes the socket of the named relay for the configured user, or finds it (the same configuration again).
func (m *relayManager) put(name string, cfg api.RelayConfig) (api.RelayStatus, error) {
	if err := cfg.Check(name); err != nil {
		return api.RelayStatus{}, badf("%v", err)
	}
	if m.listen == nil {
		return api.RelayStatus{}, errCoded{status: http.StatusConflict, code: api.CodeUnsupported, msg: "this machine can't have a relay"}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.getLocked(name, true)
	if r == nil {
		return api.RelayStatus{}, errCoded{status: http.StatusConflict, code: api.CodeUnsupported, msg: "this machine has as many relays as it can"}
	}
	if r.ln != nil {
		if r.user == cfg.User && r.protocol == cfg.Protocol && r.max == cfg.Conns() && r.port == cfg.Port && r.host == cfg.Host {
			return m.statusLocked(r), nil
		}
		// The socket is for the user the host named first; another user or limit means its wish changed. Make it again.
		m.closeLocked(r)
	}
	var (
		ln      net.Listener
		path    string
		cleanup func()
		err     error
	)
	if cfg.Port != 0 {
		ln, path, cleanup, err = m.listenLoopback(cfg)
		if err == nil && cfg.Host != "" {
			var undo func()
			if undo, err = m.setRelayHost(name, cfg.Host, cfg.Port); err != nil {
				_ = ln.Close()
			} else {
				cleanup = undo
			}
		}
	} else {
		ln, path, cleanup, err = m.listen(m.dir(name), name, cfg.User)
	}
	if err != nil {
		m.dropLocked(r)
		return api.RelayStatus{}, err
	}
	r.user, r.protocol, r.max, r.port, r.host, r.ln, r.path, r.clean, r.open, r.closed = cfg.User, cfg.Protocol, cfg.Conns(), cfg.Port, cfg.Host, ln, path, cleanup, map[net.Conn]struct{}{}, false
	go m.accept(r, ln)
	return m.statusLocked(r), nil
}

func (m *relayManager) statusLocked(r *relayEntry) api.RelayStatus {
	return api.RelayStatus{Name: r.name, Socket: r.path, Connected: r.sess != nil, Connections: int(r.conns.Load())}
}

func (m *relayManager) status(name string) (api.RelayStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.relays[name]
	if r == nil || r.ln == nil {
		return api.RelayStatus{}, false
	}
	return m.statusLocked(r), true
}

// closeLocked ends the socket and its connections.
func (m *relayManager) closeLocked(r *relayEntry) {
	if r.ln == nil {
		return
	}
	r.closed = true
	_ = r.ln.Close()
	for c := range r.open {
		_ = c.Close()
	}
	r.open = nil
	if r.clean != nil {
		r.clean()
	}
	r.ln, r.clean, r.path, r.user = nil, nil, "", ""
}

// remove takes the named relay's socket away and ends its connections. The control session is the host's: it ends it, or replaces it,
// when it wants.
func (m *relayManager) remove(name string) {
	m.mu.Lock()
	if r := m.relays[name]; r != nil {
		m.closeLocked(r)
		m.dropLocked(r)
	}
	m.mu.Unlock()
}

// removeAll takes every socket away (the end of the agent's serving, or of a test's guest).
func (m *relayManager) removeAll() {
	m.mu.Lock()
	for _, r := range m.relays {
		m.closeLocked(r)
	}
	m.mu.Unlock()
}

func (m *relayManager) control(r *relayEntry) *mux.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return r.sess
}

// accept takes the connections of a socket.
func (m *relayManager) accept(r *relayEntry, ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		m.mu.Lock()
		max := r.max
		m.mu.Unlock()
		if int(r.conns.Add(1)) > max {
			r.conns.Add(-1)
			_ = c.Close()
			continue
		}
		m.mu.Lock()
		if r.closed || r.ln != ln {
			m.mu.Unlock()
			r.conns.Add(-1)
			_ = c.Close()
			return
		}
		r.open[c] = struct{}{}
		protocol := r.protocol
		m.mu.Unlock()
		go func() {
			defer func() {
				m.mu.Lock()
				delete(r.open, c)
				m.mu.Unlock()
				r.conns.Add(-1)
			}()
			m.serve(r, protocol, c)
		}()
	}
}

// serve carries one connection to the daemon.
func (m *relayManager) serve(r *relayEntry, protocol string, c net.Conn) {
	defer c.Close()
	ctrl := m.control(r)
	if ctrl == nil {
		return // no daemon to ask: the program sees a closed connection
	}
	wait := m.openWait
	if wait == 0 {
		wait = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	st, err := ctrl.Open(ctx, r.name)
	cancel()
	if err != nil {
		return
	}
	defer func() { _ = st.Close() }()
	// What the program is, as far as the host's config says: the label is the host's, not the program's.
	line, _ := json.Marshal(api.RelayOpen{Relay: r.name, Protocol: protocol})
	if _, err := st.Write(append(line, '\n')); err != nil {
		return
	}
	_ = st.SetReadDeadline(time.Now().Add(wait))
	ans, err := api.ReadRelayLine(st)
	_ = st.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}
	var opened api.RelayOpened
	if json.Unmarshal(ans, &opened) != nil || !opened.OK {
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(st, c)
		_ = st.CloseWrite()
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(c, st)
		// The daemon ended its side (it refused, or it has answered everything): the program is told by an end of file, and not left
		// waiting for an answer that will not come. Its own side stays open until it is done (it may still be sending).
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}()
	// The program may be done sending (stdin ended: a script, a pipe) and still wait for the answers: when its side ends, the daemon is
	// told (CloseWrite) and ends the stream when it has answered everything; only then is the connection closed.
	<-done
	<-done
}

// ---- the agent's API ----

func (s *Server) hRelayPut(w http.ResponseWriter, r *http.Request) {
	var req api.RelayConfig
	// A field this agent does not know is refused, not ignored: a newer daemon asking for more than this agent does must be told.
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, api.MaxJSONBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, badf("invalid JSON: %v", err))
		return
	}
	st, err := s.relays.put(r.PathValue("name"), req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) hRelayGet(w http.ResponseWriter, r *http.Request) {
	if !s.relays.supported() {
		writeErr(w, 409, api.CodeUnsupported, "this machine can't have a relay")
		return
	}
	st, ok := s.relays.status(r.PathValue("name"))
	if !ok {
		writeErr(w, http.StatusNotFound, api.CodeNotFound, "the relay is not set up")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) hRelayDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := api.CheckRelayName(name); err != nil {
		fail(w, badf("%v", err))
		return
	}
	s.relays.remove(name)
	w.WriteHeader(http.StatusNoContent)
}

// hRelayControl takes the connection over and runs the host's control session on it: the agent is the session's client.
func (s *Server) hRelayControl(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), api.RelayUpgrade) {
		writeErr(w, 400, api.CodeBadRequest, "this request needs the header Upgrade: "+api.RelayUpgrade)
		return
	}
	name := r.PathValue("name")
	if err := api.CheckRelayName(name); err != nil {
		fail(w, badf("%v", err))
		return
	}
	if !s.relays.supported() {
		writeErr(w, 409, api.CodeUnsupported, "this machine can't have a relay")
		return
	}
	s.relays.mu.Lock()
	rl := s.relays.getLocked(name, true)
	s.relays.mu.Unlock()
	if rl == nil {
		writeErr(w, 409, api.CodeUnsupported, "this machine has as many relays as it can")
		return
	}
	rc := http.NewResponseController(w)
	conn, brw, err := rc.Hijack()
	if err != nil {
		writeErr(w, 500, api.CodeInternal, "the connection can't be taken over")
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + api.RelayUpgrade + "\r\n\r\n"))
	s.relays.attach(rl, conn, brw.Reader)
}

// attach runs the control session on conn until it ends. A newer one replaces an older one. When it ends the socket goes with it: with
// nobody to ask it has no use, and the host asks for it again when it is back.
func (m *relayManager) attach(r *relayEntry, conn net.Conn, br io.Reader) {
	cfg := m.muxCfg
	cfg.Agent = "wei-agent"
	sess, err := mux.Client(br, conn, conn, cfg)
	if err != nil {
		m.logf("relay %s: control session: %v", r.name, err)
		_ = conn.Close()
		m.mu.Lock()
		m.dropLocked(r)
		m.mu.Unlock()
		return
	}
	m.mu.Lock()
	old := r.sess
	r.sess = sess
	m.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	<-sess.Done()
	m.mu.Lock()
	if r.sess == sess {
		r.sess = nil
		m.closeLocked(r)
		m.dropLocked(r)
	}
	m.mu.Unlock()
}

// CloseRelays removes the sockets (the end of a test's guest; serving does it when it ends).
func (s *Server) CloseRelays() { s.relays.removeAll() }

// listenLoopback makes a relay that listens on a port of the machine's loopback. The user is looked up as for a socket (an unknown one is
// refused), though nothing is owned by it: a port has no owner, and every program of the machine may connect.
func (m *relayManager) listenLoopback(cfg api.RelayConfig) (net.Listener, string, func(), error) {
	if _, err := user.Lookup(cfg.User); err != nil {
		return nil, "", nil, badf("user %q: %v", cfg.User, err)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", nil, errCoded{status: http.StatusConflict, code: api.CodeUnsupported, msg: fmt.Sprintf("port %d of this machine's loopback is not free: %v", cfg.Port, err)}
	}
	return ln, addr, func() {}, nil
}
