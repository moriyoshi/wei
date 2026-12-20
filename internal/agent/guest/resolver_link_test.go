//go:build !windows

package guest

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The resolver's link and the tailnet's interface are both made by this agent in one machine (a tailnet member that is not isolated, on
// systemd-resolved 255 to 257). They shared the name wei0 once: the tailnet's link manager then found an interface "that this agent did not make"
// and refused to start, so no machine could join a tailnet (20 tailnet_* scenarios failed on a real Incus on 2026-12-30).
func TestTheResolversLinkHasNotTheTailnetsName(t *testing.T) {
	if resolverLinkName == api.LinkInterface {
		t.Fatalf("the resolver's link and the tailnet's interface are both named %q: a machine with both gets neither", resolverLinkName)
	}
	if len(resolverLinkName) > 15 {
		t.Fatalf("%q is longer than the 15 characters of an interface name", resolverLinkName)
	}
}

// fakeLinks is the machine's interfaces and resolved's bus, as the two seams of the link see them. Every change is in `log`, so that a test can say
// that a link that is not ours was never touched.
type fakeLinks struct {
	links    map[string]*linkInfo
	next     int
	log      []string
	addErr   error // making the link fails with this
	aliasErr error
	owner    string
	ownerErr error
	setErr   error
	sets     []string
	held     map[netip.Addr]string // addresses that belong to other interfaces
}

func newFakeLinks() *fakeLinks {
	return &fakeLinks{links: map[string]*linkInfo{}, next: 10, owner: ":1.7", held: map[netip.Addr]string{}}
}

func (f *fakeLinks) byName(name string) (*linkInfo, error) {
	if l := f.links[name]; l != nil {
		c := *l
		c.Addrs = append([]netip.Prefix(nil), l.Addrs...)
		return &c, nil
	}
	return nil, nil
}

func (f *fakeLinks) addDummy(name string) error {
	f.log = append(f.log, "add "+name)
	if f.addErr != nil {
		return f.addErr
	}
	f.next++
	f.links[name] = &linkInfo{Index: f.next, Type: "dummy"}
	return nil
}

func (f *fakeLinks) setAlias(i int, alias string) error {
	f.log = append(f.log, fmt.Sprintf("alias %d %s", i, alias))
	if f.aliasErr != nil {
		return f.aliasErr
	}
	f.byIndex(i).Alias = alias
	return nil
}

func (f *fakeLinks) byIndex(i int) *linkInfo {
	for _, l := range f.links {
		if l.Index == i {
			return l
		}
	}
	return nil
}

func (f *fakeLinks) addAddr(i int, p netip.Prefix) error {
	f.log = append(f.log, fmt.Sprintf("addr %d %s", i, p))
	f.byIndex(i).Addrs = append(f.byIndex(i).Addrs, p)
	return nil
}

func (f *fakeLinks) setUp(i int) error {
	f.log = append(f.log, fmt.Sprintf("up %d", i))
	f.byIndex(i).Up = true
	return nil
}

func (f *fakeLinks) del(i int) error {
	f.log = append(f.log, fmt.Sprintf("del %d", i))
	for n, l := range f.links {
		if l.Index == i {
			delete(f.links, n)
		}
	}
	return nil
}

func (f *fakeLinks) holder(index int, a netip.Addr) (string, error) { return f.held[a], nil }

// the bus
type fakeBus struct{ f *fakeLinks }

func (b fakeBus) owner() (string, error) { return b.f.owner, b.f.ownerErr }
func (b fakeBus) set(i int, c api.LinkDNS) error {
	b.f.sets = append(b.f.sets, fmt.Sprintf("%d %s %v", i, c.Server, c.Domains))
	return b.f.setErr
}
func (b fakeBus) revert(i int) error {
	b.f.log = append(b.f.log, fmt.Sprintf("revert %d", i))
	return nil
}

func (f *fakeLinks) linker() *zoneLink { return newZoneLink(f, fakeBus{f}) }

func (f *fakeLinks) calls() string { s := strings.Join(f.log, "; "); f.log = nil; return s }

func TestTheLinkIsMadeWithItsMarkItsAddressAndItsSettingsAndNothingIsRepeated(t *testing.T) {
	f := newFakeLinks()
	z := f.linker()
	if err := z.ensure(zoneCfg()); err != nil {
		t.Fatal(err)
	}
	want := "add weidns0; alias 11 wei-agent resolver link; addr 11 198.18.57.1/32; up 11"
	if got := f.calls(); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	if len(f.sets) != 1 || f.sets[0] != "11 127.0.0.57 [~wei.internal]" {
		t.Fatalf("resolved is told the server and the routing domain: %v", f.sets)
	}
	if err := z.ensure(zoneCfg()); err != nil || f.calls() != "" || len(f.sets) != 1 {
		t.Fatalf("the same again is no change: %v %v %v", err, f.log, f.sets)
	}
}

func TestADeletedLinkIsMadeAgainAndATornOneIsRepaired(t *testing.T) {
	f := newFakeLinks()
	z := f.linker()
	z.ensure(zoneCfg())
	f.calls()
	// somebody deletes it: the next check makes it again, and tells resolved again (it forgets the settings of a link that is gone, R5)
	delete(f.links, "weidns0")
	if err := z.ensure(zoneCfg()); err != nil {
		t.Fatal(err)
	}
	if got := f.calls(); !strings.HasPrefix(got, "add weidns0") || len(f.sets) != 2 || f.sets[1] != "12 127.0.0.57 [~wei.internal]" {
		t.Fatalf("%q %v", got, f.sets)
	}
	// brought down and its address taken: put right, and resolved is not told again (same link, same resolved)
	f.links["weidns0"].Up, f.links["weidns0"].Addrs = false, nil
	if err := z.ensure(zoneCfg()); err != nil || f.calls() != "addr 12 198.18.57.1/32; up 12" || len(f.sets) != 2 {
		t.Fatalf("%v %v", err, f.sets)
	}
	// resolved restarted (its bus name has a new owner): told again although the settings survive a restart (R5)
	f.owner = ":1.99"
	if err := z.ensure(zoneCfg()); err != nil || len(f.sets) != 3 {
		t.Fatalf("%v %v", err, f.sets)
	}
}

func TestALinkOfTheSameNameThatIsNotOursIsNeverTouched(t *testing.T) {
	for name, l := range map[string]*linkInfo{
		"a dummy with no alias":       {Index: 4, Type: "dummy"},
		"a dummy with another alias":  {Index: 4, Type: "dummy", Alias: "something else"},
		"our alias on a bridge":       {Index: 4, Type: "bridge", Alias: resolverLinkAlias},
		"a plain device with no mark": {Index: 4, Type: "device"},
	} {
		f := newFakeLinks()
		f.links["weidns0"] = l
		z := f.linker()
		err := z.ensure(zoneCfg())
		if err == nil || !strings.Contains(err.Error(), "weidns0") || !strings.Contains(err.Error(), "did not make") {
			t.Fatalf("%s: %v", name, err)
		}
		if len(f.log) != 0 || len(f.sets) != 0 || len(l.Addrs) != 0 || l.Up {
			t.Fatalf("%s: touched: %v %v %+v", name, f.log, f.sets, l)
		}
		if removed, err := z.remove(); removed || err != nil || f.links["weidns0"] == nil || len(f.log) != 0 {
			t.Fatalf("%s: removing it: %v %v %v", name, removed, err, f.log)
		}
	}
}

// The kernel ignores an alias in the message that makes a link, so there is a moment when the link is not marked yet. A crash in it leaves a
// pristine dummy named weidns0 and the agent's note; that one, and no other, is adopted.
func TestALinkLeftHalfMadeByACrashIsAdoptedAndOnlyThen(t *testing.T) {
	dir := t.TempDir()
	note := filepath.Join(dir, "resolver-link.pending")
	for _, c := range []struct {
		name  string
		l     *linkInfo
		note  bool
		adopt bool
	}{
		{"pristine with the note", &linkInfo{Index: 4, Type: "dummy"}, true, true},
		{"pristine without the note: a person's", &linkInfo{Index: 4, Type: "dummy"}, false, false},
		{"with the note but up", &linkInfo{Index: 4, Type: "dummy", Up: true}, true, false},
		{"with the note but an address", &linkInfo{Index: 4, Type: "dummy", Addrs: []netip.Prefix{netip.MustParsePrefix("10.0.0.1/24")}}, true, false},
		{"with the note but another alias", &linkInfo{Index: 4, Type: "dummy", Alias: "mine"}, true, false},
		{"with the note but not a dummy", &linkInfo{Index: 4, Type: "bridge"}, true, false},
	} {
		os.Remove(note)
		if c.note {
			os.WriteFile(note, []byte("weidns0\n"), 0o600)
		}
		f := newFakeLinks()
		f.links["weidns0"] = c.l
		z := f.linker()
		z.intent = note
		err := z.ensure(zoneCfg())
		if c.adopt != (err == nil) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !c.adopt && (len(f.log) != 0 || c.l.Alias == resolverLinkAlias) {
			t.Fatalf("%s: touched: %v", c.name, f.log)
		}
		if c.adopt {
			if _, err := os.Stat(note); err == nil {
				t.Fatalf("%s: the note stays", c.name)
			}
		}
	}
	// making the link leaves no note, and a failure to mark it takes the link away again
	os.Remove(note)
	f := newFakeLinks()
	z := f.linker()
	z.intent = note
	if err := z.ensure(zoneCfg()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(note); err == nil {
		t.Fatal("the note stays")
	}
	f = newFakeLinks()
	f.aliasErr = syscall.EPERM
	z = f.linker()
	z.intent = note
	if err := z.ensure(zoneCfg()); err == nil || f.links["weidns0"] != nil {
		t.Fatalf("an unmarked link is not left behind: %v", err)
	}
	if _, err := os.Stat(note); err == nil {
		t.Fatal("the note stays")
	}
}

func TestTheReasonsTheLinkCanNotBeMadeAreSaidInWords(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{syscall.EOPNOTSUPP, "no dummy network interface"},
		{syscall.EPERM, "CAP_NET_ADMIN"},
		{syscall.EACCES, "CAP_NET_ADMIN"},
	} {
		f := newFakeLinks()
		f.addErr = c.err
		err := f.linker().ensure(zoneCfg())
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "weidns0") {
			t.Fatalf("%v: %v", c.err, err)
		}
		if f.links["weidns0"] != nil || len(f.sets) != 0 {
			t.Fatal("nothing was made")
		}
	}
	// an address of the link that another interface has: not made
	f := newFakeLinks()
	f.held[netip.MustParseAddr("198.18.57.1")] = "eth1"
	if err := f.linker().ensure(zoneCfg()); err == nil || !strings.Contains(err.Error(), "eth1") || f.links["weidns0"] != nil {
		t.Fatalf("%v", err)
	}
	// resolved is not on the bus: the link stays (the next check tries again), and the reason is said
	f = newFakeLinks()
	f.ownerErr = errors.New("no system bus")
	z := f.linker()
	if err := z.ensure(zoneCfg()); err == nil || !strings.Contains(err.Error(), "systemd-resolved") || f.links["weidns0"] == nil {
		t.Fatalf("%v", err)
	}
	f.ownerErr = nil
	f.setErr = errors.New("Access denied")
	if err := z.ensure(zoneCfg()); err == nil || !strings.Contains(err.Error(), "Access denied") {
		t.Fatalf("%v", err)
	}
	f.setErr = nil
	if err := z.ensure(zoneCfg()); err != nil || len(f.sets) != 2 {
		t.Fatalf("a refused call is made again at the next check: %v %v", err, f.sets)
	}
}

