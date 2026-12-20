package egress

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// The resolver of the transparent way out (R3, docs/egress.md). The machines' resolver is the gateway address; every DNS
// request they send, to whatever server, is redirected here. It answers names that the policy allows (resolved on the host, with
// the host's resolver), asks a person about a name that no rule covers (the answer waits, up to the hold time: resolvers retry),
// and gives NXDOMAIN for a name that is denied. It answers A and AAAA, follows CNAME (the answer is flattened under the name
// that was asked), gives an empty answer to HTTPS, SVCB and CNAME queries, and refuses every other type: a name is a way out for
// a few bytes, and nothing here carries TXT or NULL to anyone.

const (
	dnsTTL        = 60 // seconds an answer may be kept (the host's resolver gives no TTL)
	dnsMaxQuery   = 512
	dnsRate       = 50  // lookups a second per machine
	dnsBurst      = 100 // and the most at once
	dnsInflight   = 32  // lookups of a machine that wait at once (a held one waits for a person)
	dnsMaxLabels  = 127
	dnsTCPIdle    = 10 * time.Second
	dnsUDPMaxSize = 512
	// A machine whose lookups are refused for the bucket dnsMuteAfter times within dnsMuteWindow is muted for dnsMuteFor.
	dnsMuteAfter  = 1000
	dnsMuteWindow = 10 * time.Second
	dnsMuteFor    = time.Minute
)

// dnsLimiter is a token bucket for the lookups of one machine.
type dnsLimiter struct {
	tokens float64
	at     time.Time
	// the mute: dnsMuteAfter refusals within dnsMuteWindow mute the machine's lookups until mutedUntil.
	refused    int
	windowAt   time.Time
	mutedUntil time.Time
}

// allowLookup takes a token of the machine's bucket. A machine that asks far more than the bucket gives, for a while, is muted for lookups for a
// minute (PROPOSED, .agents/docs/design/agent-resolver.md, "As built: phase 2"): the lookups it makes meanwhile are dropped without a token or a line each.
func (m *machine) allowLookup(now time.Time) bool {
	ok, muted := m.takeToken(now)
	if muted {
		m.svc.audit.Aggregate(Entry{Kind: LogLimit, Env: m.env, Machine: m.name, Proto: "dns", Detail: "this machine asked for names far faster than it may; its lookups are dropped for a minute"})
		return false
	}
	return ok
}

func (m *machine) takeToken(now time.Time) (ok, noted bool) {
	m.dnsMu.Lock()
	defer m.dnsMu.Unlock()
	l := &m.dnsLim
	if now.Before(l.mutedUntil) {
		return false, false
	}
	if l.at.IsZero() {
		l.tokens, l.at = dnsBurst, now
	}
	l.tokens = min(dnsBurst, l.tokens+now.Sub(l.at).Seconds()*dnsRate)
	l.at = now
	if l.tokens < 1 {
		// Too many refusals in a short time: a flood, not a program that was a little too quick.
		if now.Sub(l.windowAt) > dnsMuteWindow {
			l.windowAt, l.refused = now, 0
		}
		l.refused++
		if l.refused >= dnsMuteAfter {
			l.mutedUntil, l.refused = now.Add(dnsMuteFor), 0
			return false, true
		}
		return false, false
	}
	l.tokens--
	return true, false
}

func (s *Service) serveDNSUDP(ctx context.Context, g *gateway) {
	buf := make([]byte, 4096)
	for {
		n, from, err := g.dnsUDP.ReadFrom(buf)
		if err != nil {
			return
		}
		ua, ok := from.(*net.UDPAddr)
		if !ok {
			continue
		}
		q := append([]byte(nil), buf[:n]...)
		m := s.machineAt(g.addr, ua.AddrPort().Addr())
		if m == nil {
			continue
		}
		if !m.allowLookup(s.now()) {
			s.audit.Aggregate(Entry{Kind: LogLimit, Env: m.env, Machine: m.name, Detail: "too many lookups a second"})
			continue // dropped: a resolver retries, and a loop of queries gets nothing
		}
		go func() {
			if resp := s.answer(ctx, m, q, false); resp != nil {
				_, _ = g.dnsUDP.WriteTo(resp, from)
			}
		}()
	}
}

func (s *Service) acceptDNSTCP(ctx context.Context, g *gateway) {
	for {
		c, err := g.dnsTCP.Accept()
		if err != nil {
			return
		}
		go s.handleDNSTCP(ctx, g, c)
	}
}

