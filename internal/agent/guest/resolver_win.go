package guest

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// How a Windows machine is pointed at the agent's resolver (.agents/docs/design/agent-resolver.md, "Windows", phase 5a). The code here has no build
// tag so that its tests run anywhere with fakes; resolver_point_windows.go gives it the real parts (netManager's netsh, ipconfig, the system's lookup).
//
//   - An isolated machine (mode "all"): the DNS servers of the interfaces the agent manages (the fixed-address ones, the interface of the
//     isolated network) are `127.0.0.57`, set with netsh.exe through the network manager (network_windows.go setResolverDNS, which keeps the record of
//     what it set and puts the interfaces back to DHCP when the resolver goes). It takes the place of the gateway as the machine's resolver.
//   - A machine that is not isolated (mode "zone"): refused, naming the field, by `unsupported`. It needs a name resolution policy rule (NRPT) for
//     ~wei.internal: phase 5b. Such a machine keeps what it has, and the host shows it as `unsupported`.
//   - The hosts file is the fallback, written by the manager under the same rule as on Linux: only while the resolver does not cover the machine.
//
// The probe is a lookup of the probe name through the system's own path (GetAddrInfoW, which is the DNS Client service), and the DNS Client's cache
// is flushed when the machine is pointed and when the records change, so that a name that did not exist a moment ago is not remembered as absent.
//
// UNPROVEN, because nothing here has run on Windows (see "As built: phase 5a" in the design): that port 53 is free on `127.0.0.57` (Internet Connection
// Sharing, Hyper-V and WSL network services have been known to listen on 53), that netsh accepts a loopback address as a DNS server, that the DNS Client
// uses it, how long it caches a negative answer, and what Windows' own LLMNR, mDNS and NetBIOS do with a short name.

// resolverNet is what the pointer needs of the interfaces' resolvers: the network manager on Windows, a fake in the tests.
type resolverNet interface {
	// setResolverDNS makes servers the resolvers of the interfaces the agent manages and nothing else; none gives them back.
	setResolverDNS(servers []string) dnsOutcome
}

// dnsOutcome says how setting the interfaces' resolvers went.
type dnsOutcome struct {
	// Set is true when servers were asked for and every interface that was to have them has them (and there is at least one).
	Set bool
	// Interfaces is how many interfaces were to have them.
	Interfaces int
	Warnings   []string
}

// winPointer is the resolverPointer of a Windows machine.
type winPointer struct {
	net resolverNet
	// flush empties the DNS Client's cache (nil: nothing to do).
	flush func() error
	// lookup asks the system's own name resolution for the IPv4 addresses of a name.
	lookup func(ctx context.Context, name string) ([]netip.Addr, error)

	mu       sync.Mutex
	pointed  bool   // the last point() set the interfaces
	flushGen uint64 // the generation of the records the cache was last flushed for
}

func (p *winPointer) resolvConf() string { return "" }

func (p *winPointer) hostsTarget() string { return "hosts file (fallback)" }

// hasContainers: the coverage line about Docker's default bridge is a Linux matter.
func (p *winPointer) hasContainers() bool { return false }

// unsupported says why the pointer can't serve a configuration. Only an isolated machine (mode "all") has the interfaces' resolvers to take; a
// machine that is not isolated needs NRPT (phase 5b), and is refused rather than half done.
func (p *winPointer) unsupported(c api.ResolverConfig) string {
	if c.Mode != api.ResolverModeAll {
		return fmt.Sprintf("mode: a Windows machine that is not isolated (mode %q) can't have the resolver yet: it needs a name resolution policy rule (NRPT) for ~%s, which is not built; the machine keeps its own DNS and has no names of its peers", c.Mode, api.ResolverRoute)
	}
	return ""
}

func (p *winPointer) point(c api.ResolverConfig) pointOutcome {
	var o pointOutcome
	notCovered := func(detail string) {
		o.pointed = api.ResolverPointedNone
		o.coverage = append(o.coverage, api.EgressCACoverage{Target: "Windows DNS Client", State: api.CoverageNot, Detail: detail})
		p.mu.Lock()
		p.pointed = false
		p.mu.Unlock()
	}
	if why := p.unsupported(c); why != "" {
		o.warnings = append(o.warnings, p.unpoint()...)
		notCovered(why)
		return o
	}
	if p.net == nil {
		o.warnings = append(o.warnings, "the agent's network manager is not there to set the interfaces' resolvers")
		notCovered("the agent could not set the DNS servers of the interfaces")
		return o
	}
	res := p.net.setResolverDNS([]string{c.Listen})
	o.warnings = append(o.warnings, res.Warnings...)
	if !res.Set {
		detail := "the agent could not set the DNS servers of the interfaces: the names of the machines are lines of the hosts file, without aliases and subdomains"
		if res.Interfaces == 0 {
			detail = "this machine has no interface with a fixed address that the agent manages, so there is no DNS server of an interface to set: the names of the machines are lines of the hosts file, without aliases and subdomains"
		}
		notCovered(detail)
		return o
	}
	o.pointed = api.ResolverPointedNetsh
	// The DNS Client keeps answers (and the lack of them) for their time to live: what it learned about a name before the machine was pointed here, or before
	// the records changed, is forgotten, so that a machine that came up a moment ago is found at once.
	p.mu.Lock()
	needFlush := !p.pointed || p.flushGen != c.Generation
	p.pointed, p.flushGen = true, c.Generation
	p.mu.Unlock()
	if needFlush && p.flush != nil {
		if err := p.flush(); err != nil {
			o.warnings = append(o.warnings, "the DNS Client's cache could not be flushed: "+err.Error())
		}
	}
	o.coverage = append(o.coverage, api.EgressCACoverage{Target: "Windows DNS Client", State: api.CoverageCovered,
		Detail: fmt.Sprintf("the DNS server of %d interface(s) is the resolver (%s), set with netsh; the DNS Client's cache is flushed when the records change", res.Interfaces, c.Listen)})
	if c.Search {
		o.coverage = append(o.coverage, api.EgressCACoverage{Target: "Short names (web for web.<zone>)", State: api.CoverageNot,
			Detail: "the zone is not added to the DNS Client's suffix list yet: use the full name <machine>." + c.Zone + ". The hosts file has the short names only while the resolver does not cover the machine"})
	}
	return o
}

func (p *winPointer) unpoint() []string {
	var warns []string
	if p.net != nil {
		warns = append(warns, p.net.setResolverDNS(nil).Warnings...)
	}
	p.mu.Lock()
	was := p.pointed
	p.pointed, p.flushGen = false, 0
	p.mu.Unlock()
	if was && p.flush != nil {
		if err := p.flush(); err != nil {
			warns = append(warns, "the DNS Client's cache could not be flushed: "+err.Error())
		}
	}
	return warns
}

// probe looks the probe name up through the system's own name resolution (on Windows that is the DNS Client service) and wants the resolver's
// answer, so the whole chain is what is checked.
func (p *winPointer) probe(c api.ResolverConfig) error {
	if p.lookup == nil {
		return fmt.Errorf("the system's name resolution can't be asked here")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	name := probeName(c.Zone)
	addrs, err := p.lookup(ctx, name)
	if err != nil {
		return err
	}
	want := netip.MustParseAddr(c.Listen)
	for _, a := range addrs {
		if a.Unmap() == want {
			return nil
		}
	}
	return fmt.Errorf("%s resolved to %v and not to the resolver's answer %s", name, addrs, want)
}
