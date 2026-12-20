package isolate_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	. "github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/isolate/isolatetest"
)

func newSwitchServer(t *testing.T, l *links) (*Server, *isolatetest.NFT, *isolatetest.Switch) {
	t.Helper()
	f := &isolatetest.NFT{}
	sw := isolatetest.NewSwitch()
	s := &Server{NFT: f, StateDir: t.TempDir(), Heal: -1, Links: l.get, Watch: func(context.Context) <-chan struct{} { return l.ev }, PortWait: 300 * time.Millisecond, Switch: sw}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, f, sw
}

const swBridge = "iso0a1b2c3d"

func TestAPortOnItsBridgeGetsItsStaticEntryAndTheBridgeItsAgeing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := newLinks()
	s, _, sw := newSwitchServer(t, l)
	s.Do(ctx, Request{Op: "add", Bridge: swBridge})
	ports := samplePorts()
	if r := s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: ports}); !r.OK {
		t.Fatal(r.Error)
	}
	if len(sw.Pins()) != 0 || sw.Ageing(swBridge) {
		t.Errorf("the bridge was changed before any port of it exists: %v", sw.Pins())
	}
	go s.Serve(ctx, nopListener{})
	l.add("wp0123456789")
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: swBridge, Name: "wp0123456789"}); !r.OK {
		t.Fatal(r.Error)
	}
	if got, want := sw.Pins(), []string{"wp0123456789 00:16:3e:aa:bb:cc"}; !reflect.DeepEqual(got, want) {
		t.Errorf("entries %v, want %v", got, want)
	}
	if !sw.Ageing(swBridge) {
		t.Error("the bridge has not got the long ageing time")
	}
	// The other machine's port does not exist yet, and nothing was made for it.
	l.add("wpabcdef0123")
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: swBridge, Name: "wpabcdef0123"}); !r.OK {
		t.Fatal(r.Error)
	}
	if len(sw.Pins()) != 2 {
		t.Errorf("entries %v", sw.Pins())
	}
}

func TestAPortThatIsNotOnItsBridgeYetIsWaitedForAndThenPinned(t *testing.T) {
	// Incus makes the veth, then puts it on the bridge: the interface exists a moment before it is a port.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := newLinks()
	s, _, sw := newSwitchServer(t, l)
	s.Do(ctx, Request{Op: "add", Bridge: swBridge})
	s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: samplePorts()[:1]})
	go s.Serve(ctx, nopListener{})
	sw.SetNotOnBridge("wp0123456789", true)
	l.add("wp0123456789")
	go func() { time.Sleep(80 * time.Millisecond); sw.SetNotOnBridge("wp0123456789", false); l.poke() }()
	start := time.Now()
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: swBridge, Name: "wp0123456789"}); !r.OK {
		t.Fatalf("a port that comes to its bridge while the check waits: %s", r.Error)
	}
	if time.Since(start) < 70*time.Millisecond {
		t.Errorf("the check did not wait for the bridge: %v", time.Since(start))
	}
	if len(sw.Pins()) != 1 {
		t.Errorf("entries %v", sw.Pins())
	}
	// One that never comes to its bridge is not a held port: the daemon stops that machine.
	s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: samplePorts()})
	sw.SetNotOnBridge("wpabcdef0123", true)
	l.add("wpabcdef0123")
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: swBridge, Name: "wpabcdef0123"}); r.OK || !strings.Contains(r.Error, "static entry") {
		t.Errorf("a port that is not on its bridge was taken as held: %+v", r)
	}
}

func TestACheckOfAPortSaysWhenTheSwitchLostItsEntry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := newLinks()
	s, _, sw := newSwitchServer(t, l)
	s.Do(ctx, Request{Op: "add", Bridge: swBridge})
	l.add("wp0123456789")
	s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: samplePorts()[:1]})
	go s.Serve(ctx, nopListener{})
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: swBridge, Name: "wp0123456789"}); !r.OK {
		t.Fatal(r.Error)
	}
	sw.Lose("wp0123456789") // `bridge fdb` of another tool
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: swBridge, Name: "wp0123456789"}); r.OK || !strings.Contains(r.Error, "no static entry") {
		t.Errorf("an entry that is gone was not noticed by the check: %+v", r)
	}
	// And a switch that fails is an error of the port, not a silent downgrade.
	sw.SetFail(errors.New("netlink: operation not permitted"))
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: swBridge, Name: "wp0123456789"}); r.OK {
		t.Errorf("a failing switch was taken as held: %+v", r)
	}
	sw.SetFail(nil)
	if r := s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: samplePorts()[:1]}); !r.OK {
		t.Fatal(r.Error)
	}
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: swBridge, Name: "wp0123456789"}); !r.OK {
		t.Errorf("a port whose entry was made again: %+v", r)
	}
}

