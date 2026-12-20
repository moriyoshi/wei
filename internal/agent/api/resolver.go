package api

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

// The agent's resolver (.agents/docs/design/agent-resolver.md, phase 1): a DNS server on the machine's loopback that answers the
// names of the machine's environment (its zone, `<environment>.wei.internal`) from records the host pushes, and nothing else leaves the
// machine for them. The agent points the machine's resolution at it (systemd-resolved's drop-in or delegate file, or /etc/resolv.conf),
// and writes /etc/hosts lines instead when it cannot, saying so.
//
//	PUT    PathResolver   ResolverConfig -> ResolverStatus   set it up (the same configuration again: the same answer)
//	GET    PathResolver                  -> ResolverStatus
//	DELETE PathResolver                                       stop it and put back what was found
//	GET    PathResolverControl   Upgrade: wei-resolver/1      the host's end of the control session (phase 2)
//
// What the host sends is what the host knows: the records are computed from its own records of the machines, never from anything a
// guest said. The agent checks every field again and refuses a request naming the field; a bad request keeps the old records.

const (
	PathResolver = "/v1/resolver"
	// PathResolverControl turns the connection into a second mux session (the host is its server, the agent its client), in which the agent
	// opens a stream, target ResolverTargetDNS, for every question about a name outside the zone (phase 2). The stream carries one ResolverQuestion
	// line from the agent and one ResolverAnswer line from the host.
	PathResolverControl = "/v1/resolver/control"
	// ResolverUpgrade is the Upgrade header of the control request.
	ResolverUpgrade = "wei-resolver/1"
	// ResolverTargetDNS is the target of a stream of the control session.
	ResolverTargetDNS = "dns"
	// MaxResolverQuestionLine and MaxResolverAnswerLine bound the two lines of a stream.
	MaxResolverQuestionLine = 1024
	MaxResolverAnswerLine   = 4096
	// ResolverInflight is the most streams the agent has open at once; the host's own bound per machine is its own.
	ResolverInflight = 24
	// ResolverMaxHold is the most the host may hold a lookup, in seconds (as the proxy's).
	ResolverMaxHold = 3600
	// ResolverHoldDefault is the hold time when the configuration has none.
	ResolverHoldDefault = 120
	// CapResolver: the agent takes PathResolver (resolver/1).
	CapResolver = "resolver/1"
	// ResolverListenDefault is the address the resolver listens on (UDP and TCP port 53): in 127.0.0.0/8, which Linux gives `lo` whole.
	ResolverListenDefault = "127.0.0.57"
	// ResolverRoute is the name every environment's zone is under; a machine that is not isolated has only this routed to the resolver.
	ResolverRoute = "wei.internal"
	// MaxResolverRecords and MaxResolverBody bound a request.
	MaxResolverRecords = 1024
	MaxResolverBody    = 256 << 10
	// MaxResolverAddrs is the most addresses of a record, and MaxResolverAnswer the most the agent puts in one answer (musl before
	// 1.2.4 does not retry over TCP, so an answer stays under 512 bytes).
	MaxResolverAddrs  = 4
	MaxResolverAnswer = 8
	// ResolverTTL is the default time to live of a record, in seconds, and the most it may be.
	ResolverTTL    = 5
	ResolverMaxTTL = 60
)

// The modes of a resolver.
const (
	// ResolverModeAll: every name of the machine comes to the resolver (an isolated machine). A name outside the zone is answered
	// NXDOMAIN (phase 1) with an extended error that says why.
	ResolverModeAll = "all"
	// ResolverModeZone: only the names of the zone are routed to the resolver (a machine that is not isolated keeps its own DNS for the rest).
	ResolverModeZone = "zone"
)

// Why a name outside the zone is not resolved (ResolverConfig.Outward).
const (
	// ResolverOutwardNone: the machine has no way out (isolation `via none`).
	ResolverOutwardNone = "none"
	// ResolverOutwardProxy: the machine's way out is its proxy; its programs hand names to the proxy, and may also look them up (phase 2: the host judges
	// the lookup as it judges every other, and resolves it).
	ResolverOutwardProxy = "proxy"
	// ResolverOutwardTransparent: the machine's way out is the host's address on its network (the transparent way out); names go to the host.
	ResolverOutwardTransparent = "transparent"
)

