package egress

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
)

// The leaves that inspection shows to machines are made by the environment's certificate manager, for a public key that the daemon made. The
// key is one per environment, made in memory and never written (what it signs is a TLS handshake of the daemon's own with a machine, as it
// was when the daemon made the leaves itself); the plugin holds the authority and never sees it.
//
// The cache keeps a leaf per name until half of its day is over. It survives a restart of the plugin (the leaves still chain to an authority
// that is in the plugin's volume), and it is dropped when the plugin says the root is another one (a rotation, or a root that was near its end).
//
// While the plugin is not running (and is turned on) the cache is all there is: a connection to a name whose leaf is cached and still valid is carried
// with it, unless the environment opted out (Policy.StrictInspection), and any other is refused (inspectGate, leafFor). Nothing is renewed meanwhile, and
// a leaf with less than leafMinLeft to live is not shown: it would end under the connection's client. A plugin that is turned off serves nothing.

const (
	maxLeavesPerEnv = 512
	leafAskTimeout  = 10 * time.Second
	rootMaxAge      = 30 * time.Second
	// A name that the plugin refused is not asked about again for this long: a machine that retries a name of the zone does not reach the plugin each time.
	refusedFor = 30 * time.Second
	// leafMinLeft is how much validity a cached leaf must have left to be shown while the plugin is not running (nothing renews it then).
	leafMinLeft = 2 * time.Minute
)

type leafEntry struct {
	cert    *tls.Certificate
	renewAt time.Time
}

type leafFlight struct {
	done chan struct{}
	cert *tls.Certificate
	err  error
}

type envLeaves struct {
	key     *ecdsa.PrivateKey
	root    string // fingerprint of the root the cached leaves chain to
	leaves  map[string]*leafEntry
	flights map[string]*leafFlight
	refused map[string]refusedLeaf
}

type refusedLeaf struct {
	err   error
	until time.Time
}

type leafCache struct {
	mu   sync.Mutex
	envs map[string]*envLeaves
}

func newLeafCache() *leafCache { return &leafCache{envs: map[string]*envLeaves{}} }

func (c *leafCache) envLocked(env string) (*envLeaves, error) {
	e := c.envs[env]
	if e == nil {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		e = &envLeaves{key: k, leaves: map[string]*leafEntry{}, flights: map[string]*leafFlight{}, refused: map[string]refusedLeaf{}}
		c.envs[env] = e
	}
	return e, nil
}

// forget drops everything of an environment (it is gone, or the root changed).
func (c *leafCache) forget(env string) {
	c.mu.Lock()
	delete(c.envs, env)
	c.mu.Unlock()
}

// usable says that a cached leaf may be shown now without the plugin: it is valid, with leafMinLeft to go.
func usable(c *tls.Certificate, now time.Time) bool {
	if c == nil || c.Leaf == nil {
		return false
	}
	return !now.Before(c.Leaf.NotBefore) && now.Add(leafMinLeft).Before(c.Leaf.NotAfter)
}

// anyUsable says whether the environment has a cached leaf that may be shown without the plugin.
func (c *leafCache) anyUsable(env string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.envs[env]
	if e == nil {
		return false
	}
	for _, le := range e.leaves {
		if usable(le.cert, now) {
			return true
		}
	}
	return false
}

// cachedLeaf is the cached leaf for name when it may be shown without the plugin, or nil.
func (s *Service) cachedLeaf(env, name string) *tls.Certificate {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	s.leaves.mu.Lock()
	defer s.leaves.mu.Unlock()
	if e := s.leaves.envs[env]; e != nil {
		if le := e.leaves[name]; le != nil && usable(le.cert, s.now()) {
			return le.cert
		}
	}
	return nil
}

