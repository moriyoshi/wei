//go:build !windows

package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/moriyoshi/wei/internal/agent/api"
)

type resolverRig struct {
	t     *testing.T
	dir   string
	root  string
	hosts string
	m     *resolverManager
}

// newResolverRig is a resolver in a temporary directory: its files are under root, it listens on a port of the loopback, and its probe asks
// the address it listens on (what the fake guest of the scenarios does).
func newResolverRig(t *testing.T) *resolverRig {
	dir := t.TempDir()
	r := &resolverRig{t: t, dir: dir, root: filepath.Join(dir, "root"), hosts: filepath.Join(dir, "root", "etc", "hosts")}
	if err := os.MkdirAll(filepath.Join(r.root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(r.hosts, []byte("127.0.0.1 localhost\n"), 0o644)
	r.m = r.manager()
	return r
}

func (r *resolverRig) manager() *resolverManager {
	m := newResolverManager(filepath.Join(r.dir, "state"), r.hosts, nil)
	os.MkdirAll(filepath.Join(r.dir, "state"), 0o700)
	m.configure(Options{EgressRoot: r.root, HostsFile: r.hosts, ResolverListen: func(string) string { return "127.0.0.1:0" }, ResolverTick: 50 * time.Millisecond})
	m.fwd.awaitHost = 20 * time.Millisecond // no host is attached in these tests: a name outside the zone is SERVFAIL soon
	return m
}

func (r *resolverRig) read(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func (r *resolverRig) resolvConf() string { return filepath.Join(r.root, "etc", "resolv.conf") }

func (r *resolverRig) set(c api.ResolverConfig) api.ResolverStatus {
	r.t.Helper()
	st, err := r.m.set(c)
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

// lookup asks the resolver, over UDP, as a program in the machine would.
func lookup(t *testing.T, addr, name string, typ dnsmessage.Type) answer {
	t.Helper()
	c, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write(query(t, name, typ, qopts{rd: true})); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1500)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	return parse(t, buf[:n])
}

func machineCfg(mode string) api.ResolverConfig {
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

func TestAnIsolatedMachineIsCoveredAndAnswersItsZone(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	st := r.set(machineCfg(api.ResolverModeAll))
	if st.State != api.ResolverStateOK || st.Pointed != api.ResolverPointedFile || !st.Verified || st.VerifiedAt == nil || st.Records != 3 || st.Generation != 3 || st.Mode != api.ResolverModeAll {
		t.Fatalf("%+v", st)
	}
	if got := r.read(r.resolvConf()); got != resolverPointMarker+"\nnameserver 127.0.0.57\nsearch "+testZone+"\noptions ndots:3\n" {
		t.Fatalf("%q", got)
	}
	if strings.Contains(r.read(r.hosts), resolverHostsMarker) {
		t.Fatal("the machine is covered: there are no hosts lines, which would beat the DNS")
	}
	if a := lookup(t, st.Listen, "api.web."+testZone, dnsmessage.TypeA); len(a.answers) != 1 || a.h.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("a subdomain of a machine: %+v", a)
	}
	// The host is not attached: a name outside the zone is SERVFAIL at once (the library asks again), never a wait for nothing.
	if a := lookup(t, st.Listen, "registry.npmjs.org", dnsmessage.TypeA); a.h.RCode != dnsmessage.RCodeServerFailure {
		t.Fatalf("%v", a.h.RCode)
	}
	if st2 := r.m.status(); st2.Counters.ZoneAnswered < 2 || st2.Counters.Outward != 1 || st2.Counters.DaemonAway != 1 {
		t.Fatalf("%+v", st2.Counters)
	}
	var covered bool
	for _, c := range st.Coverage {
		if strings.HasPrefix(c.Target, "The system resolver") && c.State == api.CoverageCovered {
			covered = true
		}
	}
	if !covered {
		t.Fatalf("%+v", st.Coverage)
	}
}

func TestTheSameConfigurationAgainChangesNothing(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	a := r.set(machineCfg(api.ResolverModeAll))
	conf := r.read(r.resolvConf())
	b := r.set(machineCfg(api.ResolverModeAll))
	if a.Listen != b.Listen || a.State != b.State || a.Pointed != b.Pointed || r.read(r.resolvConf()) != conf {
		t.Fatalf("%+v %+v", a, b)
	}
	if b.RecordsAgeSeconds != 0 {
		t.Fatalf("the age is from the first set: %+v", b)
	}
}

func TestABadConfigurationIsRefusedNamingTheFieldAndKeepsTheOldRecords(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	st := r.set(machineCfg(api.ResolverModeAll))
	for field, mutate := range map[string]func(*api.ResolverConfig){
		"listen":            func(c *api.ResolverConfig) { c.Listen = "10.0.0.1" },
		"mode":              func(c *api.ResolverConfig) { c.Mode = "most" },
		"zone":              func(c *api.ResolverConfig) { c.Zone = "lab.example.com" },
		"records/0/name":    func(c *api.ResolverConfig) { c.Records[0].Name = "web.other.wei.internal" },
		"records/1/addrs/0": func(c *api.ResolverConfig) { c.Records[1].Addrs = []string{"127.0.0.1"} },
		"records/2/ttl":     func(c *api.ResolverConfig) { c.Records[2].TTL = 600 },
		"outward":           func(c *api.ResolverConfig) { c.Outward = "" },
		"records/1/name":    func(c *api.ResolverConfig) { c.Records[1].Name = c.Records[0].Name },
	} {
		c := machineCfg(api.ResolverModeAll)
		mutate(&c)
		_, err := r.m.set(c)
		if err == nil || !strings.HasPrefix(err.Error(), field) {
			t.Errorf("%s: %v", field, err)
		}
	}
	// a zone that is not wei.internal's, a record under the zone's parent, a name with an upper-case letter
	if a := lookup(t, st.Listen, "web."+testZone, dnsmessage.TypeA); len(a.answers) != 1 {
		t.Fatalf("the old records stay: %+v", a)
	}
	if _, err := r.m.set(api.ResolverConfig{Listen: "127.0.0.57", Mode: api.ResolverModeZone, Zone: testZone, Search: true}); err == nil || !strings.HasPrefix(err.Error(), "search") {
		t.Errorf("%v", err)
	}
}

func TestAMachineThatIsNotIsolatedHasItsNamesInTheHostsFileUntilTheResolverCoversIt(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	orig := "nameserver 192.168.0.1\n"
	os.WriteFile(r.resolvConf(), []byte(orig), 0o644)
	st := r.set(machineCfg(api.ResolverModeZone))
	if st.State != api.ResolverStateFallback || st.Pointed != api.ResolverPointedHosts || st.Verified {
		t.Fatalf("%+v", st)
	}
	if r.read(r.resolvConf()) != orig {
		t.Fatal("the person's DNS is not ours to change")
	}
	hosts := r.read(r.hosts)
	for _, want := range []string{"10.99.1.2 web web-host web." + testZone + " # wei-resolver", "10.99.1.3 db db." + testZone + " # wei-resolver", "127.0.0.1 localhost"} {
		if !strings.Contains(hosts, want) {
			t.Errorf("hosts has no %q:\n%s", want, hosts)
		}
	}
	if strings.Contains(hosts, "api."+testZone) {
		t.Errorf("an alias is not in a hosts file:\n%s", hosts)
	}
	// the zone is still answered by the resolver for a program that asks it
	if a := lookup(t, st.Listen, "api."+testZone, dnsmessage.TypeA); len(a.answers) != 1 {
		t.Fatal("zone mode answers the zone")
	}
	if a := lookup(t, st.Listen, "example.org", dnsmessage.TypeA); a.h.RCode != dnsmessage.RCodeRefused {
		t.Fatalf("a name that is not the zone's is not routed here: %v", a.h.RCode)
	}
	var seen bool
	for _, c := range st.Coverage {
		if strings.HasPrefix(c.Target, "/etc/hosts") && c.State == api.CoverageCovered {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("%+v", st.Coverage)
	}
	// records change: a stale line never survives
	c := machineCfg(api.ResolverModeZone)
	c.Generation = 4
	c.Records = c.Records[:1]
	c.Records[0].Addrs = []string{"10.99.1.9"}
	r.set(c)
	hosts = r.read(r.hosts)
	if strings.Contains(hosts, "10.99.1.2") || strings.Contains(hosts, "db") || !strings.Contains(hosts, "10.99.1.9 web web-host web."+testZone) {
		t.Fatalf("%s", hosts)
	}
	// removed: the file is as it was
	if _, err := r.m.remove(); err != nil {
		t.Fatal(err)
	}
	if got := r.read(r.hosts); got != "127.0.0.1 localhost\n" {
		t.Fatalf("%q", got)
	}
}

func TestTheFallbackGoesAndTheCoverageComesWhenTheMachineCanBePointed(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	// A link the agent does not know: no pointing, so the hosts lines.
	os.Symlink("../run/NetworkManager/resolv.conf", r.resolvConf())
	st := r.set(machineCfg(api.ResolverModeAll))
	if st.State != api.ResolverStateFallback || st.Pointed != api.ResolverPointedHosts || !strings.Contains(r.read(r.hosts), "# wei-resolver") || len(st.Warnings) == 0 {
		t.Fatalf("%+v\n%s", st, r.read(r.hosts))
	}
	// The link is replaced by a plain file by somebody (the machine's owner), and the next re-check finds it covered.
	os.Remove(r.resolvConf())
	os.WriteFile(r.resolvConf(), []byte("nameserver 192.168.0.1\n"), 0o644)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.m.run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for r.m.status().State != api.ResolverStateOK && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if st := r.m.status(); st.State != api.ResolverStateOK || st.Pointed != api.ResolverPointedFile {
		t.Fatalf("%+v", st)
	}
	if strings.Contains(r.read(r.hosts), "# wei-resolver") {
		t.Fatal("the fallback lines go as soon as the resolver covers the machine")
	}
}

func TestAFileThatIsRewrittenIsPointedAgainByTheNextCheck(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	r.set(machineCfg(api.ResolverModeAll))
	os.WriteFile(r.resolvConf(), []byte("nameserver 192.168.0.1\n"), 0o644) // dhclient
	if err := r.m.probeFn(*r.m.cfg, ""); err == nil {
		t.Fatal("the probe notices the file is not ours")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.m.run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.HasPrefix(r.read(r.resolvConf()), resolverPointMarker) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.HasPrefix(r.read(r.resolvConf()), resolverPointMarker) || r.m.status().State != api.ResolverStateOK {
		t.Fatalf("%q %+v", r.read(r.resolvConf()), r.m.status())
	}
}

func TestWhenThePortIsTakenTheMachineIsDownAndIsNotPointedAtIt(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	tc, err := net.Listen("tcp", pc.LocalAddr().String())
	if err != nil {
		t.Skip("the port of the packet socket is taken over TCP")
	}
	defer tc.Close()
	r.m.listenAddr = func(string) string { return pc.LocalAddr().String() }
	orig := "nameserver 192.168.0.1\n"
	os.WriteFile(r.resolvConf(), []byte(orig), 0o644)
	st := r.set(machineCfg(api.ResolverModeAll))
	if st.State != api.ResolverStateDown || !strings.Contains(st.Problem, "already in use") || st.Pointed != api.ResolverPointedHosts {
		t.Fatalf("%+v", st)
	}
	if r.read(r.resolvConf()) != orig {
		t.Fatal("a machine is never pointed at a resolver that is not there")
	}
	if !strings.Contains(r.read(r.hosts), "web.lab.wei.internal # wei-resolver") {
		t.Fatalf("names are in the hosts file all the same:\n%s", r.read(r.hosts))
	}
}

func TestRemovingTheResolverPutsEverythingBack(t *testing.T) {
	r := newResolverRig(t)
	orig := "# dhclient\nnameserver 192.168.0.1\n"
	os.WriteFile(r.resolvConf(), []byte(orig), 0o644)
	st := r.set(machineCfg(api.ResolverModeAll))
	if _, err := r.m.remove(); err != nil {
		t.Fatal(err)
	}
	if r.read(r.resolvConf()) != orig || r.read(r.hosts) != "127.0.0.1 localhost\n" {
		t.Fatalf("%q %q", r.read(r.resolvConf()), r.read(r.hosts))
	}
	if st := r.m.status(); st.State != api.ResolverStateOff {
		t.Fatalf("%+v", st)
	}
	c, err := net.DialTimeout("tcp", st.Listen, 300*time.Millisecond)
	if err == nil {
		c.Close()
		t.Fatal("the socket is closed")
	}
	if _, err := os.Stat(filepath.Join(r.dir, "state", "resolver.json")); err == nil {
		t.Fatal("what was kept is gone")
	}
}

func TestTheResolverAnswersFromWhatWasKeptAfterARestartOfTheAgent(t *testing.T) {
	r := newResolverRig(t)
	st := r.set(machineCfg(api.ResolverModeAll))
	r.m.close() // the agent stops: the files stay as they are
	if !strings.HasPrefix(r.read(r.resolvConf()), resolverPointMarker) {
		t.Fatal("the pointing stays when the agent stops (there is no other server in the file)")
	}
	m2 := r.manager()
	m2.restore()
	defer m2.close()
	s2 := m2.status()
	if s2.State != api.ResolverStateFallback && s2.State != api.ResolverStateOK || s2.Listen == "" || s2.Generation != 3 || s2.Records != 3 {
		t.Fatalf("%+v", s2)
	}
	if a := lookup(t, s2.Listen, "web."+testZone, dnsmessage.TypeA); len(a.answers) != 1 {
		t.Fatalf("answered before the daemon is back: %+v", a)
	}
	_ = st
}

func TestARelaysNameIsAnsweredByTheResolverAndHasAHostsLineOnlyWhileItDoesNot(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	rm := &relayManager{root: filepath.Join(r.dir, "relays"), hostsFile: r.hosts, relays: map[string]*relayEntry{}, names: r.m}
	r.m.onCover = rm.syncHostLines
	host := "gossip." + testZone

	// no resolver: the hosts line, as it always was
	undo, err := rm.setRelayHost("gossip", host, 7000)
	if err != nil {
		t.Fatal(err)
	}
	rm.relays["gossip"] = &relayEntry{name: "gossip", host: host, ln: nopListener{}}
	if !strings.Contains(r.read(r.hosts), "127.0.0.1 "+host+" # wei-relay-gossip") {
		t.Fatalf("%s", r.read(r.hosts))
	}
	// the resolver covers the machine: the line goes, and the name resolves to the loopback
	st := r.set(machineCfg(api.ResolverModeAll))
	// set returns after the probe: the coverage is settled and the line has followed it (a line that stays means the resolver is not covering, and
	// the status says why).
	if strings.Contains(r.read(r.hosts), "wei-relay-gossip") {
		t.Fatalf("the machine is covered, so the relay's line goes:\n%s\n%+v", r.read(r.hosts), st)
	}
	if a := lookup(t, st.Listen, host, dnsmessage.TypeA); len(a.answers) != 1 || addrsOf(a)[0] != "127.0.0.1" {
		t.Fatalf("%+v", a)
	}
	// a relay made while it covers: no line
	undo2, _ := rm.setRelayHost("other", "other."+testZone, 7001)
	if strings.Contains(r.read(r.hosts), "wei-relay-other") {
		t.Fatal("no line while covered")
	}
	undo2()
	// the resolver is removed: the line comes back
	if _, err := r.m.remove(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.read(r.hosts), "127.0.0.1 "+host+" # wei-relay-gossip") {
		t.Fatalf("the name has no resolver, so the line is back:\n%s", r.read(r.hosts))
	}
	undo()
}

type nopListener struct{}

func (nopListener) Accept() (net.Conn, error) { return nil, os.ErrClosed }
func (nopListener) Close() error              { return nil }
func (nopListener) Addr() net.Addr            { return &net.TCPAddr{} }

func TestTheAPIOfTheResolver(t *testing.T) {
	dir := t.TempDir()
	hosts := filepath.Join(dir, "hosts")
	os.WriteFile(hosts, nil, 0o644)
	s, err := NewServer(Options{StateDir: dir, EgressRoot: filepath.Join(dir, "root"), HostsFile: hosts, ResolverListen: func(string) string { return "127.0.0.1:0" }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.resolver.close()
	h := s.Handler()
	call := func(method string, body any) (int, string) {
		var rd *bytes.Reader
		switch b := body.(type) {
		case nil:
			rd = bytes.NewReader(nil)
		case string:
			rd = bytes.NewReader([]byte(b))
		default:
			j, _ := json.Marshal(b)
			rd = bytes.NewReader(j)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, api.PathResolver, rd))
		return w.Code, w.Body.String()
	}
	if code, body := call("GET", nil); code != 200 || !strings.Contains(body, `"state":"off"`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call("PUT", `{"listen":"127.0.0.57","mode":"all","zone":"lab.wei.internal","bogus":1}`); code != 400 || !strings.Contains(body, "bogus") {
		t.Fatalf("an unknown field is refused, named: %d %s", code, body)
	}
	if code, body := call("PUT", `{"listen":"10.1.1.1","mode":"all","outward":"none","zone":"lab.wei.internal"}`); code != 400 || !strings.Contains(body, "listen:") {
		t.Fatalf("%d %s", code, body)
	}
	huge := `{"listen":"127.0.0.57","mode":"zone","zone":"lab.wei.internal","records":[` + strings.Repeat(`{"name":"a.lab.wei.internal","addrs":["10.0.0.1"]},`, 8000) + `{"name":"b.lab.wei.internal","addrs":["10.0.0.1"]}]}`
	if code, _ := call("PUT", huge); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d", code)
	}
	c := machineCfg(api.ResolverModeZone)
	if code, body := call("PUT", c); code != 200 || !strings.Contains(body, `"state":"fallback"`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call("DELETE", nil); code != 200 || !strings.Contains(body, `"state":"off"`) {
		t.Fatalf("%d %s", code, body)
	}
}

// The status as the host reads it back: every field survives the JSON the agent writes (the lesson of the network status, whose real shape once
// lost fields in the host's validation and made every machine look down).
func TestTheStatusKeepsEveryFieldThroughJSON(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	st := r.set(machineCfg(api.ResolverModeAll))
	b, _ := json.Marshal(st)
	var back api.ResolverStatus
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&back); err != nil {
		t.Fatal(err)
	}
	if back.State != st.State || back.Listen != st.Listen || back.Pointed != st.Pointed || !back.Verified || len(back.Coverage) != len(st.Coverage) || back.Generation != 3 {
		t.Fatalf("%+v", back)
	}
}