func TestTheHealMakesTheEntriesAgain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := newLinks()
	s, _, sw := newSwitchServer(t, l)
	s.Heal = 20 * time.Millisecond
	s.Do(ctx, Request{Op: "add", Bridge: swBridge})
	l.add("wp0123456789")
	s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: samplePorts()[:1]})
	if len(sw.Pins()) != 1 {
		t.Fatalf("entries %v", sw.Pins())
	}
	sw.Lose("wp0123456789")
	go s.Serve(ctx, nopListener{})
	eventually(t, func() bool { return len(sw.Pins()) == 1 }, "the entry that another tool removed was not made again")
}

func TestADeviceMadeAgainIsPinnedAgainAndAPortThatGoesLeavesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := newLinks()
	s, _, sw := newSwitchServer(t, l)
	s.Do(ctx, Request{Op: "add", Bridge: swBridge})
	l.add("wp0123456789")
	s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: samplePorts()[:1]})
	go s.Serve(ctx, nopListener{})
	// The machine stops: the kernel takes the entry with the interface, and a new device of the same name is another one.
	sw.Lose("wp0123456789")
	l.del("wp0123456789")
	l.add("wp0123456789")
	eventually(t, func() bool { return len(sw.Pins()) == 1 }, "the new device did not get its entry")
	n := len(sw.Calls())
	// Nothing happens for an event that changes nothing: no netlink call for a port that is held and whose device is the same.
	l.poke()
	time.Sleep(50 * time.Millisecond)
	if got := sw.Calls()[n:]; len(got) != 0 {
		t.Errorf("an event that changed nothing made calls: %v", got)
	}
	// The machine is destroyed while its interface is still there (it never is, but the list is what says): the port is given back.
	if r := s.Do(ctx, Request{Op: "ports", Bridge: swBridge}); !r.OK {
		t.Fatal(r.Error)
	}
	if len(sw.Pins()) != 0 || !sw.Flooded("wp0123456789") {
		t.Errorf("a port that is no longer ours was left pinned: %v flooded=%v", sw.Pins(), sw.Flooded("wp0123456789"))
	}
}

func TestAPortThatChangesItsMACIsPinnedForTheNewOne(t *testing.T) {
	ctx := context.Background()
	l := newLinks()
	s, _, sw := newSwitchServer(t, l)
	s.Do(ctx, Request{Op: "add", Bridge: swBridge})
	l.add("wp0123456789")
	p := samplePorts()[:1]
	s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: p})
	p[0].MAC = "00:16:3e:de:ad:01"
	if r := s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: p}); !r.OK {
		t.Fatal(r.Error)
	}
	if got, want := sw.Pins(), []string{"wp0123456789 00:16:3e:de:ad:01"}; !reflect.DeepEqual(got, want) {
		t.Errorf("entries %v, want %v", got, want)
	}
}

func TestOnlyOurPortsOfOurBridgesReachTheSwitch(t *testing.T) {
	ctx := context.Background()
	l := newLinks()
	s, _, sw := newSwitchServer(t, l)
	s.Do(ctx, Request{Op: "add", Bridge: swBridge})
	l.add("wp0123456789")
	l.add("eth0")
	l.add("incusbr0")
	for _, r := range []Request{
		{Op: "ports", Bridge: "incusbr0", Ports: samplePorts()[:1]},
		{Op: "ports", Bridge: swBridge, Ports: []Port{{Name: "eth0", MAC: "00:16:3e:aa:bb:cc", Address: "10.99.10.2"}}},
		{Op: "ports", Bridge: swBridge, Ports: []Port{{Name: "wp0123456789", MAC: "01:00:5e:00:00:01", Address: "10.99.10.2"}}},
	} {
		if resp := s.Do(ctx, r); resp.OK {
			t.Errorf("%+v accepted", r)
		}
	}
	if len(sw.Pins()) != 0 || len(sw.Calls()) != 0 {
		t.Errorf("a refused request reached the switch: %v %v", sw.Pins(), sw.Calls())
	}
}

func TestWithoutASwitchTheChainsAreAsBefore(t *testing.T) {
	ctx := context.Background()
	l := newLinks()
	s, f := newPortServer(t, l)
	s.Do(ctx, Request{Op: "add", Bridge: swBridge})
	l.add("wp0123456789")
	s.Do(ctx, Request{Op: "ports", Bridge: swBridge, Ports: samplePorts()[:1]})
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: swBridge, Name: "wp0123456789"}); !r.OK {
		t.Fatal(r.Error)
	}
	if got := chainsOf(t, f); len(got) != 1 {
		t.Errorf("chains %v", got)
	}
}
