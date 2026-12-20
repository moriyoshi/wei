package guest

import (
	"context"
	"encoding/json"
	"errors"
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

func init() {
	if volumesSupported {
		extraCapabilities = append(extraCapabilities, api.CapVolumes)
	}
}

// The machine's volumes (api/volumes.go, docs/volumes.md): this agent projects the files of config and secret volumes that the host
// sends, and carries the requests that a program makes through its local socket (`wei-agent volume mount NAME [PATH]`) to the host.
// The agent reads no policy: the host knows the machine from the session and decides on its membership; what a program says is
// forwarded as it came, after its shape is checked.

// volumesManager keeps the projections, the local socket and the control session.
type volumesManager struct {
	proj *projector
	dir  string
	log  *log.Logger
	// muxCfg tunes the control session; openWait bounds how long a request waits for a stream (tests).
	muxCfg   mux.Config
	openWait time.Duration
	// startID says which start of the machine this is (the session's hello carries it); a test sets it.
	startID func() string

	mu     sync.Mutex
	ln     net.Listener
	path   string
	sess   *mux.Session
	open   map[net.Conn]struct{}
	closed bool
	conns  atomic.Int32
}

func newVolumesManager(stateDir, dir, root string, lg *log.Logger) *volumesManager {
	ops := platformProjectorOps()
	if root != "" {
		ops.root, ops.tmpfs = root, false
		ops.lookup = func(string) (int, int, error) { return os.Getuid(), os.Getgid(), nil }
		ops.chown = func(string, int, int) error { return nil }
	}
	return &volumesManager{proj: newProjector(stateDir, ops), dir: dir, log: lg, open: map[net.Conn]struct{}{}}
}

func (m *volumesManager) logf(f string, a ...any) {
	if m.log != nil {
		m.log.Printf(f, a...)
	}
}

// listen makes the local socket (once). It is the agent's own, mode 0600, and its folder is closed to everybody but root: a program
// asks for a mount as root (the mount is made in the machine's file system, which an unprivileged program does not change).
func (m *volumesManager) listen() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ln != nil || m.dir == "" {
		return nil
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(m.dir, 0o700)
	path := filepath.Join(m.dir, api.VolumesSocketName)
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	_ = os.Chmod(path, 0o600)
	m.ln, m.path, m.closed = ln, path, false
	go m.accept(ln)
	return nil
}

func (m *volumesManager) close() {
	m.mu.Lock()
	m.closed = true
	ln, open, path, sess := m.ln, m.open, m.path, m.sess
	m.ln, m.open = nil, map[net.Conn]struct{}{}
	m.mu.Unlock()
	if sess != nil {
		_ = sess.Close() // the agent going away ends the daemon's session too (as its process ending does)
	}
	if ln != nil {
		_ = ln.Close()
		_ = os.Remove(path)
	}
	for c := range open {
		_ = c.Close()
	}
}

func (m *volumesManager) control() *mux.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sess
}

func (m *volumesManager) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		if int(m.conns.Add(1)) > api.MaxVolumesConns {
			m.conns.Add(-1)
			_ = c.Close()
			continue
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			m.conns.Add(-1)
			_ = c.Close()
			return
		}
		m.open[c] = struct{}{}
		m.mu.Unlock()
		go func() {
			defer func() {
				m.mu.Lock()
				delete(m.open, c)
				m.mu.Unlock()
				m.conns.Add(-1)
			}()
			m.serve(c)
		}()
	}
}

// reply writes a refusal of the agent's own.
func writeVolumesReply(w io.Writer, r api.VolumesReply) {
	b, _ := json.Marshal(r)
	_, _ = w.Write(append(b, '\n'))
}

