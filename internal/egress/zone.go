package egress

import (
	"context"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
	mach "github.com/moriyoshi/wei/internal/machine"
)

// The environment's zone (<environment>.wei.internal) is the machines' own names: the daemon's DNS answers for it with the addresses of the
// environment's machines on their isolated network, and for nothing else. A name in a zone is never looked up on the host, never sent to a
// proxy and never inspected: a machine reaches a peer's name directly (the certificates the peer holds are for those names; docs/egress.md,
// "Certificates for the machines").

const (
	// grantsViewTTL is how long the plugin's grants are kept: a grant takes this long to reach the DNS, and the DNS never waits for the
	// plugin longer than grantsAsk (a plugin that is down answers from what was known).
	grantsViewTTL = 5 * time.Second
	grantsAsk     = 2 * time.Second
)

// grantsView is what the service knows of an environment's grants.
type grantsView struct {
	grants []provapi.CertGrant
	at     time.Time
}

type grantsCache struct {
	mu sync.Mutex
	by map[string]grantsView
}

// grantsOf returns the environment's grants, from the plugin when what is known is old, and from what is known when the plugin does not
// answer. An environment whose certificate manager is off has none.
func (s *Service) grantsOf(ctx context.Context, env string) []provapi.CertGrant {
	if s.o.Authority == nil || !s.authStatus(env).Ready() {
		return nil
	}
	s.grants.mu.Lock()
	v, ok := s.grants.by[env]
	s.grants.mu.Unlock()
	ttl := s.o.GrantsTTL
	if ttl <= 0 {
		ttl = grantsViewTTL
	}
	if ok && s.now().Sub(v.at) < ttl {
		return v.grants
	}
	actx, cancel := context.WithTimeout(ctx, grantsAsk)
	defer cancel()
	g, err := s.o.Authority.Grants(actx, env)
	if err != nil {
		g = v.grants // the plugin does not answer: what was known stays, and the question is not asked again at once
	}
	s.grants.mu.Lock()
	if s.grants.by == nil {
		s.grants.by = map[string]grantsView{}
	}
	s.grants.by[env] = grantsView{grants: g, at: s.now()}
	s.grants.mu.Unlock()
	return g
}

// forgetGrants drops what is known of an environment's grants.
func (s *Service) forgetGrants(env string) {
	s.grants.mu.Lock()
	delete(s.grants.by, env)
	s.grants.mu.Unlock()
}

// zoneLookup answers a name of an environment's zone, or says (zoned false) that the name is not one. A name in a zone is answered here and
// nowhere else: the machine of the label, or of a grant's alias, in the asking machine's environment; any other is a name that does not exist
// (another environment's zone is among them: a zone only answers inside its own environment).
func (s *Service) zoneLookup(ctx context.Context, m *machine, name string, qtype dnsmessage.Type) (zoned bool, addrs []netip.Addr, rc dnsmessage.RCode) {
	if name != mach.ZoneSuffix && !strings.HasSuffix(name, "."+mach.ZoneSuffix) {
		return false, nil, 0
	}
	zone := mach.Zone(m.env)
	if !strings.HasSuffix(name, "."+zone) {
		return true, nil, dnsmessage.RCodeNameError
	}
	target := s.zoneMachine(ctx, m.env, name, strings.TrimSuffix(name, "."+zone))
	if target == nil {
		return true, nil, dnsmessage.RCodeNameError
	}
	a, err := netip.ParseAddr(target.Address)
	if err != nil {
		return true, nil, dnsmessage.RCodeNameError
	}
	if qtype == dnsmessage.TypeA && a.Is4() || qtype == dnsmessage.TypeAAAA && a.Is6() {
		addrs = append(addrs, a)
	}
	return true, addrs, dnsmessage.RCodeSuccess
}

// zoneMachine finds the machine that a name of the zone is for: a grant's name, then the machine whose label the name is under.
func (s *Service) zoneMachine(ctx context.Context, env, name, sub string) *MachineInfo {
	want := ""
	for _, g := range s.grantsOf(ctx, env) {
		for _, n := range g.Names {
			if n == name {
				want = string(g.Machine)
			}
		}
	}
	label := sub
	if i := strings.LastIndexByte(sub, '.'); i >= 0 {
		label = sub[i+1:]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, i := range s.infos {
		if i.Env != env || !i.Running || i.Address == "" {
			continue
		}
		if want != "" && i.Machine == want || want == "" && certauth.MachineLabel(i.Machine) == label {
			i := i
			return &i
		}
	}
	return nil
}
