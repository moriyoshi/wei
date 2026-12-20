//go:build !windows

package guest

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Phase 4 of the resolver (.agents/docs/design/agent-resolver.md): PTR for the machines' addresses, displacement, and the takeover of NetworkManager and dhcpcd.

// reverseName is the reverse name of an address as a resolver writes it.
func reverseName(a netip.Addr) string {
	if a.Is4() {
		b := a.As4()
		return fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa", b[3], b[2], b[1], b[0])
	}
	b := a.As16()
	var sb strings.Builder
	for i := 15; i >= 0; i-- {
		fmt.Fprintf(&sb, "%x.%x.", b[i]&0xf, b[i]>>4)
	}
	return sb.String() + "ip6.arpa"
}

func TestReverseNamesAreReadAsAnAddressOrNotAtAll(t *testing.T) {
	for _, s := range []string{"10.99.1.2", "0.0.0.0", "10.0.0.255", "255.255.255.255", "::1", "2001:db8::", "fd00:99::7", "2001:db8:1234:5678:9abc:def0:1234:5678"} {
		want := netip.MustParseAddr(s)
		if a, ok := reverseAddr(reverseName(want)); !ok || a != want {
			t.Errorf("%s: %s is read as %v %v", s, reverseName(want), a, ok)
		}
	}
	for _, bad := range []string{
		"", "in-addr.arpa", "99.10.in-addr.arpa", "1.2.99.10.0.in-addr.arpa", "02.1.99.10.in-addr.arpa", "256.1.99.10.in-addr.arpa", "+2.1.99.10.in-addr.arpa",
		"-1.1.99.10.in-addr.arpa", "a.1.99.10.in-addr.arpa", "..1.99.in-addr.arpa", "web.lab.wei.internal", "2.1.99.10.in-addr.arpa.evil.example",
		"0.ip6.arpa", strings.Repeat("0.", 31) + "ip6.arpa", strings.Repeat("0.", 33) + "ip6.arpa", strings.Repeat("g.", 32) + "ip6.arpa", strings.Repeat("00.", 16) + "ip6.arpa",
		strings.Repeat("A.", 32) + "ip6.arpa", // a resolver sends lower case and the agent lowers every name
	} {
		if a, ok := reverseAddr(bad); ok {
			t.Errorf("%q is read as %v", bad, a)
		}
	}
}

func ptrCfg() api.ResolverConfig {
	c := machineCfg(api.ResolverModeAll)
	c.Records = append(c.Records,
		api.ResolverRecord{Name: "v6." + testZone, Addrs: []string{"fd00:99::7"}, Hosts: []string{"v6"}},
		api.ResolverRecord{Name: "two." + testZone, Subtree: true, Addrs: []string{"10.99.1.9"}, Hosts: []string{"two"}},
		api.ResolverRecord{Name: "two-alias." + testZone, Addrs: []string{"10.99.1.9"}, Hosts: []string{"two-host"}},
		api.ResolverRecord{Name: "svc." + testZone, Addrs: []string{"10.99.1.20"}}, // a name that no machine owns: its own address's only name
	)
	return c
}