// ResolverConfig is the host's PUT.
type ResolverConfig struct {
	// Listen is the loopback address to serve on (ResolverListenDefault): in 127.0.0.0/8 and not .0.0.1, .0.0.53 or .0.0.54.
	Listen string `json:"listen"`
	// Mode is ResolverModeAll or ResolverModeZone.
	Mode string `json:"mode"`
	// Zone is the environment's zone, "<environment>.wei.internal".
	Zone string `json:"zone"`
	// Outward says which way out the machine has (ResolverModeAll only). Every name outside the zone is a question for the host over the control
	// session; the field is what the agent answers from when the host is not attached (the extended error says why).
	Outward string `json:"outward,omitempty"`
	// Hold is how long the host may hold a lookup for a person, in seconds (0: ResolverHoldDefault). The agent waits this and five seconds for an answer.
	Hold int `json:"hold_seconds,omitempty"`
	// Search makes the zone a search domain of the machine (an isolated machine), so that `web` is `web.<zone>`.
	Search bool `json:"search,omitempty"`
	// Generation grows with every change of the records; it is the serial of the zone's SOA.
	Generation uint64 `json:"generation"`
	// Records are the zone's names, at most MaxResolverRecords.
	Records []ResolverRecord `json:"records,omitempty"`
}

// ResolverRecord is a name of the zone and its addresses.
type ResolverRecord struct {
	// Name is "web.<zone>": lower case, under the zone.
	Name string `json:"name"`
	// Subtree makes every name below it resolve too (a machine owns its subdomains).
	Subtree bool `json:"subtree,omitempty"`
	// Addrs are at most MaxResolverAddrs unicast addresses (not loopback, link-local, multicast or unspecified).
	Addrs []string `json:"addrs"`
	// TTL is in seconds, 1 to ResolverMaxTTL (0: ResolverTTL).
	TTL int `json:"ttl,omitempty"`
	// Hosts are the short names (the machine's name and its host name) that the /etc/hosts fallback writes for the record, with Name. A
	// record without any (a grant's alias) is left out of the hosts file: a hosts file has no wildcard and no alias.
	Hosts []string `json:"hosts,omitempty"`
}

var (
	resolverLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// resolverNameLabelRe is a label of a name the resolver answers: letters, digits, hyphen, and an underscore only first.
	resolverNameLabelRe = regexp.MustCompile(`^[a-z0-9_][a-z0-9-]{0,62}$`)
)

// ValidResolverName checks a name as the resolver takes it: lower case ASCII without a final dot, at most 253 characters, 63 to a label, 127
// labels, letters, digits and hyphens (an underscore only at the start of a label), no empty label.
func ValidResolverName(name string) error {
	if name == "" || len(name) > 253 {
		return fmt.Errorf("%q is not 1 to 253 characters", clip(name))
	}
	labels := strings.Split(name, ".")
	if len(labels) > 127 {
		return fmt.Errorf("%q has more than 127 labels", clip(name))
	}
	for _, l := range labels {
		if !resolverNameLabelRe.MatchString(l) || strings.HasSuffix(l, "-") {
			return fmt.Errorf("%q has a label that is not lower case letters, digits and hyphens", clip(name))
		}
	}
	return nil
}

func clip(s string) string {
	if len(s) > 60 {
		return s[:60] + "..."
	}
	return s
}

// ValidResolverZone checks "<label>.wei.internal".
func ValidResolverZone(zone string) error {
	label, ok := strings.CutSuffix(zone, "."+ResolverRoute)
	if !ok || !resolverLabelRe.MatchString(label) {
		return fmt.Errorf("%q is not <label>.%s", clip(zone), ResolverRoute)
	}
	return nil
}

