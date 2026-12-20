//go:build linux

package guest

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/vishvananda/netlink"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The calls to resolved, as the agent's D-Bus client will make them: what a link of the agent's has to say to resolved (R5: the server, a routing-only
// domain, no default route).
func TestTheCallsThatSetTheLinkInResolved(t *testing.T) {
	calls := linkDNSCalls(7, &api.LinkDNS{Server: "127.0.0.57", Domains: []string{"~wei.internal"}})
	want := []busCall{
		{"SetLinkDNS", "ia(iay)", []any{int32(7), []any{[]any{int32(2), []any{byte(127), byte(0), byte(0), byte(57)}}}}},
		{"SetLinkDomains", "ia(sb)", []any{int32(7), []any{[]any{"wei.internal", true}}}},
		{"SetLinkDefaultRoute", "ib", []any{int32(7), false}},
		{"SetLinkDNSOverTLS", "is", []any{int32(7), "no"}},
		{"SetLinkDNSSEC", "is", []any{int32(7), "no"}},
		{"SetLinkLLMNR", "is", []any{int32(7), "no"}},
		{"SetLinkMulticastDNS", "is", []any{int32(7), "no"}},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("%#v", calls)
	}
}

// The real netlink side, in a namespace of its own: the mark is the alias, the address and the up flag are set, a link
// that is not ours reads as not ours, and the address check sees the holder.
//
// It runs in a child process that is in a user and a network namespace of its own: a thread that has been in a namespace can start new threads that
// stay in it, so doing this in the test's own process would put the tests that run after it in a machine with no loopback address.
func TestTheNetlinkSideOfTheLinkInANamespace(t *testing.T) {
	if os.Getenv("WEI_LINK_NS_CHILD") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestTheNetlinkSideOfTheLinkInANamespace$", "-test.v")
		cmd.Env = append(os.Environ(), "WEI_LINK_NS_CHILD=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Skip("cannot make a namespace: ", err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		if strings.Contains(out.String(), "--- SKIP") {
			t.Skip(out.String())
		}
		return
	}
	func() {
		var n linkNet = netlinkLinks{}
		if l, err := n.byName("weidns0"); err != nil || l != nil {
			t.Fatalf("%v %v", l, err)
		}
		if err := n.addDummy("weidns0"); err != nil {
			if errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EPERM) {
				t.Skip("no dummy link here: ", err)
			}
			t.Fatal(err)
		}
		l, err := n.byName("weidns0")
		if err != nil || l == nil || l.Type != "dummy" || l.Alias != "" || l.Up || len(l.Addrs) != 0 {
			t.Fatalf("%+v %v", l, err)
		}
		if err := n.setAlias(l.Index, resolverLinkAlias); err != nil {
			t.Fatal(err)
		}
		if l, _ = n.byName("weidns0"); !l.ours() {
			t.Fatalf("the alias is the mark: %+v", l)
		}
		p := netip.MustParsePrefix(resolverLinkAddr)
		if err := n.addAddr(l.Index, p); err != nil {
			t.Fatal(err)
		}
		if err := n.addAddr(l.Index, p); err != nil {
			t.Fatalf("an address that is there is no error: %v", err)
		}
		if err := n.setUp(l.Index); err != nil {
			t.Fatal(err)
		}
		if l, _ = n.byName("weidns0"); !l.Up || len(l.Addrs) != 1 || l.Addrs[0] != p {
			t.Fatalf("%+v", l)
		}
		if h, err := n.holder(l.Index, p.Addr()); err != nil || h != "" {
			t.Fatalf("it is ours: %q %v", h, err)
		}
		if h, err := n.holder(0, p.Addr()); err != nil || h != "weidns0" {
			t.Fatalf("another interface that wants the address finds the holder: %q %v", h, err)
		}
		// a link of a person's is not ours, whatever its type
		la := netlink.NewLinkAttrs()
		la.Name = "other0"
		if err := netlink.LinkAdd(&netlink.Dummy{LinkAttrs: la}); err != nil {
			t.Fatal(err)
		}
		if o, _ := n.byName("other0"); o == nil || o.ours() || o.Type != "dummy" || o.Alias != "" {
			t.Fatalf("%+v", o)
		}
		// the whole of the link: ensure with a bus that says yes, then remove
		z := newZoneLink(n, fakeBus{newFakeLinks()})
		if removed, err := z.remove(); err != nil || !removed {
			t.Fatalf("%v %v", removed, err)
		}
		if err := z.ensure(zoneCfg()); err != nil {
			t.Fatal(err)
		}
		if removed, err := z.remove(); err != nil || !removed {
			t.Fatalf("%v %v", removed, err)
		}
		if l, _ = n.byName("weidns0"); l != nil {
			t.Fatal("removed")
		}
		if o, _ := n.byName("other0"); o == nil {
			t.Fatal("a link that is not ours stays")
		}
	}()
}
