package incusengine

import (
	"context"
	"slices"
	"testing"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/incus/incustest"
)

const leaseMAC = "00:16:3e:aa:bb:cc" // the fake's primary card

// Incus reports a VM's addresses only through its own agent in the guest. With
// that agent not answering (a Windows guest with the viosock fault), the state
// has no network, and the DHCP lease of the VM's card is what is shown.
func TestVMWithoutIncusAddressesShowsItsDHCPLease(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", vmSpec("vm"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "vm").Instance
	if m := r.machine("shop", "vm"); m.AddressSource != api.AddressSourceIncus || len(m.Addresses) == 0 {
		t.Fatalf("with a working agent: %v from %q", m.Addresses, m.AddressSource)
	}

	r.inc.SetAgentUnreachable(inst, true)
	r.inc.SeedLease(incustest.DefaultBridge, iapi.NetworkLease{Hostname: "other", Hwaddr: "00:16:3e:00:00:99", Address: "10.20.0.99", Type: "dynamic"})
	r.inc.SeedLease(incustest.DefaultBridge, iapi.NetworkLease{Hostname: "vm", Hwaddr: "00:16:3E:AA:BB:CC", Address: "10.20.0.42", Type: "dynamic"})
	r.inc.SeedLease(incustest.DefaultBridge, iapi.NetworkLease{Hostname: "vm", Hwaddr: leaseMAC, Address: "fd42::42", Type: "dynamic"})
	m, err := r.eng.GetMachine(ctx, "shop", "vm")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"10.20.0.42", "fd42::42"}; !slices.Equal(m.Addresses, want) || m.AddressSource != api.AddressSourceDHCPLease {
		t.Errorf("addresses %v from %q, want %v from the lease (the other MAC's lease must not be used)", m.Addresses, m.AddressSource, want)
	}
}

func TestLeaseOfAnotherMACIsNotUsed(t *testing.T) {
	r := newRig(t)
	r.put("shop", vmSpec("vm"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	r.inc.SetAgentUnreachable(r.machine("shop", "vm").Instance, true)
	r.inc.SeedLease(incustest.DefaultBridge, iapi.NetworkLease{Hwaddr: "00:16:3e:00:00:99", Address: "10.20.0.99", Type: "dynamic"})
	m, _ := r.eng.GetMachine(context.Background(), "shop", "vm")
	if len(m.Addresses) != 0 || m.AddressSource != "" {
		t.Errorf("%v from %q", m.Addresses, m.AddressSource)
	}
}

// A container's addresses are Incus's, whatever the leases say.
func TestContainerIgnoresLeases(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	inst := r.machine("shop", "web").Instance
	r.inc.SetAgentUnreachable(inst, true)
	r.inc.SeedLease(incustest.DefaultBridge, iapi.NetworkLease{Hwaddr: leaseMAC, Address: "10.20.0.42", Type: "dynamic"})
	m, _ := r.eng.GetMachine(ctx, "shop", "web")
	if len(m.Addresses) != 0 {
		t.Errorf("a container got %v from %q", m.Addresses, m.AddressSource)
	}
	if n := r.inc.CallCount("GetNetworkLeases"); n != 0 {
		t.Errorf("%d lease requests for a container", n)
	}
}

// One request for the leases of a network per full read, however many VMs are on it.
func TestLeasesAreReadOncePerNetworkPerRead(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", vmSpec("a"), vmSpec("b"), vmSpec("c"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	for _, n := range []string{"a", "b", "c"} {
		r.inc.SetAgentUnreachable(r.machine("shop", n).Instance, true)
	}
	before := r.inc.CallCount("GetNetworkLeases")
	if err := r.eng.resync(ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.inc.CallCount("GetNetworkLeases") - before; n != 1 {
		t.Errorf("%d lease requests for one read of 3 VMs on one network", n)
	}
}
