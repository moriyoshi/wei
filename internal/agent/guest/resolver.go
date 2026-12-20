package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The agent's resolver (api/resolver.go, .agents/docs/design/agent-resolver.md, phase 1). This file is what does not depend on the system: the
// manager that keeps the configuration, the sockets (resolver_dns.go) and the status, the probe, and the hosts file's fallback lines. What
// does depend on it is how the machine's resolution is pointed at the resolver (resolver_point_unix.go; resolver_win.go for Windows, phase 5a).
//
// The machine is covered when the agent resolved its probe name through the machine's own resolv.conf and got the resolver's answer. While it
// is not, the agent writes the exact names of the records as lines of /etc/hosts (a hosts line beats the DNS in glibc and musl, so they are
// there only while the resolver does not cover the machine) and says so in the status.

// resolverPointer makes the machine's resolution go to the resolver and takes that away. Both are idempotent, write only what carries the agent's
// marker, and never touch anything else.
type resolverPointer interface {
	point(c api.ResolverConfig) pointOutcome
	unpoint() []string
	// resolvConf is the file the machine's libraries read (the probe reads it).
	resolvConf() string
}

// pointOutcome is what pointing did.
type pointOutcome struct {
	pointed  string // api.ResolverPointed...
	coverage []api.EgressCACoverage
	warnings []string
	// changed names the files of the machine's resolution that pointing had to write or remove (the manager tells a displacement from it).
	changed []string
}

// A pointer may also say, by methods the manager looks for, what is different on its platform (resolver_win.go has them; the Unix pointers have none):
//
//	unsupported(c) string  why this pointer can't serve a configuration (a Windows machine that is not isolated, until NRPT is built), or ""
//	probe(c) error         how the machine's own resolution is asked for the probe name (Windows has no resolv.conf to read)
//	hostsTarget() string   what the coverage list calls the hosts file
//	revive()               has the machine's resolution read its files again (systemd-resolved is restarted)
//	hasContainers() bool   whether the coverage list has the containers' line (Docker's default bridge is a Linux matter)
type (
	modeChecker interface {
		unsupported(c api.ResolverConfig) string
	}
	prober interface {
		probe(c api.ResolverConfig) error
	}
	hostsNamer interface{ hostsTarget() string }
	// reviver has the machine's resolution read its files again, after the probe found that it does not reach the resolver although they are in place.
	reviver interface{ revive() }
	boxer   interface{ hasContainers() bool }
)

func (m *resolverManager) hostsTarget() string {
	if h, ok := m.pt.(hostsNamer); ok {
		return h.hostsTarget()
	}
	return "/etc/hosts (fallback)"
}

type resolverSaved struct {
	Config api.ResolverConfig `json:"config"`
	SetAt  time.Time          `json:"set_at"`
}

// errResolverRefused is a refusal that names its field.
type errResolverRefused struct{ msg string }

func (e errResolverRefused) Error() string { return e.msg }

type resolverManager struct {
	path string
	log  *log.Logger
	// pt points the system at the resolver; nil where the platform can't.
	pt        resolverPointer
	hostsFile string
	eng       *dnsEngine
	own       *ownAddrs
	// fwd is the control session to the host and the questions in flight on it.
	fwd *forwarder
	// listenAddr is where to bind for an address of the configuration (tests listen on port 0 of the loopback).
	listenAddr func(listen string) string
	// probeFn asks the machine's own resolution for the probe name; nil is probeResolvConf. A test replaces it.
	probeFn func(c api.ResolverConfig, listen string) error
	tick    time.Duration
	now     func() time.Time
	// onCover is told when the resolver starts or stops covering the machine (the relays' hosts lines follow it).
	onCover func()

	opMu sync.Mutex // one change of the machine's files at a time (a set, a remove, a re-check)

	mu         sync.Mutex
	cfg        *api.ResolverConfig
	setAt      time.Time
	srv        *dnsServer
	srvAddr    string // where it is bound (the system's choice of a port, in a test)
	srvWant    string // the address that was asked for
	problem    string
	local      map[string][]netip.Addr // the names the agent itself answers (a relay's name)
	pointed    string
	cover      []api.EgressCACoverage
	warns      []string
	verified   bool
	verifiedAt time.Time
	covering   bool
	hostsOn    bool
	// lastPointed is the configuration the machine was last pointed with (nil: not pointed at the resolver); a file that had to be written again
	// for the same configuration was displaced (resolver_watch.go).
	// lastHow is how it was pointed (the outcome's `pointed`) and owned the files that the pointings of that way have written: a file that the
	// agent writes for the first time because something it looked at changed (a network link that came up, NetworkManager that started: the boot
	// of a machine does that) is not one that something else displaced.
	lastPointed    *api.ResolverConfig
	lastHow        string
	owned          map[string]bool
	displacedAt    time.Time
	displacedFiles []string
	recent         []time.Time
	// newWatcher makes the watcher of the files the agent keeps (nil, or one that returns nil: there is none).
	newWatcher func() fileWatcher
	// rewatch makes the watcher watch the directories of the files as they are now (set by run, nil before it and where there is no watcher). Every
	// pointing calls it: a configuration that arrives with set makes directories (resolved.conf.d) that the check of an agent which found nothing to
	// do had no way to watch, and until the next check (30 s) nobody would have seen the drop-in removed (found on a real Incus,
	// `egress_resolver_displaced`, which took 12 s to see it).
	rewatch func()
}

