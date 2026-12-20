package egress

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// The transparent way out (docs/egress.md, .agents/docs/design/egress.md "Egress mode (b), as decided"): the host's firewall
// (wei-isolate) redirects the TCP connections of an isolated network's machines to a port of the daemon on the network's gateway
// address, and their DNS to another. The daemon here listens on both, finds the machine by the address a connection came from (the
// firewall has dropped what comes from an address that is not the card's), reads where the connection was going, and runs the
// path of the proxy's: the same policy, the same questions to a person, the same dial and the same relay.

// Default ports of the transparent way out: where the daemon listens on each gateway, and where the firewall redirects to.
const (
	DefaultTransparentPort    = 3129
	DefaultTransparentDNSPort = 5300
)

// gateway holds the sockets of one isolated network's gateway address.
type gateway struct {
	addr   netip.Addr
	cancel context.CancelFunc
	tcp    net.Listener
	dnsTCP net.Listener
	dnsUDP net.PacketConn
}

func (g *gateway) close() {
	g.cancel()
	_ = g.tcp.Close()
	_ = g.dnsTCP.Close()
	_ = g.dnsUDP.Close()
}

func (s *Service) transparentPorts() (conn, dns int) {
	conn, dns = s.o.TransparentPort, s.o.TransparentDNSPort
	if conn == 0 {
		conn = DefaultTransparentPort
	}
	if dns == 0 {
		dns = DefaultTransparentDNSPort
	}
	return conn, dns
}

// isTransparent says that a machine is served by the transparent way out.
func (s *Service) isTransparent(i MachineInfo) bool {
	return i.Via == provapi.EgressTransparent && s.cfg().Enabled
}

// transparentWhy says why this computer can't carry the transparent way out, or "" when it can: asked of the engine (the firewall
// program and the kernel), and kept for a little while, since a spec is validated at every request.
func (s *Service) transparentWhy(ctx context.Context) string {
	if s.o.Host == nil {
		return ""
	}
	s.mu.Lock()
	if !s.whyAt.IsZero() && s.now().Sub(s.whyAt) < 20*time.Second {
		w := s.why
		s.mu.Unlock()
		return w
	}
	s.mu.Unlock()
	actx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	w, fw, rw := s.o.Host.TransparentUnavailable(actx), s.o.Host.PeerFilterUnavailable(actx), s.o.Host.PeerRoutedUnavailable(actx)
	s.mu.Lock()
	s.why, s.filterWhy, s.routedWhy, s.whyAt = w, fw, rw, s.now()
	s.mu.Unlock()
	return w
}

