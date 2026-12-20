package guest

import (
	"net/netip"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Reverse names (PTR) for the addresses of the environment's own machines (.agents/docs/design/agent-resolver.md, question 13, phase 4): a program such as
// sshd logs by name, and a machine that asks who 10.99.4.5 is should hear web.<zone>. Only the addresses of the records are answered, and
// never forwarded; the reverse name of any other address is a question like every other name outside the zone (the host judges it, and carries
// no PTR). The answer is a name the host pushed: nothing a guest says enters it.

const (
	reverse4 = ".in-addr.arpa"
	reverse6 = ".ip6.arpa"
	// maxPTRNames is how many names one address answers with (a machine has its name and its host name).
	maxPTRNames = 4
)

// reverseAddr reads the address of a reverse name ("5.4.99.10.in-addr.arpa", 32 nibbles under "ip6.arpa"). ok is false for a name that is not a
// complete reverse name of an address (a partial one, such as "99.10.in-addr.arpa", is a zone and has no PTR here).
func reverseAddr(name string) (a netip.Addr, ok bool) {
	if h, found := strings.CutSuffix(name, reverse4); found {
		parts := strings.Split(h, ".")
		if len(parts) != 4 {
			return netip.Addr{}, false
		}
		var b [4]byte
		for i, p := range parts {
			// no sign, no leading zero, at most 255: only the form a resolver makes
			if p == "" || len(p) > 3 || (len(p) > 1 && p[0] == '0') {
				return netip.Addr{}, false
			}
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 || n > 255 || p[0] == '+' || p[0] == '-' {
				return netip.Addr{}, false
			}
			b[3-i] = byte(n)
		}
		return netip.AddrFrom4(b), true
	}
	if h, found := strings.CutSuffix(name, reverse6); found {
		parts := strings.Split(h, ".")
		if len(parts) != 32 {
			return netip.Addr{}, false
		}
		var b [16]byte
		for i, p := range parts {
			if len(p) != 1 {
				return netip.Addr{}, false
			}
			c := p[0]
			var v byte
			switch {
			case c >= '0' && c <= '9':
				v = c - '0'
			case c >= 'a' && c <= 'f':
				v = c - 'a' + 10
			default:
				return netip.Addr{}, false
			}
			j := 31 - i // the nibbles come least significant first
			if j%2 == 0 {
				b[j/2] |= v << 4
			} else {
				b[j/2] |= v
			}
		}
		return netip.AddrFrom16(b), true
	}
	return netip.Addr{}, false
}

// reverseTable makes the table of the PTR answers from the configuration's records: for an address, the names of the records that have it. The
// names that a machine has of its own (a record with short names) come first and alone when there are any, so that a grant's alias that points at
// the same machine is not what sshd logs.
func reverseTable(c api.ResolverConfig) map[netip.Addr][]string {
	own, any := map[netip.Addr][]string{}, map[netip.Addr][]string{}
	for _, r := range c.Records {
		for _, s := range r.Addrs {
			a, err := netip.ParseAddr(s)
			if err != nil {
				continue
			}
			a = a.Unmap()
			if len(r.Hosts) > 0 {
				own[a] = append(own[a], r.Name)
			}
			any[a] = append(any[a], r.Name)
		}
	}
	out := map[netip.Addr][]string{}
	for a, n := range any {
		if o := own[a]; len(o) > 0 {
			n = o
		}
		out[a] = n[:min(len(n), maxPTRNames)]
	}
	return out
}

// ptrAnswer answers a reverse name from the records. It says whether the name is one it answers (an address of the records): when it is not, the
// reply is left alone and the question goes on as any other name.
func (e *dnsEngine) ptrAnswer(t *resTable, r *reply) bool {
	q := r.q
	a, ok := reverseAddr(q.name)
	if !ok {
		return false
	}
	names := t.rev[a]
	if len(names) == 0 {
		return false
	}
	e.ctr.ptr.Add(1)
	r.aa = true
	switch q.qtype {
	case typePTR:
		for _, n := range names {
			r.answers = append(r.answers, rr(typePTR, api.ResolverTTL, appendName(nil, n)))
		}
	case typeA, typeAAAA, typeCNAME, typeHTTPS, typeSVCB, typeSRV, typeTXT:
		// the name exists and has no data of that type
		r.soa = soaRR("", uint32(t.generation))
	default:
		e.refuseType(r)
	}
	return true
}