func newResolverManager(stateDir, hostsFile string, lg *log.Logger) *resolverManager {
	m := &resolverManager{path: filepath.Join(stateDir, "resolver.json"), log: lg, hostsFile: hostsFile, eng: newDNSEngine(nil), own: &ownAddrs{},
		pt: newResolverPointer(), tick: 30 * time.Second, now: time.Now, local: map[string][]netip.Addr{}, newWatcher: newFileWatcher}
	m.listenAddr = func(l string) string { return net.JoinHostPort(l, "53") }
	m.fwd = newForwarder(&m.eng.ctr, m.holdTime)
	m.eng.fwd = m.fwd
	if k, ok := m.pt.(interface{ keepIn(string) }); ok {
		k.keepIn(stateDir)
	}
	return m
}

// configure applies the options that are for tests and the fake guest (see Options.ResolverListen).
func (m *resolverManager) configure(o Options) {
	if o.HostsFile != "" {
		m.hostsFile = o.HostsFile
	}
	if o.ResolverTick > 0 {
		m.tick = o.ResolverTick
	}
	if o.ResolverListen == nil {
		return
	}
	m.listenAddr = o.ResolverListen
	if p := rootedPointer(o.EgressRoot); p != nil {
		m.pt = p
	}
	m.probeFn = func(c api.ResolverConfig, listen string) error {
		// Where the files are not the system's, the probe checks that the file names the resolver, and asks the resolver where it is.
		b, err := os.ReadFile(m.pt.resolvConf())
		if err != nil {
			return err
		}
		if !strings.Contains(string(b), "nameserver "+c.Listen+"\n") {
			return fmt.Errorf("%s does not name the resolver", m.pt.resolvConf())
		}
		m.mu.Lock()
		addr := m.srvAddr
		m.mu.Unlock()
		return probeServer(addr, probeName(c.Zone), netip.MustParseAddr(c.Listen))
	}
}

// holdTime is how long the host may hold a lookup for a person, from the configuration.
func (m *resolverManager) holdTime() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := api.ResolverHoldDefault
	if m.cfg != nil && m.cfg.Hold > 0 {
		h = m.cfg.Hold
	}
	return time.Duration(h) * time.Second
}

// wantsControl says whether the machine has outward names: a resolver in mode "all".
func (m *resolverManager) wantsControl() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg != nil && m.cfg.Mode == api.ResolverModeAll
}

func (m *resolverManager) logf(f string, a ...any) {
	if m.log != nil {
		m.log.Printf(f, a...)
	}
}

func (m *resolverManager) supported() bool { return m.pt != nil }

// probeName is the name the agent looks up to see that the machine's resolution reaches it.
func probeName(zone string) string { return "wei-probe." + zone }

// table makes the answers' table of the configuration.
func (m *resolverManager) tableLocked(c api.ResolverConfig) *resTable {
	local := map[string][]netip.Addr{probeName(c.Zone): {netip.MustParseAddr(c.Listen)}}
	for n, a := range m.local {
		local[n] = a
	}
	return newResTable(c, local)
}

// ---- the local names (a relay's) ----