func (s *Service) handleDNSTCP(ctx context.Context, g *gateway, c net.Conn) {
	defer c.Close()
	ta, ok := c.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return
	}
	m := s.machineAt(g.addr, ta.AddrPort().Addr())
	if m == nil {
		return
	}
	for {
		_ = c.SetReadDeadline(time.Now().Add(dnsTCPIdle))
		var l [2]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(l[:]))
		if n < 12 || n > 4096 {
			return
		}
		q := make([]byte, n)
		if _, err := io.ReadFull(c, q); err != nil {
			return
		}
		if !m.allowLookup(s.now()) {
			s.audit.Aggregate(Entry{Kind: LogLimit, Env: m.env, Machine: m.name, Detail: "too many lookups a second"})
			return
		}
		resp := s.answer(ctx, m, q, true)
		if resp == nil {
			return
		}
		_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		out := make([]byte, 2, 2+len(resp))
		binary.BigEndian.PutUint16(out, uint16(len(resp)))
		if _, err := c.Write(append(out, resp...)); err != nil {
			return
		}
	}
}

// answer is the reply to one DNS message of a machine, or nil for a message that gets none.
func (s *Service) answer(ctx context.Context, m *machine, msg []byte, tcp bool) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(msg)
	if err != nil || h.Response {
		return nil // not a query: nothing to say to it
	}
	reply := func(rcode dnsmessage.RCode, q *dnsmessage.Question, answers []dnsmessage.Resource) []byte {
		rh := dnsmessage.Header{ID: h.ID, Response: true, OpCode: h.OpCode, RecursionDesired: h.RecursionDesired, RecursionAvailable: true, RCode: rcode}
		b := dnsmessage.NewBuilder(make([]byte, 0, 512), rh)
		b.EnableCompression()
		if q != nil {
			if b.StartQuestions() != nil || b.Question(*q) != nil {
				return nil
			}
		}
		if len(answers) > 0 {
			if b.StartAnswers() != nil {
				return nil
			}
			for _, a := range answers {
				var err error
				switch body := a.Body.(type) {
				case *dnsmessage.AResource:
					err = b.AResource(a.Header, *body)
				case *dnsmessage.AAAAResource:
					err = b.AAAAResource(a.Header, *body)
				}
				if err != nil {
					return nil
				}
			}
		}
		out, err := b.Finish()
		if err != nil {
			return nil
		}
		if !tcp && len(out) > dnsUDPMaxSize {
			// Too many addresses for a UDP answer: they are cut, and the truncated bit says so (the resolver asks again over TCP).
			out = truncate(out, h)
		}
		return out
	}
	if h.OpCode != 0 {
		return reply(dnsmessage.RCodeNotImplemented, nil, nil)
	}
	qs, err := p.AllQuestions()
	if err != nil || len(qs) != 1 {
		return reply(dnsmessage.RCodeFormatError, nil, nil)
	}
	q := qs[0]
	if q.Class != dnsmessage.ClassINET {
		return reply(dnsmessage.RCodeRefused, &q, nil)
	}
	switch q.Type {
	case dnsmessage.TypeA, dnsmessage.TypeAAAA:
	case dnsmessage.TypeCNAME, dnsmessage.TypeHTTPS, dnsmessage.TypeSVCB:
		// Nothing of these is carried, but the name is judged all the same: asking for it is the first thing a program does.
	default:
		return reply(dnsmessage.RCodeRefused, &q, nil)
	}
	name := strings.TrimSuffix(strings.ToLower(q.Name.String()), ".")
	if strings.Count(name, ".") < 1 || len(name) > dest.MaxNameLen {
		// A name of one label would be looked up by the host with its own search domains, which mean nothing to the machine.
		return reply(dnsmessage.RCodeNameError, &q, nil)
	}
	var addrs []netip.Addr
	var rc dnsmessage.RCode
	if zoned, a, r := s.zoneLookup(ctx, m, name, q.Type); zoned {
		// The environment's own names: answered here, never looked up on the host, judged by no rule and never inspected.
		addrs, rc = a, r
	} else {
		if _, err := dest.CheckName(name); err != nil {
			return reply(dnsmessage.RCodeNameError, &q, nil)
		}
		if !m.takeLookup() {
			return reply(dnsmessage.RCodeRefused, &q, nil)
		}
		defer m.doneLookup()
		addrs, rc = s.lookup(ctx, m, name, q.Type)
	}
	if rc != dnsmessage.RCodeSuccess {
		return reply(rc, &q, nil)
	}
	var rs []dnsmessage.Resource
	for _, a := range addrs {
		hd := dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: dnsTTL}
		switch {
		case q.Type == dnsmessage.TypeA && a.Is4():
			hd.Type = dnsmessage.TypeA
			rs = append(rs, dnsmessage.Resource{Header: hd, Body: &dnsmessage.AResource{A: a.As4()}})
		case q.Type == dnsmessage.TypeAAAA && a.Is6():
			hd.Type = dnsmessage.TypeAAAA
			rs = append(rs, dnsmessage.Resource{Header: hd, Body: &dnsmessage.AAAAResource{AAAA: a.As16()}})
		}
	}
	return reply(dnsmessage.RCodeSuccess, &q, rs)
}