// serve carries one request of a program to the host and the answer back.
func (m *volumesManager) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Minute))
	line, err := api.ReadVolumesLine(c)
	if err != nil {
		return
	}
	var req api.VolumesRequest
	if err := json.Unmarshal(line, &req); err != nil {
		writeVolumesReply(c, api.VolumesReply{Code: api.CodeBadRequest, Reason: "the request is not understood"})
		return
	}
	if err := req.Check(); err != nil {
		writeVolumesReply(c, api.VolumesReply{Code: api.CodeBadRequest, Reason: err.Error()})
		return
	}
	req.Program = unixPeerProgram(c)
	ctrl := m.control()
	if ctrl == nil {
		writeVolumesReply(c, api.VolumesReply{Code: api.CodeUnavailable, Reason: "the host is not connected to this machine's agent right now (the daemon is away, or has not looked at this machine yet); try again in a moment"})
		return
	}
	wait := m.openWait
	if wait == 0 {
		wait = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	st, err := ctrl.Open(ctx, api.VolumesTarget)
	cancel()
	if err != nil {
		writeVolumesReply(c, api.VolumesReply{Code: api.CodeUnavailable, Reason: "the host did not take the request: " + err.Error()})
		return
	}
	defer func() { _ = st.Close() }()
	b, _ := json.Marshal(req)
	if _, err := st.Write(append(b, '\n')); err != nil {
		writeVolumesReply(c, api.VolumesReply{Code: api.CodeUnavailable, Reason: "the host did not take the request"})
		return
	}
	_ = st.SetReadDeadline(time.Now().Add(5 * time.Minute))
	ans, err := api.ReadVolumesLine(st)
	if err != nil {
		writeVolumesReply(c, api.VolumesReply{Code: api.CodeUnavailable, Reason: "the host did not answer"})
		return
	}
	// The answer is the host's: it is passed on after it is known to be one.
	var rep api.VolumesReply
	if json.Unmarshal(ans, &rep) != nil {
		writeVolumesReply(c, api.VolumesReply{Code: api.CodeUnavailable, Reason: "the host's answer is not understood"})
		return
	}
	_, _ = c.Write(append(ans, '\n'))
}

// attach runs the control session on conn until it ends. A newer one replaces an older one.
func (m *volumesManager) attach(conn net.Conn, br io.Reader) {
	cfg := m.muxCfg
	cfg.Agent = "wei-agent"
	// The host ends what a person allowed once when the machine's start is not the one it was allowed in, also when it was not
	// looking while the machine stopped and started again (the daemon was down).
	m.mu.Lock()
	f := m.startID
	m.mu.Unlock()
	if f == nil {
		f = startID
	}
	cfg.Boot = f()
	sess, err := mux.Client(br, conn, conn, cfg)
	if err != nil {
		m.logf("volumes: control session: %v", err)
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
	if m.sess == sess {
		m.sess = nil
	}
	m.mu.Unlock()
}

// ---- the agent's API ----

// readProjection reads the body of a PUT: it is bigger than other bodies, up to MaxVolumeBytes in base64.
func readProjection(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, api.MaxJSONBody)
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return badf("invalid JSON: %v", err)
	}
	return nil
}

func (s *Server) hVolumePut(w http.ResponseWriter, r *http.Request) {
	var in api.VolumeProjection
	if err := readProjection(w, r, &in); err != nil {
		fail(w, err)
		return
	}
	out, err := s.volumes.proj.project(r.PathValue("name"), in)
	if err != nil {
		var cod errCoded
		if errors.As(err, &cod) {
			fail(w, err)
			return
		}
		var bi badInput
		var st errState
		if errors.As(err, &bi) || errors.As(err, &st) {
			fail(w, err)
			return
		}
		// A refusal of the system (a disk that is full, a permission) is the machine's word: say it as it is.
		writeErr(w, http.StatusConflict, api.CodeConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) hVolumeDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !api.ValidVolumeName(name) {
		fail(w, badf("volume: %q is not a volume name", name))
		return
	}
	if err := s.volumes.proj.remove(name); err != nil {
		writeErr(w, http.StatusConflict, api.CodeConflict, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) hVolumesGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, api.VolumeProjections{Volumes: s.volumes.proj.list()})
}

// hVolumesControl takes the connection over and runs the host's control session on it: the agent is the session's client.
func (s *Server) hVolumesControl(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), api.VolumesUpgrade) {
		writeErr(w, 400, api.CodeBadRequest, "this request needs the header Upgrade: "+api.VolumesUpgrade)
		return
	}
	rc := http.NewResponseController(w)
	conn, brw, err := rc.Hijack()
	if err != nil {
		writeErr(w, 500, api.CodeInternal, "the connection can't be taken over")
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + api.VolumesUpgrade + "\r\n\r\n"))
	s.volumes.attach(conn, brw.Reader)
}

// SetVolumesStartID makes the agent say the given start of the machine in its control session (a test's guest that "reboots").
func (s *Server) SetVolumesStartID(f func() string) {
	s.volumes.mu.Lock()
	s.volumes.startID = f
	s.volumes.mu.Unlock()
}

// ListenVolumes makes the local socket of `wei-agent volume` (serving does it at its start; a test's guest calls it itself).
func (s *Server) ListenVolumes() error { return s.volumes.listen() }

// CloseVolumes removes the local socket (the end of a test's guest; serving does it when it ends).
func (s *Server) CloseVolumes() { s.volumes.close() }

// VolumesSocket is where the local socket is ("" before ListenVolumes).
func (s *Server) VolumesSocket() string {
	s.volumes.mu.Lock()
	defer s.volumes.mu.Unlock()
	return s.volumes.path
}