// setLocal makes the agent answer a name by 127.0.0.1 (a relay with a host name). The relay manager calls it, and says whether to write the name's
// hosts line by asking handles.
func (m *resolverManager) setLocal(host string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.local[host] = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	if m.cfg != nil {
		m.eng.table.Store(m.tableLocked(*m.cfg))
	}
}

func (m *resolverManager) clearLocal(host string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.local, host)
	if m.cfg != nil {
		m.eng.table.Store(m.tableLocked(*m.cfg))
	}
}

// handles says whether the resolver answers the name now, so that a hosts line for it is not wanted: it covers the machine and the name is in its zone.
func (m *resolverManager) handles(host string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg != nil && m.covering && (host == m.cfg.Zone || strings.HasSuffix(host, "."+m.cfg.Zone))
}

// ---- the configuration ----

func (m *resolverManager) set(c api.ResolverConfig) (api.ResolverStatus, error) {
	if m.pt == nil {
		return api.ResolverStatus{}, errCoded{status: http.StatusConflict, code: api.CodeUnsupported, msg: "this machine can't have the resolver yet"}
	}
	if err := c.Validate(); err != nil {
		return api.ResolverStatus{}, errResolverRefused{err.Error()}
	}
	if mc, ok := m.pt.(modeChecker); ok {
		if why := mc.unsupported(c); why != "" {
			// What an earlier configuration pointed the machine at is put back: the host asked for something else now (a machine that was isolated
			// and is not), and the resolver of the former one would answer for names it no longer owns.
			m.mu.Lock()
			had := m.cfg != nil
			m.mu.Unlock()
			if had {
				_, _ = m.remove()
			}
			return api.ResolverStatus{}, errCoded{status: http.StatusConflict, code: api.CodeUnsupported, msg: why}
		}
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	same := m.cfg != nil && reflect.DeepEqual(*m.cfg, c)
	m.cfg = &c
	if !same {
		m.setAt = m.now()
	}
	m.mu.Unlock()
	if !same {
		b, _ := json.Marshal(resolverSaved{Config: c, SetAt: m.setAt})
		if err := writeFileAtomic(m.path, b, 0o600); err != nil {
			m.logf("resolver: the configuration is not kept: %v", err)
		}
	}
	m.reconcile()
	return m.status(), nil
}

func (m *resolverManager) remove() (api.ResolverStatus, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	m.cfg = nil
	srv := m.srv
	m.srv, m.srvAddr, m.srvWant, m.problem = nil, "", "", ""
	m.pointed, m.cover, m.warns, m.verified, m.covering = "", nil, nil, false, false
	m.lastPointed, m.owned = nil, nil
	m.eng.table.Store(nil)
	m.mu.Unlock()
	m.fwd.close()
	if srv != nil {
		srv.stop()
	}
	var warns []string
	if m.pt != nil {
		warns = m.pt.unpoint()
	}
	m.writeHosts(nil)
	_ = os.Remove(m.path)
	m.notifyCover()
	st := m.status()
	st.Warnings = append(st.Warnings, warns...)
	return st, nil
}

// restore starts the resolver again from what was kept (the agent was restarted, or the machine rebooted): the sockets and the answers at
// once, the pointing in the first re-check (run).
func (m *resolverManager) restore() {
	if m.pt == nil {
		return
	}
	b, err := os.ReadFile(m.path)
	if err != nil {
		return
	}
	var s resolverSaved
	if json.Unmarshal(b, &s) != nil || s.Config.Validate() != nil {
		m.logf("resolver: the kept configuration is not usable and is ignored")
		return
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	m.cfg, m.setAt = &s.Config, s.SetAt
	m.startServerLocked()
	m.mu.Unlock()
}

func (m *resolverManager) close() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	srv := m.srv
	m.srv, m.srvAddr, m.srvWant = nil, "", ""
	m.mu.Unlock()
	m.fwd.close()
	if srv != nil {
		srv.stop()
	}
}

// startServerLocked makes the sockets and the answers' table for the configuration, or says why not.
func (m *resolverManager) startServerLocked() {
	c := *m.cfg
	want := m.listenAddr(c.Listen)
	if m.srv != nil && m.srvWant == want {
		m.eng.table.Store(m.tableLocked(c))
		return
	}
	if m.srv != nil {
		m.srv.stop()
		m.srv, m.srvAddr, m.srvWant = nil, "", ""
	}
	m.eng.table.Store(m.tableLocked(c))
	srv, err := startDNS(m.eng, want, m.own)
	if err != nil {
		why := listenProblem(err, want, c.Listen)
		m.problem = why
		m.logf("resolver: listen %s: %v", want, err)
		return
	}
	m.srv, m.srvAddr, m.srvWant, m.problem = srv, srv.addr(), want, ""
}

// pointsAtResolver says whether a pointing is one that sends the machine's lookups to the resolver (and so is worth a probe).
func pointsAtResolver(pointed string) bool {
	switch pointed {
	case api.ResolverPointedResolved, api.ResolverPointedFile, api.ResolverPointedNetsh:
		return true
	}
	return false
}

// listenProblem says in words why the resolver could not listen on want (the address it was asked for is listen): the texts of the Unix errors
// and of the Windows ones (WSAEADDRINUSE, WSAEACCES, WSAEADDRNOTAVAIL, which Go spells out in its own words).
func listenProblem(err error, want, listen string) string {
	why := err.Error()
	switch low := strings.ToLower(why); {
	case strings.Contains(low, "address already in use"), strings.Contains(low, "only one usage of each socket address"):
		return want + " is already in use by another program in the machine"
	case strings.Contains(low, "permission denied"), strings.Contains(low, "forbidden by its access permissions"):
		return "the agent has no permission to listen on " + want
	case strings.Contains(low, "cannot assign requested address"), strings.Contains(low, "requested address is not valid in its context"):
		return listen + " is not an address of this machine's loopback"
	}
	return why
}

// reconcile brings the machine's files in line with the configuration: the sockets, the pointing, the probe and the hosts lines. It is called
// with opMu held.
func (m *resolverManager) reconcile() {
	m.mu.Lock()
	if m.cfg == nil {
		rewatch := m.rewatch
		m.mu.Unlock()
		if rewatch != nil {
			rewatch()
		}
		return
	}
	c := *m.cfg
	m.startServerLocked()
	up := m.srv != nil
	m.mu.Unlock()

	var out pointOutcome
	if up {
		out = m.pt.point(c)
		// The pointing may have made an interface (the agent's link, whose address resolved may use as the source of its questions).
		m.own.reset()
	} else {
		out = pointOutcome{pointed: api.ResolverPointedNone, warnings: m.pt.unpoint()}
	}
	verified, covering := false, false
	if up && pointsAtResolver(out.pointed) {
		err := m.runProbe(c)
		if rv, ok := m.pt.(reviver); ok && err != nil && out.pointed == api.ResolverPointedResolved {
			// The files are in place and resolved does not use them: it was not restarted (found on a real Incus, `egress_resolver_zone`: a
			// restart asked while the machine's systemd re-executed itself was lost, and nothing asked again, so the machine stayed on the hosts
			// fallback for good). Asked again, here and at every pass while it fails.
			m.logf("resolver: the probe failed (%v): the machine's resolution is asked to read its files again", err)
			rv.revive()
			err = m.runProbe(c)
		}
		verified = err == nil
		covering = verified
		if err != nil {
			out.warnings = append(out.warnings, "the machine's own resolution did not reach the resolver: "+err.Error())
		}
	}
	var entries []api.HostEntry
	if !covering {
		entries = hostEntries(c)
		if len(entries) > 0 && !pointsAtResolver(out.pointed) {
			out.pointed = api.ResolverPointedHosts
		}
	}
	m.writeHosts(entries)

	m.mu.Lock()
	switch {
	case up && pointsAtResolver(out.pointed):
		// The files stay the agent's when the host sends new records (the configuration changes) and the way is the same; what it writes then is
		// for the new configuration and is not a displacement.
		sameWay := m.lastPointed != nil && m.lastHow == out.pointed
		same := sameWay && reflect.DeepEqual(*m.lastPointed, c)
		if !sameWay || m.owned == nil {
			m.owned = map[string]bool{}
		}
		var again []string
		for _, f := range out.changed {
			if same && m.owned[f] {
				again = append(again, f)
			}
			m.owned[f] = true
		}
		if len(out.changed) > 0 {
			m.logf("resolver: wrote %s (written again: %s)", strings.Join(out.changed, ", "), strings.Join(again, ", "))
		}
		if len(again) > 0 {
			m.recordDisplacementLocked(again)
		}
		cc := c
		m.lastPointed, m.lastHow = &cc, out.pointed
	default:
		m.lastPointed, m.owned = nil, nil
	}
	was := m.covering
	m.pointed, m.warns = out.pointed, out.warnings
	m.verified, m.covering = verified, covering
	if verified {
		m.verifiedAt = m.now()
	}
	m.cover = m.coverageLocked(c, out, verified, up, len(entries) > 0)
	m.hostsOn = len(entries) > 0
	rewatch := m.rewatch
	m.mu.Unlock()
	if rewatch != nil {
		rewatch() // after the pointing, which may have made the directories (resolved.conf.d)
	}
	if was != covering {
		m.notifyCover()
		m.logf("resolver: the machine is %s (%s)", map[bool]string{true: "covered", false: "not covered"}[covering], out.pointed)
	}
}

func (m *resolverManager) notifyCover() {
	if m.onCover != nil {
		m.onCover()
	}
}

// runProbe asks the machine's own resolution for the probe name, a few times (resolved needs a moment after a restart).
func (m *resolverManager) runProbe(c api.ResolverConfig) error {
	probe := m.probeFn
	if pp, ok := m.pt.(prober); ok && probe == nil {
		probe = func(c api.ResolverConfig, _ string) error { return pp.probe(c) }
	}
	if probe == nil {
		probe = func(c api.ResolverConfig, listen string) error {
			return probeResolvConf(m.pt.resolvConf(), 53, probeName(c.Zone), netip.MustParseAddr(c.Listen))
		}
	}
	var err error
	for i := 0; i < 4; i++ {
		if err = probe(c, c.Listen); err == nil {
			return nil
		}
		time.Sleep(time.Duration(i+1) * 150 * time.Millisecond)
	}
	return err
}

// probeResolvConf resolves name through the first nameservers of a resolv.conf (the stub of systemd-resolved, when that is what the file
// says: the whole chain is what is checked) and wants the answer to hold want.
func probeResolvConf(conf string, port int, name string, want netip.Addr) error {
	b, err := os.ReadFile(conf)
	if err != nil {
		return err
	}
	var servers []string
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && f[0] == "nameserver" && len(servers) < 3 {
			servers = append(servers, f[1])
		}
	}
	if len(servers) == 0 {
		return fmt.Errorf("%s has no nameserver", conf)
	}
	var last error
	for _, s := range servers {
		if last = probeServer(net.JoinHostPort(s, fmt.Sprint(port)), name, want); last == nil {
			return nil
		}
	}
	return last
}