// truncate makes a UDP answer that fits: the question only, with the truncated bit.
func truncate(full []byte, h dnsmessage.Header) []byte {
	var p dnsmessage.Parser
	if _, err := p.Start(full); err != nil {
		return full[:12]
	}
	qs, _ := p.AllQuestions()
	rh := dnsmessage.Header{ID: h.ID, Response: true, OpCode: h.OpCode, RecursionDesired: h.RecursionDesired, RecursionAvailable: true, Truncated: true}
	b := dnsmessage.NewBuilder(make([]byte, 0, 512), rh)
	if b.StartQuestions() == nil {
		for _, q := range qs {
			_ = b.Question(q)
		}
	}
	out, err := b.Finish()
	if err != nil {
		return full[:12]
	}
	return out
}

// takeLookup limits how many lookups of a machine wait at once.
func (m *machine) takeLookup() bool {
	if m.dnsInflight.Add(1) > dnsInflight {
		m.dnsInflight.Add(-1)
		return false
	}
	return true
}

func (m *machine) doneLookup() { m.dnsInflight.Add(-1) }

var _ atomic.Int32

// lookup is the policy of a name (R3) and, when it is allowed, its resolution on the host. The answers are never an address that is
// always refused, so the machine does not learn a private address for a public name; every answer goes into the machine's ring of
// lookups, which names the connections to those addresses afterwards.
func (s *Service) lookup(ctx context.Context, m *machine, name string, qtype dnsmessage.Type) ([]netip.Addr, dnsmessage.RCode) {
	r := s.lookupWhy(ctx, m, name, qtype)
	return r.addrs, r.rc
}

// lookupResult is the answer of a lookup, and why it is what it is (the extended error that a machine's resolver carries on).
type lookupResult struct {
	addrs []netip.Addr
	rc    dnsmessage.RCode
	ede   int
	why   string
}

func (s *Service) lookupWhy(ctx context.Context, m *machine, name string, qtype dnsmessage.Type) lookupResult {
	tgt := dest.Target{Name: name}
	q := s.query(m, tgt)
	q.Lookup = true
	verdict, ref := s.judge(ctx, m, q, nil, "dns", nil)
	if ref != nil {
		switch {
		case ref.gone:
			return lookupResult{rc: dnsmessage.RCodeServerFailure, ede: api.ResolverEDEOther, why: "wei: the lookup was given up"}
		case ref.code == api.EgressCodeTimeout:
			// nobody answered: a temporary failure, the program may try again
			return lookupResult{rc: dnsmessage.RCodeServerFailure, ede: api.ResolverEDEOther, why: "wei: nobody answered the question about this name in time"}
		case ref.code == api.EgressCodeLimit:
			if ref.budget {
				return lookupResult{rc: dnsmessage.RCodeRefused, ede: api.ResolverEDEProhibited, why: "wei: " + ref.why}
			}
			return lookupResult{rc: dnsmessage.RCodeRefused, ede: api.ResolverEDEProhibited, why: "wei: too many questions about names are open"}
		}
		return lookupResult{rc: dnsmessage.RCodeNameError, ede: api.ResolverEDEBlocked, why: "wei: " + ref.why}
	}
	for _, r := range verdict.Allow {
		s.policy.Hit(r.ID)
	}
	if qtype != dnsmessage.TypeA && qtype != dnsmessage.TypeAAAA {
		return lookupResult{rc: dnsmessage.RCodeSuccess} // allowed, and nothing to carry
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	all, err := s.dialer.resolve(rctx, name)
	if err != nil {
		var de *net.DNSError
		if errors.As(err, &de) && de.IsNotFound {
			return lookupResult{rc: dnsmessage.RCodeNameError}
		}
		return lookupResult{rc: dnsmessage.RCodeServerFailure, ede: api.ResolverEDENetwork, why: "wei: the host could not look the name up"}
	}
	var kept []netip.Addr
	dropped := ""
	for _, a := range all {
		a = a.Unmap()
		if why := s.dialer.Refuser.Check(a); why != "" {
			dropped = a.String() + " is " + why
			continue
		}
		if !contains(kept, a) {
			kept = append(kept, a)
		}
	}
	if len(kept) == 0 && dropped != "" {
		m.add(&m.nRefused)
		s.audit.Aggregate(Entry{Kind: LogRefuse, Env: m.env, Machine: m.name, Destination: name, Proto: "dns", Detail: name + " resolves to an address that is never reachable (" + dropped + ")"})
		return lookupResult{rc: dnsmessage.RCodeNameError, ede: api.ResolverEDEBlocked, why: "wei: the name resolves to an address that is never reachable"}
	}
	// The ring gets the addresses of both families, whichever type was asked: a connection can be to either.
	s.names.Record(m.env, m.name, name, kept)
	var out []netip.Addr
	for _, a := range kept {
		if qtype == dnsmessage.TypeA && a.Is4() || qtype == dnsmessage.TypeAAAA && a.Is6() {
			out = append(out, a)
		}
	}
	return lookupResult{addrs: out, rc: dnsmessage.RCodeSuccess}
}

func contains(l []netip.Addr, a netip.Addr) bool {
	for _, x := range l {
		if x == a {
			return true
		}
	}
	return false
}

var _ = fmt.Sprintf