func TestRemovingTheLinkRevertsResolvedAndDeletesOnlyOurs(t *testing.T) {
	f := newFakeLinks()
	z := f.linker()
	if removed, err := z.remove(); removed || err != nil {
		t.Fatalf("nothing to remove: %v %v", removed, err)
	}
	z.ensure(zoneCfg())
	f.calls()
	if removed, err := z.remove(); !removed || err != nil || f.calls() != "revert 11; del 11" || f.links["weidns0"] != nil {
		t.Fatalf("%v %v", removed, err)
	}
	// and it is made again when needed, with the settings
	z.ensure(zoneCfg())
	if len(f.sets) != 2 {
		t.Fatalf("%v", f.sets)
	}
}

// ---- the decision in the pointer ----

func linkEnv(t *testing.T, version int) (*pointEnv, *fakeLinks) {
	e := newPointEnv(t)
	e.version = version
	e.resolvedLink()
	f := newFakeLinks()
	e.p.link = f.linker()
	return e, f
}

func TestAMachineThatIsNotIsolatedOnSystemd255To257GetsTheLinkAndNoFileAndNoRestart(t *testing.T) {
	for _, v := range []int{255, 256, 257} {
		e, f := linkEnv(t, v)
		o := e.p.point(zoneCfg())
		if o.pointed != api.ResolverPointedResolved || len(o.warnings) != 0 || len(o.coverage) != 1 || o.coverage[0].State != api.CoverageCovered {
			t.Fatalf("%d: %+v", v, o)
		}
		for _, w := range []string{"weidns0", "198.18.57.1/32", "ip link", "~wei.internal"} {
			if !strings.Contains(o.coverage[0].Detail, w) {
				t.Errorf("%d: the coverage line does not say %q: %s", v, w, o.coverage[0].Detail)
			}
		}
		if f.links["weidns0"] == nil || len(f.sets) != 1 {
			t.Fatalf("%d: %v", v, f.sets)
		}
		if e.exists(e.p.delegatePath()) || e.exists(e.p.dropInPath()) || e.ranCalls() != "" {
			t.Fatalf("%d: the machine's files and resolved's service are not touched (R4): global servers would take every name", v)
		}
		// unpoint takes the link away with the rest
		if w := e.p.unpoint(); len(w) != 0 || f.links["weidns0"] != nil {
			t.Fatalf("%d: %v", v, w)
		}
	}
}

