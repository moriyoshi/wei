package guest

import (
	"encoding/binary"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// The DNS server of the agent's resolver (api/resolver.go, .agents/docs/design/agent-resolver.md). It parses and builds the
// messages by hand: a query is at most 512 bytes with one question, and the answers are a few records, so the code is small
// and every limit is in plain sight. Nothing in a message is believed past its length: a name is read label by label with
// no compression pointer, and everything that is not a plain query is refused or dropped.
//
// What it answers:
//
//   - a name of the environment's zone, from the records the host pushed (A, AAAA; the empty answer for CNAME, HTTPS, SVCB,
//     SRV and TXT; the zone's SOA, whose serial is the records' generation, which shows in `dig SOA`);
//   - localhost and *.localhost, and the probe's name;
//   - every other name, in mode "all" (an isolated machine): a question for the host over the control session (resolver_forward.go), whose
//     answer is built into the reply: the rcode, the addresses and the extended error are the host's. A name that cannot be looked up at all
//     (one label, a character a name does not have) is NXDOMAIN here and goes nowhere. In mode "zone" (the system routes only the zone
//     here, so a question for another name is a mistake) it is REFUSED.
//
// NXDOMAIN, not REFUSED, because every library takes it at once (glibc, musl, Go and resolved say "not found" after two
// queries; REFUSED makes glibc ask four times and musl wait five seconds, measured in phase 0).

const (
	dnsMaxMessage = 512  // a query is at most this many bytes, over TCP too
	dnsUDPPlain   = 512  // the largest UDP answer to a query without OPT
	dnsUDPEDNS    = 1232 // the largest UDP answer to a query with OPT (the 2020 flag-day size)
	dnsTCPConns   = 8
	dnsTCPIdle    = 10 * time.Second
	dnsBucketRate = 1000.0 // questions a second, in the agent only
	dnsBucketMax  = 2000.0
	dnsSOATTL     = 5

	typeA, typeNS, typeCNAME, typeSOA, typePTR, typeTXT, typeAAAA, typeSRV, typeOPT, typeSVCB, typeHTTPS = 1, 2, 5, 6, 12, 16, 28, 33, 41, 64, 65
	classIN                                                                                              = 1

	rcodeNoError, rcodeFormErr, rcodeServFail, rcodeNXDomain, rcodeNotImp, rcodeRefused = 0, 1, 2, 3, 4, 5
)

// maxEDEText is the longest text of an extended error the reply carries.
const maxEDEText = 160

// resRec is one record of the table.
type resRec struct {
	name    string
	subtree bool
	v4, v6  []netip.Addr
	ttl     uint32
}

// resTable is a snapshot of what the resolver answers from: it is never changed after it is made, and replaced whole.
type resTable struct {
	mode, zone, outward string
	generation          uint64
	recs                map[string]*resRec
	// rev is the addresses of the records and the names that answer a PTR question for them (resolver_ptr.go).
	rev map[netip.Addr][]string
}

// newResTable makes the table of a validated configuration, with the local records (name -> addresses) added; a pushed record of a local
// name loses to the local one (a relay's name is the agent's to answer).
func newResTable(c api.ResolverConfig, local map[string][]netip.Addr) *resTable {
	t := &resTable{mode: c.Mode, zone: c.Zone, outward: c.Outward, generation: c.Generation, recs: map[string]*resRec{}, rev: reverseTable(c)}
	for _, r := range c.Records {
		ttl := r.TTL
		if ttl <= 0 {
			ttl = api.ResolverTTL
		}
		rec := &resRec{name: r.Name, subtree: r.Subtree, ttl: uint32(ttl)}
		for _, s := range r.Addrs {
			a, err := netip.ParseAddr(s)
			if err != nil {
				continue
			}
			if a.Is4() && len(rec.v4) < api.MaxResolverAnswer {
				rec.v4 = append(rec.v4, a)
			} else if a.Is6() && len(rec.v6) < api.MaxResolverAnswer {
				rec.v6 = append(rec.v6, a)
			}
		}
		t.recs[r.Name] = rec
	}
	for name, addrs := range local {
		rec := &resRec{name: name, ttl: api.ResolverTTL}
		for _, a := range addrs {
			if a.Is4() {
				rec.v4 = append(rec.v4, a)
			} else {
				rec.v6 = append(rec.v6, a)
			}
		}
		t.recs[name] = rec
	}
	return t
}

// find returns the record that answers a name: the name's own, or the nearest one above it that owns its subdomains. The zone's apex
// exists and has no addresses (found true, rec nil).
func (t *resTable) find(name string) (rec *resRec, found bool) {
	if name == t.zone {
		return nil, true
	}
	if r := t.recs[name]; r != nil {
		return r, true
	}
	for n := name; ; {
		i := strings.IndexByte(n, '.')
		if i < 0 {
			return nil, false
		}
		n = n[i+1:]
		if r := t.recs[n]; r != nil && r.subtree {
			return r, true
		}
		if n == t.zone {
			return nil, false
		}
	}
}

// resCounters are the counters of the status.
type resCounters struct {
	zone, outward, dropped, malformed, refusedType, foreign atomic.Uint64
	forwarded, coalesced, away, held                        atomic.Uint64
	ptr, displaced                                          atomic.Uint64
}

func (c *resCounters) snapshot() api.ResolverCounters {
	return api.ResolverCounters{ZoneAnswered: c.zone.Load(), Outward: c.outward.Load(), DroppedRate: c.dropped.Load(), Malformed: c.malformed.Load(),
		RefusedType: c.refusedType.Load(), ForeignSource: c.foreign.Load(), Forwarded: c.forwarded.Load(), Coalesced: c.coalesced.Load(),
		DaemonAway: c.away.Load(), Held: c.held.Load(), PTRAnswered: c.ptr.Load(), Displaced: c.displaced.Load()}
}

// dnsEngine answers messages. It holds no sockets.
type dnsEngine struct {
	table atomic.Pointer[resTable]
	ctr   resCounters
	now   func() time.Time
	// fwd takes the questions about names outside the zone (nil: there is no host to ask, and they are answered SERVFAIL).
	fwd outwardAsker

	mu     sync.Mutex
	tokens float64
	at     time.Time
}

func newDNSEngine(now func() time.Time) *dnsEngine {
	if now == nil {
		now = time.Now
	}
	return &dnsEngine{now: now}
}

func (e *dnsEngine) allow() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.now()
	if e.at.IsZero() {
		e.tokens, e.at = dnsBucketMax, t
	}
	e.tokens = min(dnsBucketMax, e.tokens+t.Sub(e.at).Seconds()*dnsBucketRate)
	e.at = t
	if e.tokens < 1 {
		return false
	}
	e.tokens--
	return true
}

