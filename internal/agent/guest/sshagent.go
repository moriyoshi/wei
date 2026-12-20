package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The machine's ssh-agent sockets (api/sshagent.go, docs/ssh-agent.md). The host asks for one socket per session it starts; the agent
// accepts the connections that programs make to it and carries each over the control session to the daemon, which speaks the agent
// protocol to the program. The agent forwards bytes and says which program connected; it never reads the protocol, so a machine that
// controls its own agent gains nothing: the daemon is the one that decides, and it trusts nothing the agent says but the session's name.

// sshAgentManager keeps the sockets and the control session.
type sshAgentManager struct {
	dir string
	log *log.Logger
	// muxCfg tunes the control session; openWait bounds how long a connection waits for a stream (tests).
	muxCfg   mux.Config
	openWait time.Duration
	// listen makes a session's socket (platform: sshagent_unix.go); nil where the platform can't.
	listen func(dir, id, user string) (net.Listener, string, func(), error)

	mu       sync.Mutex
	sessions map[string]*sshSession
	sess     *mux.Session
}

type sshSession struct {
	id, user string
	path     string
	ln       net.Listener
	cleanup  func()
	conns    atomic.Int32
	mu       sync.Mutex
	open     map[net.Conn]struct{}
	closed   bool
}

func newSSHAgentManager(dir string, lg *log.Logger) *sshAgentManager {
	m := &sshAgentManager{dir: dir, log: lg, sessions: map[string]*sshSession{}, listen: platformSSHAgentListen}
	m.sweep()
	return m
}

// sweep removes the folders that an agent that did not end well left: its sessions are gone with its control session, so no folder
// under dir can be in use when a new agent starts.
func (m *sshAgentManager) sweep() {
	if m.dir == "" || m.listen == nil {
		return
	}
	ents, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if api.ValidSSHAgentSessionID(e.Name()) {
			_ = os.RemoveAll(filepath.Join(m.dir, e.Name()))
		}
	}
}

func (m *sshAgentManager) logf(f string, a ...any) {
	if m.log != nil {
		m.log.Printf(f, a...)
	}
}

// supported says whether this system can make the sockets.
func (m *sshAgentManager) supported() bool { return m.listen != nil }

// put makes the session's socket, or finds it (the same user again).
func (m *sshAgentManager) put(id, user string) (*sshSession, error) {
	if !api.ValidSSHAgentSessionID(id) {
		return nil, badf("the session name must be 1 to 32 characters of a-z and 0-9")
	}
	if user == "" || len(user) > 256 || strings.ContainsAny(user, "\x00/\n") {
		return nil, badf("user: %q is not a user name", user)
	}
	if m.listen == nil {
		return nil, errCoded{status: http.StatusConflict, code: api.CodeUnsupported, msg: "this machine can't have an ssh-agent socket"}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[id]; s != nil {
		if s.user != user {
			return nil, errState{fmt.Sprintf("the session %s belongs to another user", id)}
		}
		return s, nil
	}
	if len(m.sessions) >= api.MaxSSHAgentSessions {
		return nil, errCoded{status: http.StatusTooManyRequests, code: api.CodeConflict, msg: fmt.Sprintf("at most %d sessions have a socket", api.MaxSSHAgentSessions)}
	}
	ln, path, cleanup, err := m.listen(m.dir, id, user)
	if err != nil {
		var bi badInput
		if errors.As(err, &bi) {
			return nil, err
		}
		return nil, err
	}
	s := &sshSession{id: id, user: user, path: path, ln: ln, cleanup: cleanup, open: map[net.Conn]struct{}{}}
	m.sessions[id] = s
	go m.accept(s)
	return s, nil
}

func (m *sshAgentManager) remove(id string) {
	m.mu.Lock()
	s := m.sessions[id]
	delete(m.sessions, id)
	m.mu.Unlock()
	if s != nil {
		s.close()
	}
}

func (s *sshSession) close() {
	s.mu.Lock()
	s.closed = true
	conns := s.open
	s.open = map[net.Conn]struct{}{}
	s.mu.Unlock()
	_ = s.ln.Close()
	for c := range conns {
		_ = c.Close()
	}
	if s.cleanup != nil {
		s.cleanup()
	}
}

// closeAll removes every session (the control session ended, or the agent stops).
func (m *sshAgentManager) closeAll() {
	m.mu.Lock()
	all := m.sessions
	m.sessions = map[string]*sshSession{}
	m.mu.Unlock()
	for _, s := range all {
		s.close()
	}
}

func (m *sshAgentManager) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

func (m *sshAgentManager) control() *mux.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sess
}