func TestOnSystemd258TheDelegateStaysAndALinkOfOursGoes(t *testing.T) {
	e, f := linkEnv(t, 257)
	e.p.point(zoneCfg())
	if f.links["weidns0"] == nil {
		t.Fatal("the link")
	}
	e.version = 258
	o := e.p.point(zoneCfg())
	if o.pointed != api.ResolverPointedResolved || !e.exists(e.p.delegatePath()) || f.links["weidns0"] != nil {
		t.Fatalf("a systemd that was upgraded: the delegate comes and the link goes: %+v", o)
	}
	if len(f.sets) != 1 {
		t.Fatalf("%v", f.sets)
	}
	// and back to 257 (a downgrade): the delegate goes, the link comes
	e.version = 257
	e.p.point(zoneCfg())
	if e.exists(e.p.delegatePath()) || f.links["weidns0"] == nil {
		t.Fatal("back")
	}
}

func TestAnIsolatedMachineHasNoLinkAndALinkOfAnEarlierModeGoes(t *testing.T) {
	e, f := linkEnv(t, 257)
	e.p.point(zoneCfg())
	o := e.p.point(isolatedCfg(true))
	if f.links["weidns0"] != nil || o.pointed != api.ResolverPointedResolved || !e.exists(e.p.dropInPath()) {
		t.Fatalf("%+v", o)
	}
	// the isolated machine never makes one
	f.log = nil
	e.p.point(isolatedCfg(true))
	for _, l := range f.log {
		if strings.HasPrefix(l, "add") {
			t.Fatal("made a link for an isolated machine")
		}
	}
}