func probeServer(addr, name string, want netip.Addr) error {
	n, err := dnsmessage.NewName(name + ".")
	if err != nil {
		return err
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: uint16(time.Now().UnixNano()), RecursionDesired: true})
	_ = b.StartQuestions()
	_ = b.Question(dnsmessage.Question{Name: n, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	msg, err := b.Finish()
	if err != nil {
		return err
	}
	c, err := net.DialTimeout("udp", addr, time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(1500 * time.Millisecond))
	if _, err := c.Write(msg); err != nil {
		return err
	}
	buf := make([]byte, 1500)
	rn, err := c.Read(buf)
	if err != nil {
		return err
	}
	var p dnsmessage.Parser
	h, err := p.Start(buf[:rn])
	if err != nil {
		return err
	}
	if h.RCode != dnsmessage.RCodeSuccess {
		return fmt.Errorf("%s answered %v", addr, h.RCode)
	}
	if err := p.SkipAllQuestions(); err != nil {
		return err
	}
	for {
		r, err := p.Answer()
		if err != nil {
			return fmt.Errorf("%s answered without the address of the probe", addr)
		}
		if a, ok := r.Body.(*dnsmessage.AResource); ok && netip.AddrFrom4(a.A) == want {
			return nil
		}
	}
}

// ---- the hosts file's fallback lines ----

// hostEntries are the lines of the fallback: each record that has short names gets one line (its first IPv4 address, else its first address):
// its short names and its name. A hosts file has no wildcard and no alias, so a record without short names (a grant's name) and every
// subdomain are not in it.
func hostEntries(c api.ResolverConfig) []api.HostEntry {
	var out []api.HostEntry
	seen := map[string]bool{}
	for _, r := range c.Records {
		if len(r.Hosts) == 0 || len(r.Addrs) == 0 {
			continue
		}
		addr := r.Addrs[0]
		for _, a := range r.Addrs {
			if p, err := netip.ParseAddr(a); err == nil && p.Is4() {
				addr = a
				break
			}
		}
		if seen[addr] {
			continue
		}
		seen[addr] = true
		names := append(append([]string{}, r.Hosts...), r.Name)
		out = append(out, api.HostEntry{Address: addr, Names: names})
	}
	return out
}

func (m *resolverManager) writeHosts(entries []api.HostEntry) {
	if m.hostsFile == "" {
		return
	}
	hostsMu.Lock()
	defer hostsMu.Unlock()
	b, err := os.ReadFile(m.hostsFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		m.logf("resolver: hosts: %v", err)
		return
	}
	if err != nil && len(entries) == 0 {
		return
	}
	if out := UpdateResolverHostsBlockEOL(string(b), entries); out != string(b) {
		if err := writeFileAtomic(m.hostsFile, []byte(out), 0o644); err != nil {
			m.logf("resolver: hosts: %v", err)
		}
	}
}

// ---- the status ----

func (m *resolverManager) coverageLocked(c api.ResolverConfig, out pointOutcome, verified, up, hosts bool) []api.EgressCACoverage {
	var cv []api.EgressCACoverage
	switch {
	case verified:
		cv = append(cv, api.EgressCACoverage{Target: "The system resolver (programs that use getaddrinfo)", State: api.CoverageCovered,
			Detail: "the probe " + probeName(c.Zone) + " resolved through " + out.pointed})
	case !up:
		cv = append(cv, api.EgressCACoverage{Target: "The system resolver (programs that use getaddrinfo)", State: api.CoverageNot, Detail: "the resolver is not listening: " + m.problem})
	default:
		cv = append(cv, api.EgressCACoverage{Target: "The system resolver (programs that use getaddrinfo)", State: api.CoverageNot,
			Detail: "the machine's resolution does not reach the agent" + whyNot(out)})
	}
	cv = append(cv, out.coverage...)
	if hosts {
		cv = append(cv, api.EgressCACoverage{Target: m.hostsTarget(), State: api.CoverageCovered,
			Detail: "the names of the machines (not aliases or subdomains) are lines of the file while the resolver does not cover the machine"})
	}
	if c.Mode == api.ResolverModeAll {
		cv = append(cv, api.EgressCACoverage{Target: "Programs with their own DNS (DNS over HTTPS, a server written into the program)", State: api.CoverageNot,
			Detail: "never claimed; their connections are judged as connections"})
	} else {
		cv = append(cv, api.EgressCACoverage{Target: "Programs with their own DNS", State: api.CoverageNot, Detail: "never claimed"})
	}
	if b, ok := m.pt.(boxer); !ok || b.hasContainers() {
		cv = append(cv, api.EgressCACoverage{Target: "Containers inside the machine (Docker, Podman, k3s)", State: api.CoverageNot,
			Detail: "partly: Docker's user-defined networks (what Compose makes) and --network host reach the resolver; Docker's default bridge uses 8.8.8.8 and does not"})
	}
	if len(cv) > api.MaxResolverCoverage {
		cv = cv[:api.MaxResolverCoverage]
	}
	return cv
}

func whyNot(out pointOutcome) string {
	for _, w := range out.warnings {
		return ": " + w
	}
	return ""
}

func (m *resolverManager) status() api.ResolverStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := api.ResolverStatus{State: api.ResolverStateOff, Counters: m.eng.ctr.snapshot()}
	if m.cfg == nil {
		return st
	}
	st.Mode, st.Generation, st.Records = m.cfg.Mode, m.cfg.Generation, len(m.cfg.Records)
	st.RecordsAgeSeconds = int(m.now().Sub(m.setAt) / time.Second)
	st.Listen = m.srvAddr
	st.Pointed, st.Verified, st.Coverage = m.pointed, m.verified, append([]api.EgressCACoverage(nil), m.cover...)
	st.Warnings = append([]string(nil), m.warns...)
	if w := m.displacedWarningLocked(); w != "" {
		st.Warnings = append(st.Warnings, w)
	}
	if !m.displacedAt.IsZero() {
		t := m.displacedAt
		st.DisplacedAt = &t
	}
	if m.verified {
		t := m.verifiedAt
		st.VerifiedAt = &t
	}
	switch {
	case m.srv == nil:
		st.State, st.Problem = api.ResolverStateDown, m.problem
		if st.Problem == "" {
			st.Problem = "not listening yet"
		}
	case m.covering:
		st.State = api.ResolverStateOK
	default:
		st.State = api.ResolverStateFallback
	}
	return st
}

