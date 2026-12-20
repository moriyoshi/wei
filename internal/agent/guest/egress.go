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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The machine's proxy (api/egress.go, .agents/docs/design/egress.md). What is here does not depend on the system: the manager
// that keeps the configuration and the control stream, and the proxy itself (egress_proxy.go). What depends on it is the
// settings that tell the machine's programs about the proxy (egressSettings: egress_settings_unix.go; the Windows agent has
// its own, and says so in its capabilities only when it has it) and the lookup of the program that asked (peerProgram).

// egressSettings writes, and takes away, what makes programs in the machine use the proxy. Apply returns what it wrote, as
// words for a person; Remove puts back what Apply found. Both are idempotent, and neither touches anything the agent did not
// write itself.
type egressSettings interface {
	Apply(p api.EgressProxy) (what []string, warn []string, err error)
	Remove() error
}

// errEgressUnsupported is the refusal of a machine that can't have the proxy.
type errEgressUnsupported struct{ msg string }

func (e errEgressUnsupported) Error() string { return e.msg }

type egressSaved struct {
	Proxy api.EgressProxy `json:"proxy"`
}

// egressManager holds the proxy of the machine.
type egressManager struct {
	path     string
	log      *log.Logger
	settings egressSettings // nil: this system can't write the settings (the proxy still can run)

	mu      sync.Mutex
	cfg     *api.EgressProxy
	lns     []net.Listener
	listen  []string
	problem string
	sess    *mux.Session
	what    []string
	warn    []string
	conns   int

	requests, refused atomic.Uint64

	// session config of the control stream (tests shorten the timers).
	muxCfg mux.Config
	// openTimeout overrides the wait for the host's answer (tests); zero means the host's hold time and five seconds.
	openTimeout time.Duration
	// listenAddrs are the loopback addresses (tests use others).
	listenAddrs func(port int) []string
}

func newEgressManager(stateDir string, lg *log.Logger) *egressManager {
	m := &egressManager{path: filepath.Join(stateDir, "egress.json"), log: lg, settings: newEgressSettings(stateDir)}
	m.listenAddrs = func(port int) []string {
		p := strconv.Itoa(port)
		return []string{net.JoinHostPort("127.0.0.1", p), net.JoinHostPort("::1", p)}
	}
	return m
}

func (m *egressManager) logf(format string, a ...any) {
	if m.log != nil {
		m.log.Printf(format, a...)
	}
}

// restore starts the proxy again from the saved configuration (the agent was restarted, or the machine rebooted).
func (m *egressManager) restore() {
	b, err := os.ReadFile(m.path)
	if err != nil {
		return
	}
	var s egressSaved
	if json.Unmarshal(b, &s) != nil || s.Proxy.Validate() != nil {
		m.logf("egress: the saved configuration is not usable and is ignored")
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.applyLocked(s.Proxy, false)
}

func (m *egressManager) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopListenersLocked()
	if m.sess != nil {
		_ = m.sess.Close()
		m.sess = nil
	}
}

func (m *egressManager) enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg != nil
}

// set makes the proxy as cfg says (or changes it) and writes the settings.
func (m *egressManager) set(c api.EgressConfig) (api.EgressStatus, error) {
	if c.Proxy == nil {
		return m.remove()
	}
	p := *c.Proxy
	if err := p.Validate(); err != nil {
		return api.EgressStatus{}, errEgressRefused{err.Error()}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.applyLocked(p, true); err != nil {
		return m.statusLocked(), err
	}
	b, _ := json.Marshal(egressSaved{Proxy: p})
	if err := writeFileAtomic(m.path, b, 0o600); err != nil {
		return m.statusLocked(), fmt.Errorf("keep the configuration: %w", err)
	}
	return m.statusLocked(), nil
}

// errEgressRefused is a refusal that names its field.
type errEgressRefused struct{ msg string }

func (e errEgressRefused) Error() string { return e.msg }

func (m *egressManager) applyLocked(p api.EgressProxy, write bool) error {
	same := m.cfg != nil && m.cfg.Port == p.Port && len(m.lns) > 0
	m.cfg = &p
	if !same {
		m.stopListenersLocked()
		m.startListenersLocked(p.Port)
	}
	if len(m.lns) == 0 {
		// Nothing listens: the programs are not pointed at a port that is not ours.
		if m.settings != nil {
			_ = m.settings.Remove()
		}
		m.what = nil
		return nil
	}
	if p.ListenOnly {
		// A plugin's container: nothing is written; the daemon puts the address in the job's environment.
		if m.settings != nil {
			_ = m.settings.Remove()
		}
		m.what, m.warn = []string{"listening only: no settings written"}, nil
		return nil
	}
	if m.settings == nil {
		m.what, m.warn = nil, []string{"this system's settings are not written by the agent: programs must be given the proxy by hand (http://127.0.0.1:" + strconv.Itoa(p.Port) + ")"}
		return nil
	}
	what, warn, err := m.settings.Apply(p)
	m.what, m.warn = what, warn
	if err != nil {
		m.warn = append(m.warn, "settings: "+err.Error())
	}
	return nil
}

func (m *egressManager) startListenersLocked(port int) {
	m.listen, m.problem = nil, ""
	var firstErr error
	for i, addr := range m.listenAddrs(port) {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			if i == 0 {
				firstErr = err
			}
			m.logf("egress: listen %s: %v", addr, err)
			continue
		}
		m.lns = append(m.lns, ln)
		m.listen = append(m.listen, ln.Addr().String())
		go m.serve(ln)
	}
	if len(m.lns) == 0 {
		why := "no loopback address could be listened on"
		if firstErr != nil {
			why = firstErr.Error()
			if errors.Is(firstErr, os.ErrExist) || strings.Contains(why, "address already in use") {
				why = "port " + strconv.Itoa(port) + " is already in use by another program in the machine; choose another with egress_proxy_port"
			}
		}
		m.problem = why
	}
}

