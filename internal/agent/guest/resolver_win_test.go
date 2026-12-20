package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The Windows pointer with fakes: the interfaces' resolvers (what netManager does with netsh), the DNS Client's cache and the system's lookup.
// Nothing here runs Windows: that the real parts work there is UNPROVEN (design, "As built: phase 5a").

type fakeWinNet struct {
	calls  [][]string
	ifaces int
	fail   string
	// current is what the interfaces have now.
	current []string
}

func (f *fakeWinNet) setResolverDNS(servers []string) dnsOutcome {
	f.calls = append(f.calls, slices.Clone(servers))
	if len(servers) == 0 {
		f.current = nil
		return dnsOutcome{Interfaces: f.ifaces}
	}
	if f.fail != "" {
		return dnsOutcome{Interfaces: f.ifaces, Warnings: []string{f.fail}}
	}
	if f.ifaces == 0 {
		return dnsOutcome{Warnings: []string{"the machine has no interface with a fixed address to set the resolver on"}}
	}
	f.current = slices.Clone(servers)
	return dnsOutcome{Set: true, Interfaces: f.ifaces}
}

type winRig struct {
	t      *testing.T
	dir    string
	hosts  string
	net    *fakeWinNet
	p      *winPointer
	m      *resolverManager
	flushs int
	// answer is what the system's lookup of the probe returns.
	answer []netip.Addr
	err    error
}

const winHostsBefore = "# Copyright (c) Microsoft Corp.\r\n127.0.0.1 localhost\r\n"

func newWinRig(t *testing.T) *winRig {
	dir := t.TempDir()
	r := &winRig{t: t, dir: dir, hosts: filepath.Join(dir, "hosts"), net: &fakeWinNet{ifaces: 1}, answer: []netip.Addr{netip.MustParseAddr("127.0.0.57")}}
	if err := os.WriteFile(r.hosts, []byte(winHostsBefore), 0o644); err != nil {
		t.Fatal(err)
	}
	r.p = &winPointer{net: r.net,
		flush: func() error { r.flushs++; return nil },
		lookup: func(ctx context.Context, name string) ([]netip.Addr, error) {
			if !strings.HasPrefix(name, "wei-probe.") {
				t.Errorf("the probe asked for %q", name)
			}
			return r.answer, r.err
		}}
	st := filepath.Join(dir, "state")
	_ = os.MkdirAll(st, 0o700)
	r.m = newResolverManager(st, r.hosts, nil)
	r.m.pt = r.p
	r.m.listenAddr = func(string) string { return "127.0.0.1:0" }
	r.m.tick = 50 * time.Millisecond
	r.m.fwd.awaitHost = 20 * time.Millisecond
	t.Cleanup(r.m.close)
	return r
}