// peerFilterWhy says why this computer can't filter the ports of an isolated network, or "" when it can (asked with the transparent way
// out's, and kept as long).
func (s *Service) peerFilterWhy(ctx context.Context) string {
	if s.o.Host == nil {
		return ""
	}
	s.transparentWhy(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.filterWhy
}

// peerRoutedWhy says why this computer can't route between the machines of an isolated network, or "" when it can (asked and kept as the others).
func (s *Service) peerRoutedWhy(ctx context.Context) string {
	if s.o.Host == nil {
		return ""
	}
	s.transparentWhy(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routedWhy
}

// syncGateways makes the listeners those of the gateways that have a running machine with the transparent way out: new ones are
// opened, and the ones nobody uses any more are closed. Called with s.mu not held.
func (s *Service) syncGateways(ctx context.Context, infos []MachineInfo) {
	want := map[netip.Addr]bool{}
	for _, i := range infos {
		if !s.isTransparent(i) || !i.Running {
			continue
		}
		if a, err := netip.ParseAddr(i.Gateway); err == nil {
			want[a] = true
		}
	}
	s.gwMu.Lock()
	defer s.gwMu.Unlock()
	if s.gwClosed {
		// A reconcile that began before Close: the listeners it would open are never closed, and Close waits for their goroutines.
		return
	}
	for a, g := range s.gateways {
		if !want[a] {
			g.close()
			delete(s.gateways, a)
		}
	}
	for a := range want {
		if s.gateways[a] != nil {
			continue
		}
		g, err := s.openGateway(ctx, a)
		if err != nil {
			s.log.Warn("egress: could not listen on the gateway of an isolated network", "gateway", a.String(), "error", err)
			s.gwErr[a] = err
			continue
		}
		delete(s.gwErr, a)
		s.gateways[a] = g
	}
}

// gatewayError is why the listeners of a gateway could not be opened, or nil.
func (s *Service) gatewayError(gw string) error {
	a, err := netip.ParseAddr(gw)
	if err != nil {
		return nil
	}
	s.gwMu.Lock()
	defer s.gwMu.Unlock()
	return s.gwErr[a]
}

func (s *Service) openGateway(ctx context.Context, a netip.Addr) (*gateway, error) {
	connPort, dnsPort := s.transparentPorts()
	lc := net.ListenConfig{Control: listenControl}
	gctx, cancel := context.WithCancel(ctx)
	g := &gateway{addr: a, cancel: cancel}
	var err error
	if g.tcp, err = lc.Listen(gctx, "tcp", netip.AddrPortFrom(a, uint16(connPort)).String()); err != nil {
		cancel()
		return nil, err
	}
	if g.dnsTCP, err = lc.Listen(gctx, "tcp", netip.AddrPortFrom(a, uint16(dnsPort)).String()); err != nil {
		cancel()
		_ = g.tcp.Close()
		return nil, err
	}
	pc, err := lc.ListenPacket(gctx, "udp", netip.AddrPortFrom(a, uint16(dnsPort)).String())
	if err != nil {
		cancel()
		_ = g.tcp.Close()
		_ = g.dnsTCP.Close()
		return nil, err
	}
	g.dnsUDP = pc
	s.wg.Add(3)
	go func() { defer s.wg.Done(); s.acceptTransparent(gctx, g) }()
	go func() { defer s.wg.Done(); s.acceptDNSTCP(gctx, g) }()
	go func() { defer s.wg.Done(); s.serveDNSUDP(gctx, g) }()
	return g, nil
}

// machineAt finds the machine that has the address on the gateway's network: the network says which environment (and the
// firewall has dropped what does not come from the card that has the address), the address says which machine.
func (s *Service) machineAt(gw, src netip.Addr) *machine {
	src = src.Unmap()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.machines {
		m.mu.Lock()
		i := m.info
		m.mu.Unlock()
		if !i.Running || !s.isTransparent(i) {
			continue
		}
		if g, err := netip.ParseAddr(i.Gateway); err != nil || g != gw {
			continue
		}
		if a, err := netip.ParseAddr(i.Address); err == nil && a == src {
			return m
		}
	}
	return nil
}

func (s *Service) acceptTransparent(ctx context.Context, g *gateway) {
	for {
		c, err := g.tcp.Accept()
		if err != nil {
			return
		}
		tc, ok := c.(*net.TCPConn)
		if !ok {
			_ = c.Close()
			continue
		}
		go s.handleTransparent(ctx, g, tc)
	}
}

// reset ends a connection so that the machine's program sees it refused (a reset, not a quiet close).
func reset(c *net.TCPConn) {
	_ = c.SetLinger(0)
	_ = c.Close()
}

func (s *Service) origDst(c *net.TCPConn) (netip.AddrPort, error) {
	if s.o.OrigDst != nil {
		return s.o.OrigDst(c)
	}
	return originalDst(c)
}

// handleTransparent is a redirected connection: where it was going is what the machine asked for, and the host decides.
func (s *Service) handleTransparent(ctx context.Context, g *gateway, c *net.TCPConn) {
	ra, ok := c.RemoteAddr().(*net.TCPAddr)
	if !ok {
		reset(c)
		return
	}
	m := s.machineAt(g.addr, ra.AddrPort().Addr())
	if m == nil {
		// Not a machine that has this way out: the firewall lets only the cards of such machines reach the gateway, so this is a
		// machine that stopped or changed a moment ago.
		s.log.Debug("egress: a connection to the gateway came from an address that is no machine's", "gateway", g.addr.String(), "from", ra.String())
		reset(c)
		return
	}
	od, err := s.origDst(c)
	if err != nil {
		m.add(&m.nBad)
		s.audit.Aggregate(Entry{Kind: LogRefuse, Env: m.env, Machine: m.name, Detail: "a connection to the gateway itself, not one that the firewall redirected: " + err.Error()})
		reset(c)
		return
	}
	if la, ok := c.LocalAddr().(*net.TCPAddr); ok && la.AddrPort() == od {
		// With connection tracking the kernel gives the connection's own destination when nothing redirected it: the program
		// connected to the gateway's port itself. The host does not dial itself.
		m.add(&m.nBad)
		s.audit.Aggregate(Entry{Kind: LogRefuse, Env: m.env, Machine: m.name, Detail: "a connection to the gateway itself, not one that the firewall redirected"})
		reset(c)
		return
	}
	tgt := dest.Target{Addr: od.Addr().Unmap(), Port: int(od.Port())}
	if tgt.Port == 0 {
		reset(c)
		return
	}
	// What is read ahead of the connection stays in br for the relay: the question about a bare address may read the machine's hello
	// to say what it is for (PeekName), and the relay still sends it on whole.
	br := bufio.NewReaderSize(c, 32<<10)
	adm, ref := s.admit(ctx, m, tgt, nil, api.EgressConnect, "tcp", func() string { return PeekName(br, c.SetReadDeadline) })
	if ref != nil {
		reset(c)
		return
	}
	defer adm.release()
	defer adm.conn.Close()
	defer func() { _ = c.Close() }()
	s.relay(m, c, br, adm, tgt, api.EgressConnect)
}

// ---- the machines that have the way out ----

// runTransparent makes sure the machine's agent has the route and the resolver of the way out, and keeps the machine's state
// meanwhile. The engine tells the agent when it brings the machine up; this is for the daemon that was restarted, an agent that
// was replaced, and a machine whose agent is too old to do it, which then stays down (never open) with the reason.
func (s *Service) runTransparent(ctx context.Context, m *machine) {
	backoff := time.Second
	for ctx.Err() == nil {
		m.mu.Lock()
		info := m.info
		m.mu.Unlock()
		why := s.transparentWhy(ctx)
		if why != "" {
			m.set("down", "the transparent way out is not available on this computer: "+why, nil)
			s.notify()
			if !sleep(ctx, 30*time.Second) {
				return
			}
			continue
		}
		if err := s.gatewayError(info.Gateway); err != nil {
			m.set("down", "the daemon could not listen on the gateway "+info.Gateway+": "+briefErr(err), nil)
			s.notify()
			if !sleep(ctx, 15*time.Second) {
				return
			}
			continue
		}
		actx, cancel := context.WithTimeout(ctx, 60*time.Second)
		st, err := s.o.Host.Transparent(actx, m.env, m.name)
		cancel()
		switch {
		case err == nil:
			routed := false
			var problem string
			if st != nil {
				for _, i := range st.Interfaces {
					routed = routed || i.Routed
					if i.Error != "" && problem == "" {
						problem = i.Error
					}
				}
			}
			if !routed {
				if problem == "" {
					problem = "the agent has not set the default route"
				}
				m.set("down", "the machine's route and resolver for the way out are not in place: "+problem, nil)
				s.notify()
				if !sleep(ctx, 15*time.Second) {
					return
				}
				continue
			}
			m.set("ok", "", nil)
			s.audit.Note(Entry{Kind: LogAttach, Env: m.env, Machine: m.name, Detail: "the transparent way out is in place"})
			s.notify()
			return // nothing to keep: the connections are accepted by the listeners, whichever machine they come from
		case errors.Is(err, host.ErrAgentTooOld):
			m.set("down", "update the agent in the machine: it can't set the route and resolver of the transparent way out (`wei up` updates it, or `wei update-agent`)", nil)
			backoff = 30 * time.Second
		default:
			if ctx.Err() != nil {
				return
			}
			m.set("away", "the agent of the machine can't be reached yet: "+briefErr(err), nil)
		}
		s.notify()
		if !sleep(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

var _ = strconv.Itoa
var _ sync.Mutex