func (m *egressManager) stopListenersLocked() {
	for _, ln := range m.lns {
		_ = ln.Close()
	}
	m.lns, m.listen = nil, nil
}

// remove stops the proxy, puts the settings back and forgets the configuration.
func (m *egressManager) remove() (api.EgressStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopListenersLocked()
	m.cfg, m.problem, m.what, m.warn = nil, "", nil, nil
	if m.sess != nil {
		_ = m.sess.Close()
		m.sess = nil
	}
	var err error
	if m.settings != nil {
		err = m.settings.Remove()
	}
	if e := os.Remove(m.path); e != nil && !errors.Is(e, os.ErrNotExist) && err == nil {
		err = e
	}
	return m.statusLocked(), err
}

func (m *egressManager) status() api.EgressStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *egressManager) statusLocked() api.EgressStatus {
	st := api.EgressStatus{State: api.EgressStateOff, Settings: m.what, Warnings: m.warn,
		Connections: m.conns, Requests: m.requests.Load(), Refused: m.refused.Load()}
	if m.cfg == nil {
		return st
	}
	st.Enabled, st.Port, st.Listening = true, m.cfg.Port, m.listen
	st.Attached = m.sess != nil
	switch {
	case len(m.lns) == 0:
		st.State, st.Problem = api.EgressStateDown, m.problem
	case st.Attached:
		st.State = api.EgressStateOK
	default:
		st.State = api.EgressStateAway
	}
	return st
}

// ---- the PUT, GET and DELETE of the API ----

func (s *Server) hEgressPut(w http.ResponseWriter, r *http.Request) {
	var c api.EgressConfig
	r.Body = http.MaxBytesReader(w, r.Body, api.MaxJSONBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			fail(w, badf("the egress configuration has no field %s", name))
		} else {
			fail(w, badf("invalid JSON: %v", err))
		}
		return
	}
	if c.Proxy != nil && s.egress.settings == nil && !egressCanRun {
		writeErr(w, 409, api.CodeUnsupported, "this system can't have the proxy yet")
		return
	}
	st, err := s.egress.set(c)
	if err != nil {
		egressFail(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) hEgressGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.egress.status())
}

func (s *Server) hEgressDelete(w http.ResponseWriter, r *http.Request) {
	st, err := s.egress.remove()
	if err != nil {
		egressFail(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func egressFail(w http.ResponseWriter, err error) {
	var ref errEgressRefused
	var uns errEgressUnsupported
	switch {
	case errors.As(err, &ref):
		writeErr(w, 400, api.CodeBadRequest, ref.Error())
	case errors.As(err, &uns):
		writeErr(w, 409, api.CodeUnsupported, uns.Error())
	default:
		fail(w, err)
	}
}

// hEgressControl takes the connection over and runs the host's control session on it: the agent is the session's client.
func (s *Server) hEgressControl(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), api.EgressUpgrade) {
		writeErr(w, 400, api.CodeBadRequest, "this request needs the header Upgrade: "+api.EgressUpgrade)
		return
	}
	if !s.egress.enabled() {
		writeErr(w, 409, api.CodeConflict, "the machine has no proxy: PUT "+api.PathEgress+" first")
		return
	}
	rc := http.NewResponseController(w)
	conn, brw, err := rc.Hijack()
	if err != nil {
		writeErr(w, 500, api.CodeInternal, "the connection can't be taken over")
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + api.EgressUpgrade + "\r\n\r\n"))
	s.egress.attach(conn, brw.Reader)
}

// attach runs the control session on conn until it ends. A newer one replaces an older one.
func (m *egressManager) attach(conn net.Conn, br io.Reader) {
	cfg := m.muxCfg
	cfg.Agent = "wei-agent"
	sess, err := mux.Client(br, conn, conn, cfg)
	if err != nil {
		m.logf("egress: control session: %v", err)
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

func (m *egressManager) session() *mux.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sess
}

// holdTime is how long a connection may wait for the host's answer.
func (m *egressManager) holdTime() time.Duration {
	if m.openTimeout > 0 {
		return m.openTimeout
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	h := 120
	if m.cfg != nil && m.cfg.HoldSeconds > 0 {
		h = m.cfg.HoldSeconds
	}
	return time.Duration(h+5) * time.Second
}

var _ = context.Background

// configure applies the options that only tests set.
func (m *egressManager) configure(o Options) {
	if o.EgressListen != nil {
		m.listenAddrs = o.EgressListen
	}
	if o.EgressRoot != "" {
		m.settings = newRootedEgressSettings(o.EgressRoot)
	}
}