func (r *winRig) read() string {
	b, err := os.ReadFile(r.hosts)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func (r *winRig) recheck() {
	r.m.opMu.Lock()
	defer r.m.opMu.Unlock()
	r.m.reconcile()
}

// winCfg is a configuration of the resolver as the host pushes it (resolver_test.go has the same for the tests that are not for Windows).
func winCfg(mode string) api.ResolverConfig {
	c := api.ResolverConfig{Listen: "127.0.0.57", Mode: mode, Zone: testZone, Generation: 3, Search: mode == api.ResolverModeAll,
		Records: []api.ResolverRecord{
			{Name: "web." + testZone, Subtree: true, Addrs: []string{"10.99.1.2"}, Hosts: []string{"web", "web-host"}},
			{Name: "db." + testZone, Subtree: true, Addrs: []string{"10.99.1.3"}, Hosts: []string{"db"}},
			{Name: "api." + testZone, Addrs: []string{"10.99.1.2"}}, // an alias: not in a hosts file
		}}
	if mode == api.ResolverModeAll {
		c.Outward = api.ResolverOutwardNone
	}
	return c
}

func coverageOf(st api.ResolverStatus, target string) (api.EgressCACoverage, bool) {
	for _, c := range st.Coverage {
		if c.Target == target {
			return c, true
		}
	}
	return api.EgressCACoverage{}, false
}

func TestAnIsolatedWindowsMachineIsPointedAtTheResolverThroughItsInterfaces(t *testing.T) {
	r := newWinRig(t)
	st, err := r.m.set(winCfg(api.ResolverModeAll))
	if err != nil {
		t.Fatal(err)
	}
	if st.State != api.ResolverStateOK || st.Pointed != api.ResolverPointedNetsh || !st.Verified || st.Mode != api.ResolverModeAll {
		t.Fatalf("%+v", st)
	}
	if !slices.Equal(r.net.current, []string{"127.0.0.57"}) {
		t.Fatalf("the interfaces' resolvers are %v", r.net.current)
	}
	if got := r.read(); got != winHostsBefore {
		t.Fatalf("the machine is covered: the hosts file must be as it was, not %q", got)
	}
	if r.flushs != 1 {
		t.Fatalf("the DNS Client's cache was flushed %d times when the machine was pointed", r.flushs)
	}
	if c, ok := coverageOf(st, "Windows DNS Client"); !ok || c.State != api.CoverageCovered {
		t.Fatalf("%+v", st.Coverage)
	}
	if c, ok := coverageOf(st, "The system resolver (programs that use getaddrinfo)"); !ok || c.State != api.CoverageCovered {
		t.Fatalf("%+v", st.Coverage)
	}
	if c, ok := coverageOf(st, "Short names (web for web.<zone>)"); !ok || c.State != api.CoverageNot {
		t.Fatalf("a short name does not work on Windows yet, and the status says so: %+v", st.Coverage)
	}
	for _, c := range st.Coverage {
		if strings.HasPrefix(c.Target, "Containers") || strings.Contains(c.Target, "/etc/hosts") {
			t.Errorf("a line for another platform: %+v", c)
		}
	}
	// The same again, and the same records again: no new flush; the records changed: one.
	r.recheck()
	if r.flushs != 1 {
		t.Fatalf("flushed %d times with nothing changed", r.flushs)
	}
	c := winCfg(api.ResolverModeAll)
	c.Generation++
	if _, err := r.m.set(c); err != nil {
		t.Fatal(err)
	}
	if r.flushs != 2 {
		t.Fatalf("flushed %d times after the records changed", r.flushs)
	}
}

func TestAWindowsMachineWhoseResolutionDoesNotReachTheResolverHasTheHostsFileUntilItDoes(t *testing.T) {
	r := newWinRig(t)
	r.err = errors.New("no such host")
	st, err := r.m.set(winCfg(api.ResolverModeAll))
	if err != nil {
		t.Fatal(err)
	}
	if st.State != api.ResolverStateFallback || st.Verified || st.Pointed != api.ResolverPointedNetsh {
		t.Fatalf("%+v", st)
	}
	// The names of the machines are lines of the hosts file, in the file's own line ends, and what was there is as it was.
	got := r.read()
	if !strings.HasPrefix(got, winHostsBefore) || !strings.Contains(got, "10.99.1.2 web web-host web."+testZone+" "+resolverHostsMarker+"\r\n") || !strings.Contains(got, "10.99.1.3 db db."+testZone+" "+resolverHostsMarker+"\r\n") {
		t.Fatalf("%q", got)
	}
	if strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
		t.Fatalf("a bare line feed in a file that has Windows line ends: %q", got)
	}
	if strings.Contains(got, "api."+testZone) {
		t.Fatalf("an alias is not in a hosts file: %q", got)
	}
	if c, ok := coverageOf(st, "hosts file (fallback)"); !ok || c.State != api.CoverageCovered {
		t.Fatalf("%+v", st.Coverage)
	}
	// The machine's resolution now reaches the resolver (the DNS Client took the setting): the lines go, byte for byte as the file was.
	r.err = nil
	r.recheck()
	if st := r.m.status(); st.State != api.ResolverStateOK {
		t.Fatalf("%+v", st)
	}
	if got := r.read(); got != winHostsBefore {
		t.Fatalf("%q", got)
	}
}

func TestAProbeThatReturnsAnotherAnswerIsNotCovered(t *testing.T) {
	r := newWinRig(t)
	r.answer = []netip.Addr{netip.MustParseAddr("10.0.0.9")}
	st, _ := r.m.set(winCfg(api.ResolverModeAll))
	if st.State != api.ResolverStateFallback || st.Verified {
		t.Fatalf("%+v", st)
	}
	r.answer = []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.57")}
	r.recheck()
	if st := r.m.status(); st.State != api.ResolverStateOK {
		t.Fatalf("an address in its 4-in-6 form is the same address: %+v", st)
	}
}

func TestNoInterfaceToSetMeansTheHostsFallbackAndTheReasonIsSaid(t *testing.T) {
	r := newWinRig(t)
	r.net.ifaces = 0
	st, err := r.m.set(winCfg(api.ResolverModeAll))
	if err != nil {
		t.Fatal(err)
	}
	if st.State != api.ResolverStateFallback || st.Pointed != api.ResolverPointedHosts || r.flushs != 0 {
		t.Fatalf("%+v (flushed %d)", st, r.flushs)
	}
	if c, ok := coverageOf(st, "Windows DNS Client"); !ok || c.State != api.CoverageNot || !strings.Contains(c.Detail, "no interface") {
		t.Fatalf("%+v", st.Coverage)
	}
	if !strings.Contains(strings.Join(st.Warnings, "|"), "no interface with a fixed address") {
		t.Fatalf("%v", st.Warnings)
	}
	if !strings.Contains(r.read(), resolverHostsMarker) {
		t.Fatal("the names are in the hosts file meanwhile")
	}
}

