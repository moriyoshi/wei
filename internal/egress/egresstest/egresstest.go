// Package egresstest holds the fakes of the egress feature's tests: a real guest agent served on a local port (so that the
// host side is tested against the code that really runs in a machine), a host that offers such machines to the service, and a
// fake internet whose public-looking addresses are listeners of the test, reached only after the refusal check ran on the
// address that was asked for.
package egresstest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/fakeguest"
)

// Guest is the guest agent of a machine, the real one (fakeguest), with the helpers of a test.
type Guest struct {
	T testing.TB
	*fakeguest.Guest
}

// NewGuest starts a guest agent. Its proxy listens on 127.0.0.1 with a port the system chooses.
func NewGuest(t testing.TB) *Guest {
	t.Helper()
	g, err := fakeguest.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	return &Guest{T: t, Guest: g}
}

// GetStatus asks the agent what its proxy is.
func (g *Guest) GetStatus() api.EgressStatus {
	st, err := g.Guest.GetStatus()
	if err != nil {
		g.T.Fatal(err)
	}
	return st
}

// ProxyAddr is the address the machine's programs would use.
func (g *Guest) ProxyAddr() string {
	a, err := g.Guest.ProxyAddr()
	if err != nil {
		g.T.Fatalf("%v: %+v", err, g.GetStatus())
	}
	return a
}

// ProxyClient is an HTTP client of the machine's programs: it uses the proxy.
func (g *Guest) ProxyClient() *http.Client {
	addr := g.ProxyAddr()
	return &http.Client{Transport: &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return url.Parse("http://" + addr) }}, Timeout: 20 * time.Second}
}

// Host offers machines to the service.
type Host struct {
	T  testing.TB
	mu sync.Mutex
	m  map[string]*hostMachine
	// Unavailable is what the host says is lacking for the transparent way out ("": nothing). TransparentErr is what a machine's
	// agent answers when told its route (nil: it sets it).
	Unavailable string
	// FilterUnavailable is what the host says is lacking for filtered peers ("": nothing).
	FilterUnavailable string
	// RoutedUnavailable is what the host says is lacking for routed peers ("": nothing).
	RoutedUnavailable string
	TransparentErr    error
	// Told lists the machines whose agents were told their route, in order.
	Told []string
	// CAInstalls and CARemovals list the machines whose agents were asked to put the inspection CA in the trust store, and to take it out;
	// EnvCAInstalls and EnvCARemovals the same for the environment CA.
	CAInstalls, CARemovals       []string
	EnvCAInstalls, EnvCARemovals []string
}

type hostMachine struct {
	info egress.MachineInfo
	g    *Guest
	// plain: the machine is not isolated; the egress list does not have it, the list of every machine does.
	plain bool
}

// NewHost makes an empty host.
func NewHost(t testing.TB) *Host { return &Host{T: t, m: map[string]*hostMachine{}} }

// Add makes a running machine in proxy mode with a real guest agent, and returns the agent.
func (h *Host) Add(env, name string) *Guest {
	g := NewGuest(h.T)
	h.mu.Lock()
	h.m[env+"/"+name] = &hostMachine{g: g, info: egress.MachineInfo{Env: env, Machine: name, ID: env + "-" + name + "-1", Running: true,
		Isolation: provapi.IsolationAlone, Via: provapi.EgressProxy, ProxyPort: 3128}}
	h.mu.Unlock()
	return g
}

// AddPlain makes a running machine that is not isolated, with a real guest agent: the egress list leaves it out, and the list of every machine
// (ResolverMachines) has it. It is given the environment CA, the inspection CA never.
func (h *Host) AddPlain(env, name string) *Guest {
	g := NewGuest(h.T)
	h.mu.Lock()
	h.m[env+"/"+name] = &hostMachine{g: g, plain: true, info: egress.MachineInfo{Env: env, Machine: name, ID: env + "-" + name + "-1", Running: true,
		Isolation: provapi.IsolationNone, Via: provapi.EgressNone}}
	h.mu.Unlock()
	return g
}

// AddTransparent makes a running machine with the transparent way out: its address on the network whose gateway is gateway (the
// service listens there; the tests use loopback addresses).
func (h *Host) AddTransparent(env, name, gateway, address string) {
	h.mu.Lock()
	h.m[env+"/"+name] = &hostMachine{info: egress.MachineInfo{Env: env, Machine: name, ID: env + "-" + name + "-1", Running: true,
		Isolation: provapi.IsolationPeers, Via: provapi.EgressTransparent, ViaDefault: true, Gateway: gateway, Address: address}}
	h.mu.Unlock()
}

// AddRouted makes a running machine on routed peers (no way out of its own): the rules between machines are about these.
func (h *Host) AddRouted(env, name string) {
	h.mu.Lock()
	h.m[env+"/"+name] = &hostMachine{info: egress.MachineInfo{Env: env, Machine: name, ID: env + "-" + name + "-1", Running: true,
		Isolation: provapi.IsolationPeers, Via: provapi.EgressNone, PeerNetwork: provapi.PeerRouted}}
	h.mu.Unlock()
}