// accept takes the connections of one socket.
func (m *sshAgentManager) accept(s *sshSession) {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		if int(s.conns.Add(1)) > api.MaxSSHAgentConns {
			s.conns.Add(-1)
			_ = c.Close()
			continue
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			s.conns.Add(-1)
			_ = c.Close()
			return
		}
		s.open[c] = struct{}{}
		s.mu.Unlock()
		go func() {
			defer func() {
				s.mu.Lock()
				delete(s.open, c)
				s.mu.Unlock()
				s.conns.Add(-1)
			}()
			m.serve(s, c)
		}()
	}
}

// serve carries one connection to the daemon.
func (m *sshAgentManager) serve(s *sshSession, c net.Conn) {
	defer c.Close()
	prog, ok := checkSSHAgentPeer(c, s.user)
	if !ok {
		return
	}
	ctrl := m.control()
	if ctrl == nil {
		return // no daemon to ask: the program sees a closed connection
	}
	wait := m.openWait
	if wait == 0 {
		wait = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	st, err := ctrl.Open(ctx, api.SSHAgentTarget)
	cancel()
	if err != nil {
		return
	}
	defer func() { _ = st.Close() }()
	line, _ := json.Marshal(api.SSHAgentOpen{Session: s.id, Program: prog})
	if _, err := st.Write(append(line, '\n')); err != nil {
		return
	}
	_ = st.SetReadDeadline(time.Now().Add(wait))
	ans, err := api.ReadSSHAgentLine(st)
	_ = st.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}
	var opened api.SSHAgentOpened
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
		done <- struct{}{}
	}()
	// The connection is over when the daemon ends the stream (its answer is a whole message each time, so nothing is left to read),
	// or when the program goes away.
	<-done
}

// ---- the agent's API ----

func (s *Server) hSSHAgentPut(w http.ResponseWriter, r *http.Request) {
	var req api.SSHAgentSessionRequest
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	id := r.PathValue("id")
	ss, err := s.sshAgent.put(id, req.User)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.SSHAgentSession{ID: ss.id, Path: ss.path})
}

func (s *Server) hSSHAgentDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !api.ValidSSHAgentSessionID(id) {
		fail(w, badf("the session name must be 1 to 32 characters of a-z and 0-9"))
		return
	}
	s.sshAgent.remove(id)
	w.WriteHeader(http.StatusNoContent)
}

// hSSHAgentControl takes the connection over and runs the host's control session on it: the agent is the session's client.
func (s *Server) hSSHAgentControl(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), api.SSHAgentUpgrade) {
		writeErr(w, 400, api.CodeBadRequest, "this request needs the header Upgrade: "+api.SSHAgentUpgrade)
		return
	}
	if !s.sshAgent.supported() {
		writeErr(w, 409, api.CodeUnsupported, "this machine can't have an ssh-agent socket")
		return
	}
	rc := http.NewResponseController(w)
	conn, brw, err := rc.Hijack()
	if err != nil {
		writeErr(w, 500, api.CodeInternal, "the connection can't be taken over")
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + api.SSHAgentUpgrade + "\r\n\r\n"))
	s.sshAgent.attach(conn, brw.Reader)
}

// attach runs the control session on conn until it ends. A newer one replaces an older one. When it ends, every socket goes with it: with
// nobody to ask, a socket has no use, and the host asks for new ones when it starts new sessions.
func (m *sshAgentManager) attach(conn net.Conn, br io.Reader) {
	cfg := m.muxCfg
	cfg.Agent = "wei-agent"
	sess, err := mux.Client(br, conn, conn, cfg)
	if err != nil {
		m.logf("ssh-agent: control session: %v", err)
		_ = conn.Close()
		return
	}
	m.mu.Lock()
	old := m.sess
	m.sess = sess
	m.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	<-sess.Done()
	m.mu.Lock()
	mine := m.sess == sess
	if mine {
		m.sess = nil
	}
	m.mu.Unlock()
	if mine {
		m.closeAll()
	}
}

// CloseSSHAgent removes every session's socket (the end of a test's guest; serving does it when it ends).
func (s *Server) CloseSSHAgent() { s.sshAgent.closeAll() }