// run re-checks the machine now and then: a resolver that was not up when the agent started (systemd-resolved starts later) is found, and
// a file that something rewrote is written again.
func (m *resolverManager) run(ctx context.Context) {
	var w fileWatcher
	if m.newWatcher != nil && m.pt != nil {
		w = m.newWatcher()
	}
	if w != nil {
		defer w.close()
	}
	targets, _ := m.pt.(watchTargeter)
	if w != nil && targets != nil {
		m.mu.Lock()
		m.rewatch = func() { w.watch(targets.watchTargets()) }
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			m.rewatch = nil
			m.mu.Unlock()
		}()
	}
	do := func() {
		m.opMu.Lock()
		defer m.opMu.Unlock()
		m.reconcile()
	}
	do()
	if w != nil {
		go m.watchLoop(ctx, w, do)
	}
	t := time.NewTicker(m.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			do()
		}
	}
}

// ---- the API ----

func (s *Server) hResolverPut(w http.ResponseWriter, r *http.Request) {
	var c api.ResolverConfig
	r.Body = http.MaxBytesReader(w, r.Body, api.MaxResolverBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		var mbe *http.MaxBytesError
		switch name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); {
		case errors.As(err, &mbe):
			writeErr(w, http.StatusRequestEntityTooLarge, api.CodeTooLarge, fmt.Sprintf("the request is larger than %d bytes", api.MaxResolverBody))
		case ok:
			fail(w, badf("the resolver configuration has no field %s", name))
		default:
			fail(w, badf("invalid JSON: %v", err))
		}
		return
	}
	st, err := s.resolver.set(c)
	if err != nil {
		var ref errResolverRefused
		if errors.As(err, &ref) {
			writeErr(w, http.StatusBadRequest, api.CodeBadRequest, ref.Error())
			return
		}
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) hResolverGet(w http.ResponseWriter, r *http.Request) {
	if !s.resolver.supported() {
		writeErr(w, http.StatusConflict, api.CodeUnsupported, "this machine can't have the resolver yet")
		return
	}
	writeJSON(w, http.StatusOK, s.resolver.status())
}