// Transparent implements egress.Host.
func (h *Host) Transparent(ctx context.Context, env, machine string) (*api.NetworkStatus, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.Told = append(h.Told, env+"/"+machine)
	if h.TransparentErr != nil {
		return nil, h.TransparentErr
	}
	return &api.NetworkStatus{Interfaces: []api.InterfaceStatus{{Found: true, Up: true, Applied: true, Routed: true}}, DNS: "resolv.conf"}, nil
}

// PeerFilterUnavailable implements egress.Host.
func (h *Host) PeerFilterUnavailable(context.Context) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.FilterUnavailable
}

// PeerRoutedUnavailable implements egress.Host.
func (h *Host) PeerRoutedUnavailable(context.Context) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.RoutedUnavailable
}

// TransparentUnavailable implements egress.Host.
func (h *Host) TransparentUnavailable(context.Context) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.Unavailable
}

// Change edits what the host says of a machine.
func (h *Host) Change(env, name string, fn func(*egress.MachineInfo)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn(&h.m[env+"/"+name].info)
}

// CARemoved lists (a copy of) the machines whose agents were asked to take the CA out.
func (h *Host) CARemoved() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.CARemovals)
}

// EnvCAInstalled lists (a copy of) the machines whose agents were asked to put the environment CA in.
func (h *Host) EnvCAInstalled() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.EnvCAInstalls)
}

// EnvCARemoved lists (a copy of) the machines whose agents were asked to take the environment CA out.
func (h *Host) EnvCARemoved() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.EnvCARemovals)
}

// Remove makes a machine disappear from what the host lists (a machine that was destroyed); asking its agent for anything is then
// ErrMachineGone.
func (h *Host) Remove(env, name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.m, env+"/"+name)
}

// Machines implements egress.Host.
func (h *Host) Machines(context.Context) ([]egress.MachineInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []egress.MachineInfo
	for _, m := range h.m {
		if !m.plain {
			out = append(out, m.info)
		}
	}
	return out, nil
}

// ResolverMachines lists every machine, isolated or not, as the engine's list of all machines does.
func (h *Host) ResolverMachines(context.Context) ([]egress.ResolverMachine, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []egress.ResolverMachine
	for _, m := range h.m {
		i := m.info
		out = append(out, egress.ResolverMachine{Env: i.Env, Machine: i.Machine, ID: i.ID, Running: i.Running, Isolation: i.Isolation, Via: i.Via})
	}
	return out, nil
}

// Attach implements egress.Host.
func (h *Host) Attach(ctx context.Context, env, machine string, p api.EgressProxy) (*mux.Session, *api.EgressStatus, error) {
	h.mu.Lock()
	m := h.m[env+"/"+machine]
	h.mu.Unlock()
	if m == nil {
		return nil, nil, fmt.Errorf("no machine %s/%s", env, machine)
	}
	return m.g.Attach(ctx, p, mux.Config{MaxStreams: 128, PingEvery: time.Second, PingTimeout: 5 * time.Second})
}

// Detach implements egress.Host.
func (h *Host) Detach(ctx context.Context, env, machine string) error {
	h.mu.Lock()
	m := h.m[env+"/"+machine]
	h.mu.Unlock()
	if m == nil || m.g == nil { // a machine with the transparent way out has no agent of the fakes
		return nil
	}
	return m.g.Detach(ctx)
}

// InstallCA implements egress.Host: the machine's agent (the fakes' real one) puts the CA in its rooted trust store.
func (h *Host) InstallCA(ctx context.Context, env, machine, kind string, ca api.EgressCAConfig) (*api.EgressCAStatus, error) {
	h.mu.Lock()
	m := h.m[env+"/"+machine]
	if kind == api.EgressCAEnvironment {
		h.EnvCAInstalls = append(h.EnvCAInstalls, env+"/"+machine)
	} else {
		h.CAInstalls = append(h.CAInstalls, env+"/"+machine)
	}
	h.mu.Unlock()
	if m == nil {
		return nil, fmt.Errorf("no machine %s/%s", env, machine)
	}
	if m.g == nil { // a machine with the transparent way out has no agent of the fakes: it says it did
		return &api.EgressCAStatus{Installed: true, Environment: ca.Environment}, nil
	}
	return m.g.PutCA(ctx, kind, ca)
}

// RemoveCA implements egress.Host.
func (h *Host) RemoveCA(ctx context.Context, env, machine, kind string) error {
	h.mu.Lock()
	m := h.m[env+"/"+machine]
	if kind == api.EgressCAEnvironment {
		h.EnvCARemovals = append(h.EnvCARemovals, env+"/"+machine)
	} else {
		h.CARemovals = append(h.CARemovals, env+"/"+machine)
	}
	h.mu.Unlock()
	if m == nil {
		return egress.ErrMachineGone
	}
	if m.g == nil {
		return nil
	}
	return m.g.DeleteCA(ctx, kind)
}

// Internet is the fake internet: names and addresses that look public, each a listener of the test on loopback.
type Internet struct {
	T testing.TB

	mu      sync.Mutex
	names   map[string][]netip.Addr
	listens map[netip.AddrPort]string
	srvs    []io.Closer
	// Dialed lists the addresses that were connected to, in order (after the refusal check).
	Dialed []netip.AddrPort
}