// question is a parsed query.
type question struct {
	id      uint16
	rd      bool
	raw     []byte // the question section as received (echoed: a client may randomise the case of the name)
	name    string // lower case, no final dot; "" is the root
	qtype   uint16
	qclass  uint16
	opt     bool
	optSize int
	optVer  int
}

// parseQuery reads a query message. A nil result with a non-nil reply is the answer to send (FORMERR, NOTIMP); both nil: drop it.
func parseQuery(msg []byte) (q *question, reply []byte) {
	if len(msg) < 12 {
		return nil, nil
	}
	id := binary.BigEndian.Uint16(msg[0:2])
	flags := binary.BigEndian.Uint16(msg[2:4])
	if flags&0x8000 != 0 {
		return nil, nil // a response: never answered (no loops)
	}
	bare := func(rcode int) []byte {
		out := make([]byte, 12)
		binary.BigEndian.PutUint16(out[0:2], id)
		binary.BigEndian.PutUint16(out[2:4], 0x8000|(flags&0x7800)|(flags&0x0100)|0x0080|uint16(rcode))
		return out
	}
	if len(msg) > dnsMaxMessage {
		return nil, bare(rcodeFormErr)
	}
	if op := (flags >> 11) & 0xF; op != 0 {
		return nil, bare(rcodeNotImp)
	}
	qd, an, ns, ar := binary.BigEndian.Uint16(msg[4:6]), binary.BigEndian.Uint16(msg[6:8]), binary.BigEndian.Uint16(msg[8:10]), binary.BigEndian.Uint16(msg[10:12])
	if qd != 1 || an != 0 || ns != 0 || ar > 1 {
		return nil, bare(rcodeFormErr)
	}
	i := 12
	var name []byte
	labels := 0
	for {
		if i >= len(msg) {
			return nil, bare(rcodeFormErr)
		}
		l := int(msg[i])
		if l == 0 {
			i++
			break
		}
		if l&0xC0 != 0 || l > 63 { // a compression pointer (or a reserved label type) in a question
			return nil, bare(rcodeFormErr)
		}
		if i+1+l > len(msg) {
			return nil, bare(rcodeFormErr)
		}
		labels++
		if labels > 127 || len(name)+l+1 > 254 {
			return nil, bare(rcodeFormErr)
		}
		for _, c := range msg[i+1 : i+1+l] {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return nil, bare(rcodeFormErr)
			}
			name = append(name, c)
		}
		name = append(name, '.')
		i += 1 + l
	}
	if i+4 > len(msg) {
		return nil, bare(rcodeFormErr)
	}
	q = &question{id: id, rd: flags&0x0100 != 0, raw: msg[12 : i+4]}
	if len(name) > 0 {
		q.name = string(name[:len(name)-1])
	}
	q.qtype, q.qclass = binary.BigEndian.Uint16(msg[i:]), binary.BigEndian.Uint16(msg[i+2:])
	i += 4
	if ar == 1 {
		// one OPT: the root name, type 41, the UDP size in the class, the version in the TTL, then options (ignored)
		if i+11 > len(msg) || msg[i] != 0 || binary.BigEndian.Uint16(msg[i+1:]) != typeOPT {
			return nil, bare(rcodeFormErr)
		}
		rdlen := int(binary.BigEndian.Uint16(msg[i+9:]))
		if i+11+rdlen != len(msg) {
			return nil, bare(rcodeFormErr)
		}
		q.opt = true
		q.optSize = int(binary.BigEndian.Uint16(msg[i+3:]))
		q.optVer = int(msg[i+6])
	} else if i != len(msg) {
		return nil, bare(rcodeFormErr)
	}
	return q, nil
}