func TestAFailedNetshIsReportedAndTheMachineIsNotCovered(t *testing.T) {
	r := newWinRig(t)
	r.net.fail = "dns: set the resolvers of Ethernet 2: netsh: exit status 1: The filename, directory name, or volume label syntax is incorrect."
	st, _ := r.m.set(winCfg(api.ResolverModeAll))
	if st.State != api.ResolverStateFallback || st.Pointed != api.ResolverPointedHosts || !strings.Contains(strings.Join(st.Warnings, "|"), "netsh") {
		t.Fatalf("%+v", st)
	}
}

func TestRemovingTheResolverOfAWindowsMachineGivesTheInterfacesBackAndTheHostsFileToo(t *testing.T) {
	r := newWinRig(t)
	r.err = errors.New("not yet")
	if _, err := r.m.set(winCfg(api.ResolverModeAll)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.read(), resolverHostsMarker) {
		t.Fatal("no fallback lines to take away")
	}
	flushed := r.flushs
	st, err := r.m.remove()
	if err != nil || st.State != api.ResolverStateOff {
		t.Fatalf("%v %+v", err, st)
	}
	if len(r.net.current) != 0 || len(r.net.calls) == 0 || len(r.net.calls[len(r.net.calls)-1]) != 0 {
		t.Fatalf("the interfaces were not given back: %v %v", r.net.current, r.net.calls)
	}
	if r.read() != winHostsBefore {
		t.Fatalf("%q", r.read())
	}
	if r.flushs != flushed+1 {
		t.Fatal("the DNS Client's cache keeps names of a resolver that is gone")
	}
	// Nothing was pointed: nothing to flush the second time.
	if _, err := r.m.remove(); err != nil || r.flushs != flushed+1 {
		t.Fatalf("%v %d", err, r.flushs)
	}
}

func TestAWindowsMachineThatIsNotIsolatedIsRefusedNamingTheFieldAndTouchesNothing(t *testing.T) {
	r := newWinRig(t)
	_, err := r.m.set(winCfg(api.ResolverModeZone))
	var coded errCoded
	if !errors.As(err, &coded) || coded.status != http.StatusConflict || coded.code != api.CodeUnsupported || !strings.HasPrefix(coded.msg, "mode:") || !strings.Contains(coded.msg, "NRPT") {
		t.Fatalf("%v", err)
	}
	if len(r.net.calls) != 0 || r.read() != winHostsBefore || r.flushs != 0 {
		t.Fatalf("a refused request changed the machine: %v %q", r.net.calls, r.read())
	}
	if st := r.m.status(); st.State != api.ResolverStateOff {
		t.Fatalf("%+v", st)
	}
}

func TestAMachineThatLeavesIsolationHasWhatTheResolverDidPutBack(t *testing.T) {
	r := newWinRig(t)
	if _, err := r.m.set(winCfg(api.ResolverModeAll)); err != nil {
		t.Fatal(err)
	}
	if len(r.net.current) == 0 {
		t.Fatal("not pointed")
	}
	if _, err := r.m.set(winCfg(api.ResolverModeZone)); err == nil {
		t.Fatal("refused")
	}
	if len(r.net.current) != 0 || r.m.status().State != api.ResolverStateOff {
		t.Fatalf("the resolver of the isolated machine stayed: %v %+v", r.net.current, r.m.status())
	}
	if _, err := os.Stat(r.m.path); err == nil {
		t.Fatal("the kept configuration of the isolated machine is still there, and a restart of the agent would use it")
	}
}