// CheckResolverListen says why an address is not one the resolver may serve on.
func CheckResolverListen(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return netip.Addr{}, fmt.Errorf("%q is not an IPv4 address", clip(s))
	}
	b := a.As4()
	switch {
	case b[0] != 127:
		return netip.Addr{}, fmt.Errorf("%s is not in 127.0.0.0/8", a)
	case a == netip.AddrFrom4([4]byte{127, 0, 0, 0}), a == netip.AddrFrom4([4]byte{127, 255, 255, 255}),
		a == netip.AddrFrom4([4]byte{127, 0, 0, 1}), a == netip.AddrFrom4([4]byte{127, 0, 0, 53}), a == netip.AddrFrom4([4]byte{127, 0, 0, 54}):
		return netip.Addr{}, fmt.Errorf("%s is taken (127.0.0.1 is the machine's own servers' address, 127.0.0.53 and .54 are systemd-resolved's)", a)
	}
	return a, nil
}

// CheckResolverAddr says why an address is not one a record may have.
func CheckResolverAddr(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" || a.Is4In6() {
		return netip.Addr{}, fmt.Errorf("%q is not an address", clip(s))
	}
	if a.IsUnspecified() || a.IsLoopback() || a.IsMulticast() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() {
		return netip.Addr{}, fmt.Errorf("%s is not a unicast address of the network", a)
	}
	return a, nil
}

// Validate checks a configuration and says which field is wrong. The host and the agent use the same function; the agent never trusts
// that the host did.
func (c ResolverConfig) Validate() error {
	if _, err := CheckResolverListen(c.Listen); err != nil {
		return fmt.Errorf("listen: %v", err)
	}
	switch c.Mode {
	case ResolverModeAll:
		switch c.Outward {
		case ResolverOutwardNone, ResolverOutwardProxy, ResolverOutwardTransparent:
		default:
			return fmt.Errorf("outward: %q is not none, proxy or transparent", clip(c.Outward))
		}
	case ResolverModeZone:
		if c.Outward != "" {
			return fmt.Errorf("outward: only mode %q has names outside the zone", ResolverModeAll)
		}
		if c.Search {
			return fmt.Errorf("search: a machine with mode %q keeps its own search domains", ResolverModeZone)
		}
	default:
		return fmt.Errorf("mode: %q is not %s or %s", clip(c.Mode), ResolverModeAll, ResolverModeZone)
	}
	if err := ValidResolverZone(c.Zone); err != nil {
		return fmt.Errorf("zone: %v", err)
	}
	if c.Hold < 0 || c.Hold > ResolverMaxHold {
		return fmt.Errorf("hold_seconds: %d is not between 0 and %d", c.Hold, ResolverMaxHold)
	}
	if len(c.Records) > MaxResolverRecords {
		return fmt.Errorf("records: more than %d", MaxResolverRecords)
	}
	seen := map[string]bool{}
	for i, r := range c.Records {
		if err := ValidResolverName(r.Name); err != nil {
			return fmt.Errorf("records/%d/name: %v", i, err)
		}
		if !strings.HasSuffix(r.Name, "."+c.Zone) {
			return fmt.Errorf("records/%d/name: %q is not under the zone %s", i, clip(r.Name), c.Zone)
		}
		if seen[r.Name] {
			return fmt.Errorf("records/%d/name: %q is listed twice", i, r.Name)
		}
		seen[r.Name] = true
		if len(r.Addrs) == 0 || len(r.Addrs) > MaxResolverAddrs {
			return fmt.Errorf("records/%d/addrs: 1 to %d addresses are needed", i, MaxResolverAddrs)
		}
		for j, a := range r.Addrs {
			if _, err := CheckResolverAddr(a); err != nil {
				return fmt.Errorf("records/%d/addrs/%d: %v", i, j, err)
			}
		}
		if r.TTL < 0 || r.TTL > ResolverMaxTTL {
			return fmt.Errorf("records/%d/ttl: %d is not between 1 and %d", i, r.TTL, ResolverMaxTTL)
		}
		if len(r.Hosts) > MaxHostNames {
			return fmt.Errorf("records/%d/hosts: at most %d names", i, MaxHostNames)
		}
		for _, h := range r.Hosts {
			if err := ValidHostname(h); err != nil {
				return fmt.Errorf("records/%d/hosts: %v", i, err)
			}
		}
	}
	return nil
}