func (s *Server) hResolverDelete(w http.ResponseWriter, r *http.Request) {
	if !s.resolver.supported() {
		writeErr(w, http.StatusConflict, api.CodeUnsupported, "this machine can't have the resolver yet")
		return
	}
	st, err := s.resolver.remove()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// hResolverControl takes the connection over and runs the host's control session on it: the agent is the session's client and opens a stream for
// every question about a name outside the zone.
func (s *Server) hResolverControl(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), api.ResolverUpgrade) {
		writeErr(w, http.StatusBadRequest, api.CodeBadRequest, "this request needs the header Upgrade: "+api.ResolverUpgrade)
		return
	}
	if !s.resolver.supported() {
		writeErr(w, http.StatusConflict, api.CodeUnsupported, "this machine can't have the resolver yet")
		return
	}
	if !s.resolver.wantsControl() {
		writeErr(w, http.StatusConflict, api.CodeConflict, "the machine's resolver has no names outside its zone: PUT "+api.PathResolver+" with mode "+api.ResolverModeAll+" first")
		return
	}
	rc := http.NewResponseController(w)
	conn, brw, err := rc.Hijack()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, api.CodeInternal, "the connection can't be taken over")
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + api.ResolverUpgrade + "\r\n\r\n"))
	s.resolver.fwd.attach(conn, brw.Reader, s.resolver.logf)
}

// CloseResolver stops the resolver's sockets (the files it wrote stay, as when the agent stops). A fake guest that goes away calls it.
func (s *Server) CloseResolver() { s.resolver.close() }