func TestWhenTheLinkCanNotBeMadeTheMachineGetsTheHostsFallbackAndTheReason(t *testing.T) {
	// the three reasons of the brief: no dummy module, no CAP_NET_ADMIN, a weidns0 that is not ours
	foreign := newFakeLinks()
	foreign.links["weidns0"] = &linkInfo{Index: 3, Type: "dummy"}
	nodummy := newFakeLinks()
	nodummy.addErr = syscall.EOPNOTSUPP
	noadmin := newFakeLinks()
	noadmin.addErr = syscall.EPERM
	for want, f := range map[string]*fakeLinks{"did not make": foreign, "dummy": nodummy, "CAP_NET_ADMIN": noadmin} {
		e := newPointEnv(t)
		e.resolvedLink()
		e.p.link = f.linker()
		o := e.p.point(zoneCfg())
		if o.pointed != api.ResolverPointedNone || len(o.warnings) != 1 || !strings.Contains(o.warnings[0], want) || !strings.Contains(o.warnings[0], "weidns0") {
			t.Fatalf("%s: %+v", want, o)
		}
		if len(o.coverage) != 1 || o.coverage[0].State != api.CoverageNot || !strings.Contains(o.coverage[0].Detail, want) || !strings.Contains(o.coverage[0].Detail, "/etc/hosts") {
			t.Fatalf("%s: %+v", want, o.coverage)
		}
		if e.exists(e.p.dropInPath()) || e.exists(e.p.delegatePath()) || e.ranCalls() != "" {
			t.Fatalf("%s: nothing else is changed", want)
		}
	}
	// a system that can't make one at all
	e := newPointEnv(t)
	e.resolvedLink()
	o := e.p.point(zoneCfg())
	if o.pointed != api.ResolverPointedNone || len(o.warnings) != 1 {
		t.Fatalf("%+v", o)
	}
	// older than the measured versions
	e, f := linkEnv(t, 254)
	o = e.p.point(zoneCfg())
	if o.pointed != api.ResolverPointedNone || f.links["weidns0"] != nil || !strings.Contains(o.coverage[0].Detail, "255") {
		t.Fatalf("%+v", o)
	}
}

