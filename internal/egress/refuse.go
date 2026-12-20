package egress

import (
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

// Refuser says which destinations are never reachable, whatever any rule says: the private, loopback, link-local, multicast
// and reserved ranges (package dest), and the addresses of the host itself and of the Incus networks, which are how the
// daemon's own endpoints and Incus's are reached. It has no setting: nothing in the configuration, a rule or a request widens
// it, and every connection's address is checked again at the moment of dialing (dial.go).
type Refuser struct {
	// addrs lists the addresses and ranges that belong to the host. It is read again, at most once every few seconds.
	addrs func() []netip.Prefix

	mu   sync.Mutex
	read time.Time
	own  []netip.Prefix
	now  func() time.Time
}

// ownRefresh is how old the list of the host's addresses may be.
const ownRefresh = 5 * time.Second

// NewRefuser makes a refuser. extra, if not nil, lists more of the host's own ranges (the Incus networks); the interfaces of
// the host are always read.
func NewRefuser(extra func() []netip.Prefix) *Refuser {
	r := &Refuser{now: time.Now}
	r.addrs = func() []netip.Prefix {
		var out []netip.Prefix
		if as, err := net.InterfaceAddrs(); err == nil {
			for _, a := range as {
				if ipn, ok := a.(*net.IPNet); ok {
					if ad, ok := netip.AddrFromSlice(ipn.IP); ok {
						ad = ad.Unmap()
						out = append(out, netip.PrefixFrom(ad, ad.BitLen()))
					}
				}
			}
		}
		if extra != nil {
			out = append(out, extra()...)
		}
		return out
	}
	return r
}

// NewRefuserWith is a refuser that reads the host's addresses from fn (tests).
func NewRefuserWith(fn func() []netip.Prefix) *Refuser { return &Refuser{addrs: fn, now: time.Now} }

func (r *Refuser) ownList() []netip.Prefix {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.own == nil || r.now().Sub(r.read) > ownRefresh {
		r.own, r.read = r.addrs(), r.now()
		if r.own == nil {
			r.own = []netip.Prefix{}
		}
	}
	return r.own
}

// Check says why a is never reachable, or "" when it may be.
func (r *Refuser) Check(a netip.Addr) string {
	a = a.Unmap()
	if why := dest.Static(a); why != "" {
		return why
	}
	for _, p := range r.ownList() {
		if p.Contains(a) {
			return "an address of this computer or of one of its networks"
		}
	}
	return ""
}

// CheckPrefix says why a whole range is never reachable: it lies inside a range of this computer's own, or inside a refused
// range of the static table. A range that holds reachable addresses as well is not refused as a whole: the check at connect time
// takes the rest.
func (r *Refuser) CheckPrefix(p netip.Prefix) string {
	p = p.Masked()
	if why := dest.StaticPrefix(p); why != "" {
		return why
	}
	for _, o := range r.ownList() {
		if o.Bits() <= p.Bits() && o.Contains(p.Addr()) {
			return "an address of this computer or of one of its networks"
		}
	}
	return ""
}

// CheckName refuses the names that can only mean this computer or a local network, before anything is looked up.
func CheckName(name string) string {
	switch {
	case name == "localhost" || strings.HasSuffix(name, ".localhost"):
		return "a name for this computer"
	case strings.HasSuffix(name, ".local"), strings.HasSuffix(name, ".internal"), strings.HasSuffix(name, ".lan"), strings.HasSuffix(name, ".home.arpa"), strings.HasSuffix(name, ".in-addr.arpa"), strings.HasSuffix(name, ".ip6.arpa"):
		return "a name that only has a meaning on a local network"
	}
	return ""
}