func TestAMachinesAddressIsAnsweredWithItsNamesAndNeverForwarded(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	st := r.set(ptrCfg())
	reverse := func(a string) string { return reverseName(netip.MustParseAddr(a)) }
	// web's address has its machine record and the alias api: the machine's own name is the answer (what sshd logs), not the alias
	a := lookup(t, st.Listen, reverse("10.99.1.2"), dnsmessage.TypePTR)
	if a.h.RCode != dnsmessage.RCodeSuccess || len(a.answers) != 1 || !a.h.Authoritative {
		t.Fatalf("%+v", a)
	}
	if got := a.answers[0].Body.(*dnsmessage.PTRResource).PTR.String(); got != "web."+testZone+"." {
		t.Fatalf("the answer is %s", got)
	}
	if a.answers[0].Header.TTL != api.ResolverTTL {
		t.Fatalf("ttl %d", a.answers[0].Header.TTL)
	}
	// two names of one machine: both, in the order of the records
	a = lookup(t, st.Listen, reverse("10.99.1.9"), dnsmessage.TypePTR)
	if len(a.answers) != 2 {
		t.Fatalf("%+v", a.answers)
	}
	// a name that no machine owns still names its address
	a = lookup(t, st.Listen, reverse("10.99.1.20"), dnsmessage.TypePTR)
	if len(a.answers) != 1 || a.answers[0].Body.(*dnsmessage.PTRResource).PTR.String() != "svc."+testZone+"." {
		t.Fatalf("%+v", a)
	}
	// IPv6
	v6 := reverse("fd00:99::7")
	if a := lookup(t, st.Listen, v6, dnsmessage.TypePTR); len(a.answers) != 1 || a.answers[0].Body.(*dnsmessage.PTRResource).PTR.String() != "v6."+testZone+"." {
		t.Fatalf("%+v", a)
	}
	// other types of the same name: the name exists and has no data
	if a := lookup(t, st.Listen, reverse("10.99.1.2"), dnsmessage.TypeA); a.h.RCode != dnsmessage.RCodeSuccess || len(a.answers) != 0 {
		t.Fatalf("%+v", a)
	}
	if got := r.m.status().Counters; got.PTRAnswered != 5 || got.Forwarded != 0 || got.Outward != 0 {
		t.Fatalf("%+v: answered here, and not counted as a name outside the zone", got)
	}
	// an address that no record has is a name outside the zone, as before: for a machine with no way out it is NXDOMAIN, and it is counted as such
	a = lookup(t, st.Listen, reverse("10.99.1.77"), dnsmessage.TypePTR)
	if a.h.RCode == dnsmessage.RCodeSuccess && len(a.answers) > 0 {
		t.Fatalf("%+v", a)
	}
	if got := r.m.status().Counters; got.PTRAnswered != 5 || got.Outward != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestTheReverseTableCapsAndPrefersAMachinesOwnNames(t *testing.T) {
	c := api.ResolverConfig{Records: []api.ResolverRecord{
		{Name: "alias." + testZone, Addrs: []string{"10.1.1.1"}},
		{Name: "m." + testZone, Addrs: []string{"10.1.1.1"}, Hosts: []string{"m"}},
	}}
	for i := 0; i < 8; i++ {
		c.Records = append(c.Records, api.ResolverRecord{Name: strings.Repeat("a", i+1) + ".x." + testZone, Addrs: []string{"10.1.1.2"}})
	}
	rev := reverseTable(c)
	if got := rev[netip.MustParseAddr("10.1.1.1")]; len(got) != 1 || got[0] != "m."+testZone {
		t.Fatalf("%v", got)
	}
	if got := rev[netip.MustParseAddr("10.1.1.2")]; len(got) != maxPTRNames {
		t.Fatalf("%v", got)
	}
}

// ---- displacement ----

func TestSomethingThatRewritesResolvConfIsSeenAtOnceAndTheFileIsWrittenAgain(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	r.m.tick = time.Hour // only inotify can bring the agent back to the file
	r.set(machineCfg(api.ResolverModeAll))
	if got := r.m.status().Counters.Displaced; got != 0 {
		t.Fatalf("the first pointing is no displacement: %d", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.m.run(ctx)
	time.Sleep(300 * time.Millisecond) // the first check, and the watches
	if got := r.m.status().Counters.Displaced; got != 0 {
		t.Fatalf("looking again is no displacement: %d", got)
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !ok() && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if !ok() {
			t.Fatalf("%s: %q %+v", what, r.read(r.resolvConf()), r.m.status())
		}
	}
	// dhclient writes its file over ours
	os.WriteFile(r.resolvConf(), []byte("# Generated by dhclient\nnameserver 192.168.0.1\n"), 0o644)
	wait("written again", func() bool { return strings.HasPrefix(r.read(r.resolvConf()), resolverPointMarker) })
	wait("counted", func() bool { return r.m.status().Counters.Displaced == 1 })
	st := r.m.status()
	if st.DisplacedAt == nil || st.State != api.ResolverStateOK {
		t.Fatalf("%+v", st)
	}
	found := false
	for _, w := range st.Warnings {
		if strings.Contains(w, "resolv.conf") && strings.Contains(w, "wrote it again") && !strings.Contains(w, "fights") {
			found = true
		}
	}
	if !found {
		t.Fatalf("a person is told which file: %v", st.Warnings)
	}
	// somebody removes it
	os.Remove(r.resolvConf())
	wait("a removed file is written again", func() bool { return strings.HasPrefix(r.read(r.resolvConf()), resolverPointMarker) })
	wait("counted again", func() bool { return r.m.status().Counters.Displaced == 2 })
	// the agent's own writes are not displacements
	time.Sleep(500 * time.Millisecond)
	if got := r.m.status().Counters.Displaced; got != 2 {
		t.Fatalf("the agent's own write came back as a displacement: %d", got)
	}
}

// A configuration that arrives after the agent started makes the directories it keeps files in (resolved.conf.d), which the agent's first check, with nothing
// to do, could not watch: the watch is made again by the pointing, and not at the check that follows 30 s later (found on a real Incus: a drop-in that was removed
// 14 s after the machine was set up was not written again within 12 s).
func TestADropInDirectoryThatTheConfigurationMakesIsWatchedAtOnce(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	r.m.tick = time.Hour
	w := &fakeWatcher{ch: make(chan struct{}, 1)}
	r.m.newWatcher = func() fileWatcher { return w }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.m.run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for w.calls() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	before := w.calls()
	if before == 0 {
		t.Fatal("the agent watches nothing at its start")
	}
	r.set(machineCfg(api.ResolverModeAll))
	if got := w.calls(); got <= before {
		t.Fatalf("the files the pointing wrote are not watched: %d calls before the configuration, %d after", before, got)
	}
}

func TestADisplacementWithANewConfigurationIsNotOne(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	c := machineCfg(api.ResolverModeAll)
	r.set(c)
	os.WriteFile(r.resolvConf(), []byte("nameserver 192.168.0.1\n"), 0o644)
	c.Generation++
	c.Search = false
	r.set(c) // the host's change, which rewrites the file for another reason
	if got := r.m.status().Counters.Displaced; got != 0 {
		t.Fatalf("%d", got)
	}
}

func TestOneFightingProgramCostsAFewReChecksAMinuteAndNotALoop(t *testing.T) {
	defer func(a int, b time.Duration) { resolverEventsPerMinute, resolverEventDebounce = a, b }(resolverEventsPerMinute, resolverEventDebounce)
	resolverEventsPerMinute, resolverEventDebounce = 3, time.Millisecond
	w := &fakeWatcher{ch: make(chan struct{}, 1)}
	var n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { (&resolverManager{}).watchLoop(ctx, w, func() { n.Add(1) }); close(done) }()
	for i := 0; i < 50; i++ {
		select {
		case w.ch <- struct{}{}:
		default:
		}
		time.Sleep(3 * time.Millisecond)
	}
	cancel()
	<-done
	if got := n.Load(); got != 3 {
		t.Fatalf("%d re-checks for 50 events in a minute, want the 3 that are allowed", got)
	}
}

type fakeWatcher struct {
	ch chan struct{}
	mu sync.Mutex
	t  map[string][]string
	n  int // the calls of watch
}

func (f *fakeWatcher) events() <-chan struct{} { return f.ch }
func (f *fakeWatcher) watch(t map[string][]string) {
	f.mu.Lock()
	f.t = t
	f.n++
	f.mu.Unlock()
}
func (f *fakeWatcher) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}
func (f *fakeWatcher) close() {}

func TestTheWatchedFilesAreTheOnesTheAgentKeeps(t *testing.T) {
	e := newPointEnv(t)
	e.p.nmDir = filepath.Join(e.dir, "etc", "NetworkManager", "conf.d")
	e.p.dhcpcdConf = filepath.Join(e.dir, "etc", "dhcpcd.conf")
	got := e.p.watchTargets()
	etc := filepath.Join(e.dir, "etc")
	if names := got[etc]; len(names) != 2 || !(names[0] == "resolv.conf" && names[1] == "dhcpcd.conf") {
		t.Fatalf("%v", got)
	}
	for _, d := range []string{e.p.dropInDir, e.p.delegateDir, e.p.nmDir} {
		if len(got[d]) != 1 {
			t.Fatalf("%s: %v", d, got)
		}
	}
}

func TestAWatcherSeesTheNamesItWasToldAndNoOthers(t *testing.T) {
	w := newFileWatcher()
	if w == nil {
		t.Skip("no inotify here")
	}
	defer w.close()
	dir := t.TempDir()
	w.watch(map[string][]string{dir: {"resolv.conf"}, filepath.Join(dir, "later"): {"x.conf"}})
	expect := func(want bool, what string) {
		t.Helper()
		select {
		case <-w.events():
			if !want {
				t.Fatalf("%s: an event", what)
			}
		case <-time.After(400 * time.Millisecond):
			if want {
				t.Fatalf("%s: no event", what)
			}
		}
		// the rest of the burst
		time.Sleep(100 * time.Millisecond)
		select {
		case <-w.events():
		default:
		}
	}
	os.WriteFile(filepath.Join(dir, "other"), []byte("x"), 0o644)
	expect(false, "another name")
	os.WriteFile(filepath.Join(dir, "resolv.conf"), []byte("x"), 0o644)
	expect(true, "the name")
	os.Rename(filepath.Join(dir, "resolv.conf"), filepath.Join(dir, "gone"))
	expect(true, "a rename away")
	os.WriteFile(filepath.Join(dir, "tmp"), []byte("x"), 0o644)
	expect(false, "a file that is not a name")
	os.Rename(filepath.Join(dir, "tmp"), filepath.Join(dir, "resolv.conf"))
	expect(true, "a rename in (what an atomic write does)")
	// a directory that appears later is watched at the next call
	os.Mkdir(filepath.Join(dir, "later"), 0o755)
	w.watch(map[string][]string{dir: {"resolv.conf"}, filepath.Join(dir, "later"): {"x.conf"}})
	os.WriteFile(filepath.Join(dir, "later", "x.conf"), []byte("x"), 0o644)
	expect(true, "a directory that was not there")
}

// ---- NetworkManager and dhcpcd ----

type netEnv struct {
	*pointEnv
	nmUp     bool
	reloads  int
	rebinds  int
	dhcpcdOn bool
}

func newNetEnv(t *testing.T) *netEnv {
	e := &netEnv{pointEnv: newPointEnv(t)}
	p := e.p
	p.routableLink = func() bool { return true }
	p.nmDir = filepath.Join(e.dir, "etc", "NetworkManager", "conf.d")
	p.nmActive = func() bool { return e.nmUp }
	p.nmReloadFn = func() { e.reloads++ }
	p.dhcpcdConf = filepath.Join(e.dir, "etc", "dhcpcd.conf")
	p.dhcpcdHere = func() bool { return e.dhcpcdOn }
	p.dhcpcdRebind = func() { e.rebinds++ }
	if err := os.MkdirAll(p.nmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestNetworkManagerIsToldToLeaveResolvConfAloneAndTheFilesGoBackAsTheyWere(t *testing.T) {
	e := newNetEnv(t)
	e.nmUp = true
	orig := "# Generated by NetworkManager\nsearch lan\nnameserver 192.168.0.1\n"
	os.WriteFile(e.p.conf, []byte(orig), 0o644)
	o := e.p.point(isolatedCfg(true))
	if o.pointed != api.ResolverPointedFile || len(o.warnings) != 0 {
		t.Fatalf("%+v", o)
	}
	if got := e.read(e.p.nmDropInPath()); got != resolverPointMarker+"\n[main]\ndns=none\n" {
		t.Fatalf("%q", got)
	}
	if e.reloads != 1 {
		t.Fatalf("NetworkManager is told to read its files again once: %d", e.reloads)
	}
	if !strings.HasPrefix(e.read(e.p.conf), resolverPointMarker) || e.read(e.p.conf+resolvConfOrig) != orig {
		t.Fatalf("%q", e.read(e.p.conf))
	}
	var nm bool
	for _, c := range o.coverage {
		if c.Target == "NetworkManager" && c.State == api.CoverageCovered {
			nm = true
		}
	}
	if !nm {
		t.Fatalf("the coverage says so: %+v", o.coverage)
	}
	// again: nothing is written and NetworkManager is left alone
	if o := e.p.point(isolatedCfg(true)); len(o.changed) != 0 || e.reloads != 1 {
		t.Fatalf("%+v %d", o, e.reloads)
	}
	// something deletes the drop-in: it is written again, and said
	os.Remove(e.p.nmDropInPath())
	if o := e.p.point(isolatedCfg(true)); len(o.changed) != 1 || o.changed[0] != e.p.nmDropInPath() || e.reloads != 2 {
		t.Fatalf("%+v %d", o, e.reloads)
	}
	// removed with the resolver: the former file first, then NetworkManager is let loose
	if w := e.p.unpoint(); len(w) != 0 {
		t.Fatal(w)
	}
	if e.read(e.p.conf) != orig || e.exists(e.p.conf+resolvConfOrig) || e.exists(e.p.nmDropInPath()) || e.reloads != 3 {
		t.Fatalf("%q %v %d", e.read(e.p.conf), e.exists(e.p.nmDropInPath()), e.reloads)
	}
}

func TestNetworkManagersOwnLinkIsReplacedByOurFileAndPutBack(t *testing.T) {
	e := newNetEnv(t)
	e.nmUp = true
	if err := os.Symlink("../run/NetworkManager/resolv.conf", e.p.conf); err != nil {
		t.Fatal(err)
	}
	o := e.p.point(isolatedCfg(true))
	if o.pointed != api.ResolverPointedFile || len(o.warnings) != 0 || !e.exists(e.p.nmDropInPath()) {
		t.Fatalf("%+v", o)
	}
	if st, err := os.Lstat(e.p.conf); err != nil || st.Mode()&os.ModeSymlink != 0 {
		t.Fatal("the link is a file of ours now")
	}
	e.p.unpoint()
	if got, err := os.Readlink(e.p.conf); err != nil || got != "../run/NetworkManager/resolv.conf" || e.exists(e.p.nmDropInPath()) {
		t.Fatalf("the link is back, as it was: %q %v", got, err)
	}
	// NetworkManager that is not running, or a link that is not its: left alone, as before phase 4
	e.nmUp = false
	e.p.point(isolatedCfg(true))
	if o := e.p.point(isolatedCfg(true)); o.pointed != api.ResolverPointedNone || e.exists(e.p.nmDropInPath()) {
		t.Fatalf("%+v", o)
	}
	e.nmUp = true
	os.Remove(e.p.conf)
	os.Symlink("/run/resolvconf/resolv.conf", e.p.conf)
	if o := e.p.point(isolatedCfg(true)); o.pointed != api.ResolverPointedNone || e.exists(e.p.nmDropInPath()) || len(o.warnings) != 1 {
		t.Fatalf("a link that is not NetworkManager's is not the agent's to take: %+v", o)
	}
}

func TestADropInThatIsNotOursIsNeverWrittenOver(t *testing.T) {
	e := newNetEnv(t)
	e.nmUp = true
	mine := "[main]\ndns=default\n"
	os.WriteFile(e.p.nmDropInPath(), []byte(mine), 0o644)
	os.WriteFile(e.p.conf, []byte("nameserver 192.168.0.1\n"), 0o644)
	o := e.p.point(isolatedCfg(true))
	if e.read(e.p.nmDropInPath()) != mine || len(o.warnings) != 1 || !strings.Contains(o.warnings[0], "not the agent's") || e.reloads != 0 {
		t.Fatalf("%+v %q", o, e.read(e.p.nmDropInPath()))
	}
	if e.p.unpoint(); e.read(e.p.nmDropInPath()) != mine || e.reloads != 0 {
		t.Fatal("it stays")
	}
}

func TestDhcpcdIsToldNohookResolvConfByABlockAndTheFileGoesBackByteForByte(t *testing.T) {
	for _, orig := range []string{"hostname\nclientid\nnohook lookup-hostname\n", "", "no newline at the end", "\n\n# interface eth0\r\n"} {
		e := newNetEnv(t)
		e.dhcpcdOn = true
		os.WriteFile(e.p.dhcpcdConf, []byte(orig), 0o644)
		os.WriteFile(e.p.conf, []byte("nameserver 192.168.0.1\n"), 0o644)
		o := e.p.point(isolatedCfg(false))
		if o.pointed != api.ResolverPointedFile || len(o.warnings) != 0 || e.rebinds != 1 {
			t.Fatalf("%+v %d", o, e.rebinds)
		}
		got := e.read(e.p.dhcpcdConf)
		if !strings.HasPrefix(got, dhcpcdBegin+"\nnohook resolv.conf\n"+dhcpcdEnd+"\n") || !strings.HasSuffix(got, orig) {
			t.Fatalf("the block is the first thing in the file, the rest is the file's own: %q", got)
		}
		if o := e.p.point(isolatedCfg(false)); len(o.changed) != 0 || e.rebinds != 1 {
			t.Fatalf("again, nothing: %+v %d", o, e.rebinds)
		}
		e.p.unpoint()
		if e.read(e.p.dhcpcdConf) != orig || e.rebinds != 2 {
			t.Fatalf("%q, want %q (%d)", e.read(e.p.dhcpcdConf), orig, e.rebinds)
		}
	}
}

func TestADhcpcdConfThatWasNotThereIsMadeAndRemovedWithTheBlockAlone(t *testing.T) {
	e := newNetEnv(t)
	e.dhcpcdOn = true
	e.p.point(isolatedCfg(false))
	if got := e.read(e.p.dhcpcdConf); !strings.HasPrefix(got, dhcpcdBeginNF) {
		t.Fatalf("%q", got)
	}
	e.p.unpoint()
	if e.exists(e.p.dhcpcdConf) {
		t.Fatal("a file the agent made goes with the resolver")
	}
	// when someone has added lines to it meanwhile, they stay
	e.p.point(isolatedCfg(false))
	f, _ := os.OpenFile(e.p.dhcpcdConf, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("static ip_address=10.0.0.2/24\n")
	f.Close()
	e.p.unpoint()
	if got := e.read(e.p.dhcpcdConf); got != "static ip_address=10.0.0.2/24\n" {
		t.Fatalf("%q", got)
	}
}

func TestADhcpcdBlockThatSomebodyChangedIsLeftAlone(t *testing.T) {
	e := newNetEnv(t)
	e.dhcpcdOn = true
	cur := dhcpcdBegin + "\nnohook resolv.conf\nnohook ntp.conf\n" + dhcpcdEnd + "\n"
	os.WriteFile(e.p.dhcpcdConf, []byte(cur), 0o644)
	o := e.p.point(isolatedCfg(false))
	if e.read(e.p.dhcpcdConf) != cur || len(o.warnings) != 1 || e.rebinds != 0 {
		t.Fatalf("%+v %q", o, e.read(e.p.dhcpcdConf))
	}
	e.p.unpoint()
	if e.read(e.p.dhcpcdConf) != cur {
		t.Fatal("what is not exactly the agent's is not taken away")
	}
}

func TestAMachineThatIsNotIsolatedLetsGoOfNetworkManagerAndDhcpcd(t *testing.T) {
	e := newNetEnv(t)
	e.nmUp, e.dhcpcdOn = true, true
	os.WriteFile(e.p.conf, []byte("nameserver 192.168.0.1\n"), 0o644)
	e.p.point(isolatedCfg(true))
	if !e.exists(e.p.nmDropInPath()) {
		t.Fatal("setup")
	}
	o := e.p.point(zoneCfg())
	if e.exists(e.p.nmDropInPath()) || strings.Contains(e.read(e.p.dhcpcdConf), "wei-agent") || len(o.changed) == 0 {
		t.Fatalf("%+v", o)
	}
	if e.read(e.p.conf) != "nameserver 192.168.0.1\n" {
		t.Fatalf("%q", e.read(e.p.conf))
	}
}

func TestResolvedIsNotToldAboutNetworkManager(t *testing.T) {
	e := newNetEnv(t)
	e.nmUp, e.resolvd = true, true
	e.resolvedLink()
	e.p.point(isolatedCfg(true))
	if e.exists(e.p.nmDropInPath()) {
		t.Fatal("with resolved the machine's names go through it, and NetworkManager's drop-in is none of the agent's business")
	}
}

// scriptedPointer answers each point() with the next outcome.
type scriptedPointer struct {
	outs []pointOutcome
	n    int
}

func (s *scriptedPointer) point(api.ResolverConfig) pointOutcome {
	o := s.outs[min(s.n, len(s.outs)-1)]
	s.n++
	return o
}
func (s *scriptedPointer) unpoint() []string  { return nil }
func (s *scriptedPointer) resolvConf() string { return "" }

// A machine that is booting changes what the agent sees (a network link comes up, NetworkManager starts), and the agent writes a file it had not
// written before, or points another way: that is its own decision changing, which the boot of every machine does, and not something else's doing.
func TestAFileTheAgentWritesForTheFirstTimeBecauseTheMachineChangedIsNoDisplacement(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	sp := &scriptedPointer{outs: []pointOutcome{
		{pointed: api.ResolverPointedFile, changed: []string{"/etc/resolv.conf"}},
		{pointed: api.ResolverPointedFile, changed: []string{"/etc/NetworkManager/conf.d/wei-resolver.conf"}},       // NetworkManager is up now
		{pointed: api.ResolverPointedResolved, changed: []string{"/etc/systemd/resolved.conf.d/wei-resolver.conf"}}, // and now the link is routable
		{pointed: api.ResolverPointedResolved, changed: []string{"/etc/systemd/resolved.conf.d/wei-resolver.conf"}}, // somebody removed it
	}}
	r.m.pt = sp
	r.set(machineCfg(api.ResolverModeAll))
	for i, want := range []uint64{0, 0, 0, 1} {
		if i == 3 {
			// the host sent more records meanwhile: the files are still the agent's
			c := machineCfg(api.ResolverModeAll)
			c.Generation++
			r.m.mu.Lock()
			r.m.cfg = &c
			r.m.mu.Unlock()
			sp.outs = append(sp.outs[:3:3], pointOutcome{pointed: api.ResolverPointedResolved})
			r.m.opMu.Lock()
			r.m.reconcile()
			r.m.opMu.Unlock()
			sp.outs = append(sp.outs[:3:3], sp.outs[2])
			sp.n = 3
		}
		if i > 0 {
			r.m.opMu.Lock()
			r.m.reconcile()
			r.m.opMu.Unlock()
		}
		if got := r.m.status().Counters.Displaced; got != want {
			t.Fatalf("after pointing %d: %d displaced, want %d", i+1, got, want)
		}
	}
}

// Found on a real machine (a DHCP client wrote over the file that replaced resolved's link): the agent kept what it wrote as the machine's file, and
// the link that comes back with the resolver left that copy behind.
func TestAFileSomethingWroteOverOursIsNotLeftBehindWhenTheLinkComesBack(t *testing.T) {
	e := newPointEnv(t)
	e.resolvedLink()
	e.resolvd = true
	e.p.routableLink = func() bool { return false }
	if o := e.p.point(isolatedCfg(true)); o.pointed != api.ResolverPointedFile {
		t.Fatalf("%+v", o)
	}
	os.WriteFile(e.p.conf, []byte("# Generated by dhclient\nnameserver 192.168.0.1\n"), 0o644)
	e.p.point(isolatedCfg(true))
	if !strings.HasPrefix(e.read(e.p.conf), resolverPointMarker) {
		t.Fatalf("the file is the agent's again: %q", e.read(e.p.conf))
	}
	if w := e.p.unpoint(); len(w) != 0 {
		t.Fatal(w)
	}
	if tgt, err := os.Readlink(e.p.conf); err != nil || tgt != "/run/systemd/resolve/stub-resolv.conf" {
		t.Fatalf("the link was not put back: %q %v", tgt, err)
	}
	for _, f := range []string{resolvConfOrig, resolvConfOrigLink} {
		if e.exists(e.p.conf + f) {
			t.Errorf("%s stays", f)
		}
	}
}

// Found on a real Incus (`egress_resolver_zone`): the machine's systemd re-executed itself while the agent asked for a restart of resolved, the request
// was lost, the files were in place and nothing asked again: the machine stayed on the hosts fallback for good ("127.0.0.53 answered REFUSED"). A probe
// that fails with the files in place asks resolved to read them again, and the next pass does it once more.
func TestAProbeThatFailsWithTheFilesInPlaceRestartsResolvedAgain(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	os.Remove(r.resolvConf())
	if err := os.Symlink("/run/systemd/resolve/stub-resolv.conf", r.resolvConf()); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	p := &unixPointer{
		conf: r.resolvConf(), dropInDir: filepath.Join(r.root, "etc", "systemd", "resolved.conf.d"), delegateDir: filepath.Join(r.root, "etc", "systemd", "dns-delegate.d"),
		hasSystemd: func() bool { return true }, resolvedActive: func() bool { return true }, systemdVersion: func() int { return 257 }, link: newFakeLinks().linker(),
		systemctl: func(a ...string) string {
			if len(a) > 0 && a[0] == "restart" {
				restarts++
			}
			return ""
		},
	}
	r.m.pt = p
	// the first restart is lost; the second one is read
	r.m.probeFn = func(api.ResolverConfig, string) error {
		if restarts >= 2 {
			return nil
		}
		return errors.New("127.0.0.53:53 answered RCodeRefused")
	}
	st := r.set(machineCfg(api.ResolverModeAll))
	if st.State != api.ResolverStateOK || !st.Verified || restarts != 2 {
		t.Fatalf("restarts %d: %+v", restarts, st)
	}
}