// reply is an answer under construction.
type reply struct {
	q       *question
	rcode   int
	aa      bool
	answers [][]byte
	soa     []byte
	ede     string // the text of an extended error, when the query had OPT
	edeCode int    // its code (RFC 8914)
	extRC   int    // the upper bits of an extended rcode (BADVERS)
}

func appendName(b []byte, name string) []byte {
	if name == "" {
		return append(b, 0)
	}
	for _, l := range strings.Split(name, ".") {
		b = append(b, byte(len(l)))
		b = append(b, l...)
	}
	return append(b, 0)
}

// rr is a resource record whose owner is the question's name (a pointer to offset 12).
func rr(typ uint16, ttl uint32, rdata []byte) []byte {
	b := []byte{0xC0, 0x0C, 0, 0, 0, classIN, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(b[2:], typ)
	binary.BigEndian.PutUint32(b[6:], ttl)
	binary.BigEndian.PutUint16(b[10:], uint16(len(rdata)))
	return append(b, rdata...)
}

// soaRR is the SOA of a zone with its own owner name, as the authority of a negative answer: the serial is the records' generation, and every time is
// five seconds, so a negative answer is never kept long (the minimum is what a resolver keeps one for). An empty zone is the root.
func soaRR(zone string, serial uint32) []byte {
	b := appendName(nil, zone)
	hdr := make([]byte, 10)
	binary.BigEndian.PutUint16(hdr[0:], typeSOA)
	binary.BigEndian.PutUint16(hdr[2:], classIN)
	binary.BigEndian.PutUint32(hdr[4:], dnsSOATTL)
	rd := soaRDATA(zone, serial)
	binary.BigEndian.PutUint16(hdr[8:], uint16(len(rd)))
	return append(append(b, hdr...), rd...)
}

// build makes the message. max is the most bytes of a UDP answer (0: no limit, TCP); a message that does not fit is the question alone with TC.
func (r *reply) build(max int) []byte {
	q := r.q
	opt := q.opt || r.extRC != 0
	var optRR []byte
	if opt {
		optRR = []byte{0, 0, typeOPT, 0, 0, 0, 0, 0, 0, 0, 0}
		binary.BigEndian.PutUint16(optRR[3:], dnsUDPEDNS)
		optRR[5] = byte(r.extRC)
		var rd []byte
		if r.ede != "" {
			rd = make([]byte, 6, 6+len(r.ede))
			binary.BigEndian.PutUint16(rd[0:], 15) // option: extended DNS error (RFC 8914)
			binary.BigEndian.PutUint16(rd[2:], uint16(2+len(r.ede)))
			binary.BigEndian.PutUint16(rd[4:], uint16(r.edeCode))
			rd = append(rd, r.ede...)
		}
		binary.BigEndian.PutUint16(optRR[9:], uint16(len(rd)))
		optRR = append(optRR, rd...)
	}
	flags := uint16(0x8000) | 0x0080 // QR, RA
	if q.rd {
		flags |= 0x0100
	}
	if r.aa {
		flags |= 0x0400
	}
	flags |= uint16(r.rcode & 0xF)
	build := func(answers [][]byte, soa []byte, tc bool) []byte {
		f := flags
		if tc {
			f |= 0x0200
		}
		out := make([]byte, 12, 128)
		binary.BigEndian.PutUint16(out[0:], q.id)
		binary.BigEndian.PutUint16(out[2:], f)
		binary.BigEndian.PutUint16(out[4:], 1)
		binary.BigEndian.PutUint16(out[6:], uint16(len(answers)))
		ns := 0
		if soa != nil {
			ns = 1
		}
		binary.BigEndian.PutUint16(out[8:], uint16(ns))
		ar := 0
		if opt {
			ar = 1
		}
		binary.BigEndian.PutUint16(out[10:], uint16(ar))
		out = append(out, q.raw...)
		for _, a := range answers {
			out = append(out, a...)
		}
		if soa != nil {
			out = append(out, soa...)
		}
		return append(out, optRR...)
	}
	out := build(r.answers, r.soa, false)
	if max > 0 && len(out) > max && len(r.answers) == 0 && r.soa != nil {
		// A negative answer keeps its rcode and loses its SOA before it is cut: a library that is told "truncated" asks again over TCP, and
		// musl before 1.2.4 does not.
		out = build(nil, nil, false)
	}
	if max > 0 && len(out) > max {
		out = build(nil, nil, true)
	}
	return out
}

// udpLimit is the most bytes of the UDP answer to a query.
func (q *question) udpLimit() int {
	if !q.opt {
		return dnsUDPPlain
	}
	return min(max(q.optSize, dnsUDPPlain), dnsUDPEDNS)
}

func localhostAddrs(name string) bool {
	return name == "localhost" || strings.HasSuffix(name, ".localhost")
}

// pendingAnswer is a message that needs the host: the reply is made once it has answered.
type pendingAnswer struct {
	r     *reply
	limit int
	name  string
	qtype uint16
	gen   uint32 // the serial of the SOA of a negative answer
}

// answer is the reply to one message from a source address that was checked. tcp says the answer is not cut to the UDP size. (nil, false) is
// no answer, (nil, true) a message that is dropped by a rate limit (a TCP connection is closed then). It waits for the host when the question is
// about a name outside the zone; the UDP server calls begin and finish apart, so that a datagram that waits does not hold the others.
func (e *dnsEngine) answer(msg []byte, tcp bool) (out []byte, limited bool) {
	out, limited, p := e.begin(msg, tcp)
	if p != nil {
		return e.finish(p)
	}
	return out, limited
}

// begin parses a message and answers it when it can without the host. A non-nil pendingAnswer is a question for the host: finish gives its reply.
func (e *dnsEngine) begin(msg []byte, tcp bool) (out []byte, limited bool, p *pendingAnswer) {
	q, bare := parseQuery(msg)
	if q == nil {
		if bare != nil || len(msg) >= 12 {
			e.ctr.malformed.Add(1)
		}
		return bare, false, nil
	}
	if !e.allow() {
		e.ctr.dropped.Add(1)
		return nil, true, nil
	}
	r := &reply{q: q, aa: false}
	limit := q.udpLimit()
	if tcp {
		limit = 0
	}
	if q.qclass != classIN {
		r.rcode = rcodeRefused
		e.ctr.refusedType.Add(1)
		return r.build(limit), false, nil
	}
	if q.opt && q.optVer > 0 {
		r.rcode, r.extRC = rcodeNoError, 1 // BADVERS is rcode 16: the low four bits are 0, the upper eight 1
		return r.build(limit), false, nil
	}
	t := e.table.Load()
	if t == nil {
		r.rcode = rcodeRefused
		return r.build(limit), false, nil
	}
	if fq := e.resolve(t, r); fq {
		return nil, false, &pendingAnswer{r: r, limit: limit, name: q.name, qtype: q.qtype, gen: uint32(t.generation)}
	}
	return r.build(limit), false, nil
}

// finish asks the host and makes the reply.
func (e *dnsEngine) finish(p *pendingAnswer) (out []byte, limited bool) {
	var res outwardResult
	if e.fwd == nil {
		e.ctr.away.Add(1)
		res = outwardResult{ans: failAnswer(fwdAwayText)}
	} else {
		res = e.fwd.ask(p.name, p.qtype)
	}
	if res.dropped {
		return nil, true
	}
	e.fill(p.r, res.ans, p.qtype, p.gen)
	return p.r.build(p.limit), false
}

// fill makes the host's answer the reply: the rcode, the addresses of the family that was asked for, the extended error, and the SOA of the root
// that keeps a negative answer from being kept for long.
func (e *dnsEngine) fill(r *reply, a api.ResolverAnswer, qtype uint16, gen uint32) {
	switch a.RCode {
	case api.ResolverRCodeOK:
		r.rcode = rcodeNoError
	case api.ResolverRCodeNXDomain:
		r.rcode = rcodeNXDomain
	case api.ResolverRCodeRefused:
		r.rcode = rcodeRefused
	default:
		r.rcode = rcodeServFail
	}
	if a.RCode != api.ResolverRCodeServFail && a.RCode != api.ResolverRCodeRefused {
		r.soa = soaRR("", gen)
	}
	if a.RCode == api.ResolverRCodeOK {
		n := 0
		for _, s := range a.Addrs {
			ad, err := netip.ParseAddr(s)
			if err != nil || n >= api.MaxResolverAnswer {
				continue
			}
			switch {
			case qtype == typeA && ad.Is4():
				b := ad.As4()
				r.answers = append(r.answers, rr(typeA, outwardTTL, b[:]))
			case qtype == typeAAAA && ad.Is6() && !ad.Is4In6():
				b := ad.As16()
				r.answers = append(r.answers, rr(typeAAAA, outwardTTL, b[:]))
			default:
				continue
			}
			n++
		}
		if len(r.answers) == 0 {
			r.soa = soaRR("", gen)
		}
	}
	if a.EDE != 0 || a.Why != "" {
		r.edeCode, r.ede = a.EDE, a.Why
		if len(r.ede) > maxEDEText {
			r.ede = r.ede[:maxEDEText]
		}
	}
}

// outwardTTL is the time to live of an address the host resolved (the host's resolver gives none: its own flat 60 seconds).
const outwardTTL = 60

// zoneish says whether a name is the route (wei.internal) or under it.
func inRoute(name string) bool {
	return name == api.ResolverRoute || strings.HasSuffix(name, "."+api.ResolverRoute)
}

// resolve fills the reply from the table, or says (true) that the question is for the host.
func (e *dnsEngine) resolve(t *resTable, r *reply) (forward bool) {
	q := r.q
	name := q.name
	switch {
	case localhostAddrs(name):
		e.ctr.zone.Add(1)
		r.aa = true
		switch q.qtype {
		case typeA:
			r.answers = append(r.answers, rr(typeA, api.ResolverTTL, net.IPv4(127, 0, 0, 1).To4()))
		case typeAAAA:
			r.answers = append(r.answers, rr(typeAAAA, api.ResolverTTL, net.IPv6loopback))
		case typeCNAME, typeHTTPS, typeSVCB, typeSRV, typeTXT:
		default:
			e.refuseType(r)
		}
	case name == t.zone || strings.HasSuffix(name, "."+t.zone):
		e.zoneAnswer(t, r)
	case e.ptrAnswer(t, r):
		// the reverse name of an address of the environment's machines: answered here, whatever the mode
	case inRoute(name):
		// another environment's zone, or the route itself: a name that does not exist here
		r.rcode = rcodeNXDomain
		r.aa = true
		r.soa = soaRR("", uint32(t.generation))
		e.ctr.zone.Add(1)
	default:
		return e.outward(t, r)
	}
	return false
}

func (e *dnsEngine) refuseType(r *reply) {
	r.rcode = rcodeRefused
	r.answers, r.soa = nil, nil
	e.ctr.refusedType.Add(1)
}

// zoneAnswer answers a name of the zone.
func (e *dnsEngine) zoneAnswer(t *resTable, r *reply) {
	q := r.q
	r.aa = true
	e.ctr.zone.Add(1)
	rec, found := t.find(q.name)
	apex := q.name == t.zone
	negative := func() { r.soa = soaRR(t.zone, uint32(t.generation)) }
	switch q.qtype {
	case typeA, typeAAAA:
		if !found {
			r.rcode = rcodeNXDomain
			negative()
			return
		}
		if rec == nil {
			negative()
			return
		}
		ttl := rec.ttl
		if q.qtype == typeA {
			for _, a := range rec.v4 {
				b := a.As4()
				r.answers = append(r.answers, rr(typeA, ttl, b[:]))
			}
		} else {
			for _, a := range rec.v6 {
				b := a.As16()
				r.answers = append(r.answers, rr(typeAAAA, ttl, b[:]))
			}
		}
		if len(r.answers) == 0 {
			negative()
		}
	case typeCNAME, typeHTTPS, typeSVCB, typeSRV, typeTXT:
		if !found {
			r.rcode = rcodeNXDomain
		}
		negative()
	case typeSOA:
		switch {
		case apex:
			r.answers = append(r.answers, rr(typeSOA, dnsSOATTL, soaRDATA(t.zone, uint32(t.generation))))
		case !found:
			r.rcode = rcodeNXDomain
			negative()
		default:
			negative()
		}
	case typePTR:
		r.rcode = rcodeNXDomain
		negative()
	default:
		e.refuseType(r)
	}
}

// soaRDATA is the data of the zone's SOA record.
func soaRDATA(zone string, serial uint32) []byte {
	var rd []byte
	if zone == "" {
		rd = appendName(rd, "")
		rd = appendName(rd, "")
	} else {
		rd = appendName(rd, zone)
		rd = appendName(rd, "hostmaster."+zone)
	}
	tail := make([]byte, 20)
	binary.BigEndian.PutUint32(tail[0:], serial)
	for i := 4; i < 20; i += 4 {
		binary.BigEndian.PutUint32(tail[i:], dnsSOATTL)
	}
	return append(rd, tail...)
}

// outward takes a name outside the zone. It is answered here only when it can't be looked up at all: a name of one label (the host would look
// it up with its own search domains, which mean nothing to the machine), one with a character or a shape a name that is looked up does not
// have, or a type number that is none. Everything else, whatever its type, is a question for the host (true): its table of types decides, so that a
// tunnel through TXT is seen and audited by the host.
func (e *dnsEngine) outward(t *resTable, r *reply) (forward bool) {
	q := r.q
	if t.mode != api.ResolverModeAll {
		r.rcode = rcodeRefused
		e.ctr.refusedType.Add(1)
		return false
	}
	if q.qtype == 0 {
		e.refuseType(r)
		return false
	}
	e.ctr.outward.Add(1)
	if !strings.Contains(q.name, ".") || !lookedUp(q.name) {
		r.rcode = rcodeNXDomain
		r.soa = soaRR("", uint32(t.generation))
		return false
	}
	return true
}

// lookedUp says whether a name is one the host looks up (the host's own check, repeated here to spare the channel).
func lookedUp(name string) bool {
	_, err := dest.CheckName(name)
	return err == nil
}

// ---- sockets ----

// ownAddrs caches the machine's own addresses for the source check.
type ownAddrs struct {
	mu   sync.Mutex
	at   time.Time
	list map[netip.Addr]bool
	now  func() time.Time
	// get lists the interface addresses (a seam of the tests).
	get func() ([]net.Addr, error)
}

// reset forgets the list: an interface was made or removed (the agent's link), and the next question looks at the machine again.
func (o *ownAddrs) reset() {
	o.mu.Lock()
	o.list = nil
	o.mu.Unlock()
}

func (o *ownAddrs) has(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLoopback() {
		return true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now
	if o.now != nil {
		now = o.now
	}
	if o.list == nil || now().Sub(o.at) > 5*time.Second {
		get := net.InterfaceAddrs
		if o.get != nil {
			get = o.get
		}
		o.list = map[netip.Addr]bool{}
		if as, err := get(); err == nil {
			for _, x := range as {
				if p, err := netip.ParsePrefix(x.String()); err == nil {
					o.list[p.Addr().Unmap()] = true
				} else if ip, ok := x.(*net.IPAddr); ok {
					if n, ok := netip.AddrFromSlice(ip.IP); ok {
						o.list[n.Unmap()] = true
					}
				}
			}
		}
		o.at = now()
	}
	return o.list[a]
}

// dnsServer is the sockets of the resolver on one address.
type dnsServer struct {
	eng  *dnsEngine
	own  *ownAddrs
	udp  net.PacketConn
	tcp  net.Listener
	wg   sync.WaitGroup
	conn atomic.Int32
	done chan struct{}
}

// listenTCP is net.Listen; a test replaces it to make the second bind of startDNS fail.
var listenTCP = net.Listen

// startDNS listens on addr (host:port) over UDP and TCP, and serves until stop. With port 0 (a test, the fake guest) the system chooses the
// UDP port and the TCP socket must then get the same one; another socket of the machine (an outgoing connection) may hold that number over TCP,
// so a port 0 tries again with another number. A port that was asked for is not retried: it is in use, and the caller says so.
func startDNS(eng *dnsEngine, addr string, own *ownAddrs) (*dnsServer, error) {
	tries := 1
	if _, port, err := net.SplitHostPort(addr); err == nil && port == "0" {
		tries = 20
	}
	var udp net.PacketConn
	var tcp net.Listener
	for i := 0; ; i++ {
		var err error
		if udp, err = net.ListenPacket("udp", addr); err != nil {
			return nil, err
		}
		// The same port over TCP.
		if tcp, err = listenTCP("tcp", udp.LocalAddr().String()); err == nil {
			break
		}
		_ = udp.Close()
		if i+1 >= tries {
			return nil, err
		}
	}
	s := &dnsServer{eng: eng, own: own, udp: udp, tcp: tcp, done: make(chan struct{})}
	s.wg.Add(2)
	go func() { defer s.wg.Done(); s.serveUDP() }()
	go func() { defer s.wg.Done(); s.serveTCP() }()
	return s, nil
}

// addr is the address the server is on.
func (s *dnsServer) addr() string { return s.udp.LocalAddr().String() }

func (s *dnsServer) stop() {
	close(s.done)
	_ = s.udp.Close()
	_ = s.tcp.Close()
	s.wg.Wait()
}

func (s *dnsServer) fromHere(a net.Addr) bool {
	var ap netip.AddrPort
	switch v := a.(type) {
	case *net.UDPAddr:
		ap = v.AddrPort()
	case *net.TCPAddr:
		ap = v.AddrPort()
	default:
		return false
	}
	if s.own.has(ap.Addr()) {
		return true
	}
	// A frame from the bridge for 127.0.0.57 that route_localnet let through: not answered, so that a peer can't use this resolver.
	s.eng.ctr.foreign.Add(1)
	return false
}

func (s *dnsServer) serveUDP() {
	buf := make([]byte, 2048)
	for {
		n, from, err := s.udp.ReadFrom(buf)
		if err != nil {
			select {
			case <-s.done:
				return
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		if !s.fromHere(from) {
			continue
		}
		out, _, p := s.eng.begin(buf[:n], false)
		if p != nil {
			// A question for the host waits for it, which may be for minutes (a person is asked): the datagrams after it do not.
			// (Not counted in the server's wait group: stopping the server must not wait for a person.)
			msg := p
			go func() {
				if out, _ := s.eng.finish(msg); out != nil {
					_, _ = s.udp.WriteTo(out, from)
				}
			}()
			continue
		}
		if out != nil {
			_, _ = s.udp.WriteTo(out, from)
		}
	}
}

func (s *dnsServer) serveTCP() {
	for {
		c, err := s.tcp.Accept()
		if err != nil {
			return
		}
		if !s.fromHere(c.RemoteAddr()) {
			_ = c.Close()
			continue
		}
		if s.conn.Add(1) > dnsTCPConns {
			s.conn.Add(-1)
			_ = c.Close()
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.conn.Add(-1)
			s.handleTCP(c)
		}()
	}
}

func (s *dnsServer) handleTCP(c net.Conn) {
	defer c.Close()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-s.done:
			_ = c.Close()
		case <-stop:
		}
	}()
	for {
		_ = c.SetReadDeadline(time.Now().Add(dnsTCPIdle))
		var l [2]byte
		if _, err := readFull(c, l[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(l[:]))
		if n < 12 || n > dnsMaxMessage {
			s.eng.ctr.malformed.Add(1)
			return
		}
		msg := make([]byte, n)
		if _, err := readFull(c, msg); err != nil {
			return
		}
		out, limited, p := s.eng.begin(msg, true)
		if p != nil {
			// Waiting for the host (for a person, maybe): the connection is closed when the server stops, and the wait is left behind.
			type result struct {
				out     []byte
				limited bool
			}
			ch := make(chan result, 1)
			go func() { o, l := s.eng.finish(p); ch <- result{o, l} }()
			select {
			case r := <-ch:
				out, limited = r.out, r.limited
			case <-s.done:
				return
			}
		}
		if limited || out == nil {
			return
		}
		_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		w := make([]byte, 2, 2+len(out))
		binary.BigEndian.PutUint16(w, uint16(len(out)))
		if _, err := c.Write(append(w, out...)); err != nil {
			return
		}
	}
}

func readFull(c net.Conn, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := c.Read(b[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