// MaxHostNames is how many short names a record may carry for the hosts file.
const MaxHostNames = 4

// Resolver states.
const (
	ResolverStateOK       = "ok"       // listening, and the machine's resolution goes to it (verified)
	ResolverStateFallback = "fallback" // listening, but the machine's resolution can't be pointed at it: the names are in /etc/hosts
	ResolverStateDown     = "down"     // not listening: Problem says why
	ResolverStateOff      = "off"      // no resolver configured
)

// Where the machine's resolution was pointed.
const (
	ResolverPointedResolved = "systemd-resolved"
	ResolverPointedFile     = "resolv.conf"
	ResolverPointedNone     = "not set"
	ResolverPointedHosts    = "hosts"
	// ResolverPointedNetsh: a Windows machine's interfaces have the resolver as their DNS server, set with netsh.exe (phase 5a).
	ResolverPointedNetsh = "netsh"
)

// MaxResolverCoverage is the most lines of coverage the agent reports.
const MaxResolverCoverage = 8

// ResolverCounters are what the resolver did since it started.
type ResolverCounters struct {
	// ZoneAnswered: questions about a name of the zone (and of localhost) that were answered.
	ZoneAnswered uint64 `json:"zone_answered"`
	// Outward: questions about a name outside the zone that the agent took (it answered them itself, or sent them to the host).
	Outward uint64 `json:"outward"`
	// Forwarded: questions sent to the host (a stream each; identical questions in flight share one).
	Forwarded uint64 `json:"forwarded"`
	// Coalesced: questions that joined one already in flight and so cost no stream.
	Coalesced uint64 `json:"coalesced"`
	// DaemonAway: questions answered SERVFAIL because the host was not attached (or did not answer).
	DaemonAway uint64 `json:"daemon_away"`
	// Held: questions that waited more than a second for the host (a person was asked, or the host was slow).
	Held uint64 `json:"held"`
	// DroppedRate: questions dropped by the agent's own bucket.
	DroppedRate uint64 `json:"dropped_rate"`
	// Malformed: messages that were not a query the resolver takes.
	Malformed uint64 `json:"malformed"`
	// RefusedType: questions of a type that is answered REFUSED.
	RefusedType uint64 `json:"refused_type"`
	// ForeignSource: messages from an address that is neither loopback nor the machine's own, which are not answered.
	ForeignSource uint64 `json:"foreign_source"`
	// PTRAnswered: reverse questions answered from the records (an address of one of the environment's machines; phase 4). Others are not
	// answered here: a machine with a way out asks the host, which carries no PTR.
	PTRAnswered uint64 `json:"ptr_answered"`
	// Displaced: how many times something else rewrote or removed a file the agent keeps for the machine's resolution (resolv.conf, the
	// resolved drop-in, the network manager's file) and the agent wrote it again (phase 4).
	Displaced uint64 `json:"displaced"`
}

// ResolverStatus is what the agent reports.
type ResolverStatus struct {
	State   string `json:"state"`
	Problem string `json:"problem,omitempty"`
	// Listen is the address and port the resolver listens on ("127.0.0.57:53").
	Listen     string `json:"listen,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	Records    int    `json:"records"`
	// RecordsAgeSeconds is how long ago the records were set.
	RecordsAgeSeconds int `json:"records_age_seconds,omitempty"`
	// Pointed says how the machine's resolution goes to the resolver (ResolverPointed...).
	Pointed string `json:"pointed,omitempty"`
	// Verified says that a lookup of the probe name through the machine's own path (its resolv.conf) returned the resolver's answer.
	Verified   bool       `json:"verified"`
	VerifiedAt *time.Time `json:"verified_at,omitempty"`
	// DisplacedAt is when something last displaced a file of the agent's (Counters.Displaced counts them).
	DisplacedAt *time.Time `json:"displaced_at,omitempty"`
	// Coverage says which programs of the machine get the names and which do not: the agent's own account of the machine, shown to a person.
	Coverage []EgressCACoverage `json:"coverage,omitempty"`
	Warnings []string           `json:"warnings,omitempty"`
	Counters ResolverCounters   `json:"counters"`
}