// NewInternet makes an empty one.
func NewInternet(t testing.TB) *Internet {
	return &Internet{T: t, names: map[string][]netip.Addr{}, listens: map[netip.AddrPort]string{}}
}

// Dialer is the dialing the service should use: the real refusal table, and nothing real beyond it.
func (in *Internet) Dialer(ref *egress.Refuser) *egress.Dialer {
	return &egress.Dialer{
		Refuser: ref,
		Resolve: func(ctx context.Context, name string) ([]netip.Addr, error) {
			in.mu.Lock()
			defer in.mu.Unlock()
			if as, ok := in.names[name]; ok {
				return as, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		},
		Connect: func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
			in.mu.Lock()
			target, ok := in.listens[to]
			in.Dialed = append(in.Dialed, to)
			in.mu.Unlock()
			if !ok {
				return nil, &egress.DialError{Code: api.EgressCodeUnreachable, Reason: "connection refused"}
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", target)
		},
	}
}

// Listen makes addr:port (a public-looking address) a listener, with the handler serving each connection.
func (in *Internet) Listen(addr string, port int, serve func(net.Conn)) {
	in.T.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		in.T.Fatal(err)
	}
	a := netip.MustParseAddr(addr)
	in.mu.Lock()
	in.listens[netip.AddrPortFrom(a, uint16(port))] = ln.Addr().String()
	in.srvs = append(in.srvs, ln)
	in.mu.Unlock()
	in.T.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
}

// Name makes a name resolve to addresses.
func (in *Internet) Name(name string, addrs ...string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, a := range addrs {
		in.names[name] = append(in.names[name], netip.MustParseAddr(a))
	}
}

// HTTP serves handler at addr:port as plain HTTP.
func (in *Internet) HTTP(addr string, port int, h http.Handler) {
	in.T.Helper()
	srv := httptest.NewUnstartedServer(h)
	in.Listen(addr, port, func(c net.Conn) {
		l := &oneConnListener{c: c, done: make(chan struct{})}
		s := &http.Server{Handler: h}
		go func() { _ = s.Serve(l) }()
		<-l.done
		_ = s.Close()
	})
	_ = srv
}

// HTTPS serves handler at addr:port over TLS with cert (HTTP/1.1 only, as what is inspected speaks). Conns counts the connections
// that were made to it.
func (in *Internet) HTTPS(addr string, port int, cert tls.Certificate, h http.Handler) *Counter {
	in.T.Helper()
	cnt := &Counter{}
	in.Listen(addr, port, func(c net.Conn) {
		cnt.add()
		tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"http/1.1"}})
		l := &oneConnListener{c: tc, done: make(chan struct{})}
		s := &http.Server{Handler: h}
		go func() { _ = s.Serve(l) }()
		<-l.done
		_ = s.Close()
	})
	return cnt
}

// HTTPSClientAuth is HTTPS for a server that asks the client for a certificate (mutual TLS): auth says how hard (tls.RequireAndVerifyClientCert refuses a
// client with none, or with one that the pool's authorities did not issue), and the handler sees the one that was presented in Request.TLS.
func (in *Internet) HTTPSClientAuth(addr string, port int, cert tls.Certificate, clients *x509.CertPool, auth tls.ClientAuthType, h http.Handler) *Counter {
	in.T.Helper()
	cnt := &Counter{}
	in.Listen(addr, port, func(c net.Conn) {
		cnt.add()
		tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"http/1.1"}, ClientAuth: auth, ClientCAs: clients})
		if err := tc.Handshake(); err != nil { // a client that has no acceptable certificate is turned away here, with the alert
			_ = tc.Close()
			return
		}
		state := tc.ConnectionState()
		l := &oneConnListener{c: tc, done: make(chan struct{})}
		// The server of the standard library does not see a TLS connection through the listener's wrapper: the request is given its state.
		s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.TLS = &state; h.ServeHTTP(w, r) })}
		go func() { _ = s.Serve(l) }()
		<-l.done
		_ = s.Close()
	})
	return cnt
}

// Counter counts connections.
type Counter struct {
	mu sync.Mutex
	n  int
}

func (c *Counter) add() { c.mu.Lock(); c.n++; c.mu.Unlock() }

// N is how many there were.
func (c *Counter) N() int { c.mu.Lock(); defer c.mu.Unlock(); return c.n }

type oneConnListener struct {
	c    net.Conn
	once sync.Once
	done chan struct{}
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = &notifyConn{Conn: l.c, done: l.done} })
	if c != nil {
		return c, nil
	}
	<-l.done
	return nil, io.EOF
}
func (l *oneConnListener) Close() error   { return nil }
func (l *oneConnListener) Addr() net.Addr { return l.c.LocalAddr() }

type notifyConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (n *notifyConn) Close() error {
	n.once.Do(func() { close(n.done) })
	return n.Conn.Close()
}

// Port is a port as text.
func Port(n int) string { return strconv.Itoa(n) }