// leafFor returns the certificate to show for name on a connection of machine of env: a cached one, or one the environment's authority makes.
func (s *Service) leafFor(ctx context.Context, env, machine, name string) (*tls.Certificate, error) {
	// With the plugin not running there is no asking: the cache serves, or the connection is refused (after the wait that is configured, for a plugin
	// that is about to run).
	if st := s.authStatus(env); !st.Ready() {
		st, ok := s.awaitAuthority(ctx, env, func() bool { return s.cachedLeaf(env, name) != nil })
		if !ok {
			return nil, fmt.Errorf("%s: %s, and the daemon holds no certificate for %s that is still valid", api.EgressCodeInspection, authorityWhy(st), name)
		}
		if !st.Ready() {
			if cert := s.cachedLeaf(env, name); cert != nil {
				return cert, nil
			}
			return nil, fmt.Errorf("%s: %s, and the daemon holds no certificate for %s that is still valid", api.EgressCodeInspection, authorityWhy(st), name)
		}
	}
	c := s.leaves
	now := s.now()
	c.mu.Lock()
	e, err := c.envLocked(env)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if le := e.leaves[name]; le != nil && now.Before(le.renewAt) {
		c.mu.Unlock()
		return le.cert, nil
	}
	if r, ok := e.refused[name]; ok && now.Before(r.until) {
		c.mu.Unlock()
		return nil, r.err
	}
	if f := e.flights[name]; f != nil {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.cert, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &leafFlight{done: make(chan struct{})}
	e.flights[name] = f
	key := e.key
	c.mu.Unlock()

	f.cert, f.err = s.askLeaf(ctx, env, machine, name, key)
	if f.err != nil {
		// The plugin stopped answering between the check and the ask: a leaf that is still valid does for the connection, as it would a moment later.
		var ae *AuthorityError
		if st := s.authStatus(env); !errors.As(f.err, &ae) && !st.Ready() && s.outageServes(env, st) {
			if cert := s.cachedLeaf(env, name); cert != nil {
				f.cert, f.err = cert, nil
			}
		}
	}
	c.mu.Lock()
	delete(e.flights, name)
	c.mu.Unlock()
	close(f.done)
	return f.cert, f.err
}

func (s *Service) askLeaf(ctx context.Context, env, machine, name string, key *ecdsa.PrivateKey) (*tls.Certificate, error) {
	if s.o.Authority == nil {
		return nil, ErrAuthorityOff
	}
	actx, cancel := context.WithTimeout(ctx, leafAskTimeout)
	defer cancel()
	l, err := s.o.Authority.Leaf(actx, env, machine, name, &key.PublicKey)
	if err != nil {
		var ae *AuthorityError
		if errors.As(err, &ae) {
			s.leaves.mu.Lock()
			if e := s.leaves.envs[env]; e != nil {
				e.refused[name] = refusedLeaf{err: err, until: s.now().Add(refusedFor)}
				if len(e.refused) > maxLeavesPerEnv {
					clear(e.refused)
				}
			}
			s.leaves.mu.Unlock()
		}
		return nil, err
	}
	if len(l.Certificates) < 1 {
		return nil, errors.New("the certificate manager sent no certificate")
	}
	tc := &tls.Certificate{PrivateKey: key}
	for _, p := range l.Certificates {
		blk, _ := pem.Decode([]byte(p))
		if blk == nil || blk.Type != "CERTIFICATE" {
			return nil, errors.New("the certificate manager sent something that is not a certificate")
		}
		tc.Certificate = append(tc.Certificate, blk.Bytes)
	}
	leaf, err := x509.ParseCertificate(tc.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("the certificate manager sent a certificate that can't be read: %v", err)
	}
	// What the daemon is about to show a machine is what it asked for: its key, for the name, and not a certificate authority.
	if pub, ok := leaf.PublicKey.(*ecdsa.PublicKey); !ok || !pub.Equal(&key.PublicKey) || leaf.IsCA {
		return nil, errors.New("the certificate manager sent a certificate that is not for the key it was given")
	}
	if !certNamed(leaf, name) {
		return nil, errors.New("the certificate manager sent a certificate for another name")
	}
	tc.Leaf = leaf
	now := s.now()
	s.leaves.mu.Lock()
	defer s.leaves.mu.Unlock()
	e := s.leaves.envs[env]
	if e == nil {
		return tc, nil // the environment was forgotten meanwhile: the connection is served, nothing is kept
	}
	if e.root != "" && l.RootFingerprint != e.root {
		// The root changed: what was cached chains to the old one.
		clear(e.leaves)
		s.noteRootChanged(env)
	}
	e.root = l.RootFingerprint
	if len(e.leaves) >= maxLeavesPerEnv {
		evict(e.leaves, maxLeavesPerEnv/4)
	}
	e.leaves[name] = &leafEntry{cert: tc, renewAt: now.Add(leaf.NotAfter.Sub(now) / 2)}
	return tc, nil
}

// certNamed says that the certificate is for the name and for nothing else.
func certNamed(c *x509.Certificate, name string) bool {
	name = strings.ToLower(name)
	if ip := net.ParseIP(name); ip != nil {
		return len(c.IPAddresses) == 1 && len(c.DNSNames) == 0 && c.IPAddresses[0].Equal(ip)
	}
	return len(c.DNSNames) == 1 && len(c.IPAddresses) == 0 && c.DNSNames[0] == name
}

// evict drops the n leaves that would be renewed first.
func evict(m map[string]*leafEntry, n int) {
	for ; n > 0 && len(m) > 0; n-- {
		var oldest string
		var at time.Time
		for k, v := range m {
			if oldest == "" || v.renewAt.Before(at) {
				oldest, at = k, v.renewAt
			}
		}
		delete(m, oldest)
	}
}

// ---- the roots of the environment's authorities, as the machines' trust stores need them ----

// caRoot is a root's fingerprint and certificate (PEM).
type caRoot struct{ fp, pem string }

// rootInfo is the plugin's two roots as last seen: the environment CA (the root of the environment's own names) and the inspection CA.
type rootInfo struct {
	env, insp caRoot
	at        time.Time
	ca        provapi.CertAuthority
}

func (ri rootInfo) present() bool { return ri.env.fp != "" && ri.insp.fp != "" }

// of is the root of a kind (provapi.CertCAEnvironment or CertCAInspection).
func (ri rootInfo) of(kind string) caRoot {
	if kind == provapi.CertCAEnvironment {
		return ri.env
	}
	return ri.insp
}

func rootInfoOf(ca provapi.CertAuthority, at time.Time) rootInfo {
	ri := rootInfo{at: at, ca: ca}
	if ca.Environment != nil {
		ri.env = caRoot{ca.Environment.Fingerprint, ca.Environment.Certificate}
	}
	if ca.Inspection != nil {
		ri.insp = caRoot{ca.Inspection.Fingerprint, ca.Inspection.Certificate}
	}
	return ri
}

// rootOf returns the environment's roots: the ones that were looked at less than rootMaxAge ago, or the plugin's answer now. create says that
// the authorities are made when there are none. A plugin that does not answer leaves the last answer in place for the caller to
// judge.
func (s *Service) rootOf(ctx context.Context, env string, create bool) (info rootInfo, err error) {
	s.rootMu.Lock()
	cur, ok := s.roots[env]
	s.rootMu.Unlock()
	if ok && s.now().Sub(cur.at) < rootMaxAge && cur.present() {
		return cur, nil
	}
	if s.o.Authority == nil {
		return rootInfo{}, ErrAuthorityOff
	}
	actx, cancel := context.WithTimeout(ctx, leafAskTimeout)
	defer cancel()
	var ca provapi.CertAuthority
	if create {
		ca, _, err = s.o.Authority.Ensure(actx, env)
	} else {
		ca, err = s.o.Authority.Peek(actx, env)
	}
	if err != nil {
		return cur, err
	}
	ri := rootInfoOf(ca, s.now())
	s.setRoot(env, ri)
	return ri, nil
}

func (s *Service) setRoot(env string, ri rootInfo) {
	s.rootMu.Lock()
	prev := s.roots[env]
	if ri.present() {
		s.roots[env] = ri
	} else {
		delete(s.roots, env)
	}
	s.rootMu.Unlock()
	// What the inspection CA signed (the leaves the daemon holds) is not served under another one.
	if prev.insp.fp != "" && prev.insp.fp != ri.insp.fp {
		s.leaves.forget(env)
	}
	if (prev.insp.fp != "" && prev.insp.fp != ri.insp.fp) || (prev.env.fp != "" && prev.env.fp != ri.env.fp) {
		s.rulesChanged()
	}
}

// noteRootChanged is the cache's: the plugin served a leaf under another root than the one it knew, so the machines are given the new one now.
func (s *Service) noteRootChanged(env string) {
	s.rootMu.Lock()
	delete(s.roots, env)
	s.rootMu.Unlock()
	s.rulesChanged()
}