func TestTheAPIOfAWindowsResolverAnswers409UnsupportedForAMachineThatIsNotIsolated(t *testing.T) {
	r := newWinRig(t)
	s := &Server{resolver: r.m}
	body, _ := json.Marshal(winCfg(api.ResolverModeZone))
	w := httptest.NewRecorder()
	s.hResolverPut(w, httptest.NewRequest(http.MethodPut, api.PathResolver, bytes.NewReader(body)))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"`+api.CodeUnsupported+`"`) || !strings.Contains(w.Body.String(), "mode:") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestTheProbeNeedsALookupAndTheResolverAnswer(t *testing.T) {
	p := &winPointer{}
	if err := p.probe(winCfg(api.ResolverModeAll)); err == nil {
		t.Fatal("no lookup, no probe")
	}
	if p.resolvConf() != "" || p.hasContainers() || p.hostsTarget() != "hosts file (fallback)" {
		t.Fatal("the labels of a Windows machine")
	}
}

func TestTheListenProblemIsSaidInWordsOnEveryPlatform(t *testing.T) {
	for _, tc := range []struct{ err, want string }{
		{"listen udp 127.0.0.57:53: bind: address already in use", "already in use by another program"},
		{"listen udp 127.0.0.57:53: bind: Only one usage of each socket address (protocol/network address/port) is normally permitted.", "already in use by another program"},
		{"listen udp 127.0.0.57:53: bind: permission denied", "no permission to listen"},
		{"listen udp 127.0.0.57:53: bind: An attempt was made to access a socket in a way forbidden by its access permissions.", "no permission to listen"},
		{"listen udp 127.0.0.57:53: bind: cannot assign requested address", "is not an address of this machine's loopback"},
		{"listen udp 127.0.0.57:53: bind: The requested address is not valid in its context.", "is not an address of this machine's loopback"},
		{"something else", "something else"},
	} {
		if got := listenProblem(errors.New(tc.err), "127.0.0.57:53", "127.0.0.57"); !strings.Contains(got, tc.want) {
			t.Errorf("%q: %q", tc.err, got)
		}
	}
}

func TestTheHostsFallbackKeepsTheLineEndsOfTheFile(t *testing.T) {
	entries := []api.HostEntry{{Address: "10.99.1.2", Names: []string{"web", "web.lab.wei.internal"}}}
	out := UpdateResolverHostsBlockEOL(winHostsBefore, entries)
	if out != winHostsBefore+"10.99.1.2 web web.lab.wei.internal "+resolverHostsMarker+"\r\n" {
		t.Fatalf("%q", out)
	}
	if again := UpdateResolverHostsBlockEOL(out, entries); again != out {
		t.Fatalf("not idempotent: %q", again)
	}
	if gone := UpdateResolverHostsBlockEOL(out, nil); gone != winHostsBefore {
		t.Fatalf("%q", gone)
	}
	// A file with Unix line ends keeps them, and a file with none yet gets them as the other function does.
	unix := "127.0.0.1 localhost\n"
	if got := UpdateResolverHostsBlockEOL(unix, entries); got != UpdateResolverHostsBlock(unix, entries) || strings.Contains(got, "\r") {
		t.Fatalf("%q", got)
	}
	// The peers' block keeps working as it did.
	peers := UpdateHostsBlockEOL(winHostsBefore, entries)
	if peers != winHostsBefore+"10.99.1.2 web web.lab.wei.internal "+peersMarker+"\r\n" {
		t.Fatalf("%q", peers)
	}
	// Two blocks in one file do not replace each other's lines.
	both := UpdateResolverHostsBlockEOL(peers, entries)
	if strings.Count(both, "\r\n") != 4 || UpdateHostsBlockEOL(both, nil) != winHostsBefore+"10.99.1.2 web web.lab.wei.internal "+resolverHostsMarker+"\r\n" {
		t.Fatalf("%q", both)
	}
}

func TestTheResolversOfTheInterfacesAreTheAgentsOwnWhileItIsPointedAtIt(t *testing.T) {
	s := netState{DNS: []string{"10.99.1.1"}}
	if got := s.dnsWanted(); !slices.Equal(got, []string{"10.99.1.1"}) {
		t.Fatalf("%v", got)
	}
	s.ResolverDNS = []string{"127.0.0.57"}
	if got := s.dnsWanted(); !slices.Equal(got, []string{"127.0.0.57"}) {
		t.Fatalf("%v", got)
	}
	// It is kept across a restart of the agent.
	b, _ := json.Marshal(s)
	var back netState
	if err := json.Unmarshal(b, &back); err != nil || !slices.Equal(back.ResolverDNS, []string{"127.0.0.57"}) {
		t.Fatalf("%v %s", err, b)
	}
	// And it is reconciled as any list is: set on the interface, and given back when it goes.
	d := &fakeDNS{current: map[string][]string{}}
	set := map[string][]string{}
	if c, err := reconcileDNS(d, "m", "Ethernet 2", true, s.dnsWanted(), set); err != nil || !c || !slices.Equal(d.current["Ethernet 2"], []string{"127.0.0.57"}) {
		t.Fatalf("%v %v %v", c, err, d.current)
	}
	s.ResolverDNS = nil
	if c, err := reconcileDNS(d, "m", "Ethernet 2", true, s.dnsWanted(), set); err != nil || !c || !slices.Equal(d.current["Ethernet 2"], []string{"10.99.1.1"}) {
		t.Fatalf("the host's list comes back when the resolver goes: %v %v %v", c, err, d.current)
	}
}