// ---- the whole manager: fallback, then covered, then healed ----

func TestTheManagerHealsADeletedLinkAndSaysWhyItIsOnTheFallback(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	os.Remove(r.resolvConf())
	if err := os.Symlink("/run/systemd/resolve/stub-resolv.conf", r.resolvConf()); err != nil {
		t.Fatal(err)
	}
	f := newFakeLinks()
	f.links["weidns0"] = &linkInfo{Index: 3, Type: "dummy"} // somebody else's
	p := &unixPointer{
		conf: r.resolvConf(), dropInDir: filepath.Join(r.root, "etc", "systemd", "resolved.conf.d"), delegateDir: filepath.Join(r.root, "etc", "systemd", "dns-delegate.d"),
		hasSystemd: func() bool { return true }, systemctl: func(...string) string { return "" },
		resolvedActive: func() bool { return true }, systemdVersion: func() int { return 257 }, link: f.linker(),
	}
	r.m.pt = p
	// the probe: the machine's resolution reaches the resolver when the link is ours and set up in resolved
	r.m.probeFn = func(api.ResolverConfig, string) error {
		if l := f.links["weidns0"]; l != nil && l.ours() && len(f.sets) > 0 {
			return nil
		}
		return errors.New("no answer")
	}
	st := r.set(machineCfg(api.ResolverModeZone))
	if st.State != api.ResolverStateFallback || st.Pointed != api.ResolverPointedHosts || len(st.Warnings) == 0 || !strings.Contains(st.Warnings[0], "weidns0") {
		t.Fatalf("a weidns0 that is not ours is the fallback, with the reason: %+v", st)
	}
	if !strings.Contains(r.read(r.hosts), "# wei-resolver") {
		t.Fatal("the hosts lines")
	}
	if f.links["weidns0"].Up || len(f.links["weidns0"].Addrs) != 0 || len(f.log) != 0 {
		t.Fatal("the foreign link was not touched")
	}
	// the person's link goes: the next check makes ours, covers the machine and removes the hosts lines
	delete(f.links, "weidns0")
	r.m.opMu.Lock()
	r.m.reconcile()
	r.m.opMu.Unlock()
	st = r.m.status()
	if st.State != api.ResolverStateOK || st.Pointed != api.ResolverPointedResolved || !st.Verified || strings.Contains(r.read(r.hosts), "# wei-resolver") {
		t.Fatalf("%+v\n%s", st, r.read(r.hosts))
	}
	// our link is deleted by somebody: healed by the next check
	delete(f.links, "weidns0")
	time.Sleep(10 * time.Millisecond)
	r.m.opMu.Lock()
	r.m.reconcile()
	r.m.opMu.Unlock()
	if l := f.links["weidns0"]; l == nil || !l.ours() || !l.Up || r.m.status().State != api.ResolverStateOK {
		t.Fatalf("%+v %+v", l, r.m.status())
	}
	// removing the resolver removes the link
	if _, err := r.m.remove(); err != nil || f.links["weidns0"] != nil {
		t.Fatalf("%v", err)
	}
}
