package egress_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
)

// The environment's zone: a machine's name in it resolves to the machine's address on the isolated network, whatever rules there are, and
// nothing about it is looked up on the host.
func TestZoneNamesResolveToThePeersAddressesAndNeverLeaveTheHost(t *testing.T) {
	auth := egresstest.NewAuthority(t, nil)
	r := newTrigWith(t, egress.Config{HoldSeconds: 30}, auth)
	// A name that the world resolves differently: the zone is answered by the daemon, not by the host's resolver.
	r.net.Name("db.e.wei.internal", "8.8.8.8")
	for name, want := range map[string]string{
		"db.e.wei.internal":       "127.0.0.3",
		"DB.E.WEI.INTERNAL":       "127.0.0.3", // case does not matter in a DNS name
		"x.y.db.e.wei.internal":   "127.0.0.3", // a name under the machine's is the machine's
		"web.e.wei.internal":      "127.0.0.2",
		"api.web.e.wei.internal.": "127.0.0.2",
	} {
		rc, a, ok := r.query("127.0.0.2", name, dnsmessage.TypeA, false)
		if !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 || a[0] != netip.MustParseAddr(want) {
			t.Errorf("%s: %v %v %v, want %s", name, ok, rc, a, want)
		}
	}
	// AAAA: the name exists and has no such address.
	if rc, a, ok := r.query("127.0.0.2", "db.e.wei.internal", dnsmessage.TypeAAAA, false); !ok || rc != dnsmessage.RCodeSuccess || len(a) != 0 {
		t.Errorf("AAAA: %v %v %v", ok, rc, a)
	}
	// Over TCP too.
	if rc, a, ok := r.query("127.0.0.2", "db.e.wei.internal", dnsmessage.TypeA, true); !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 {
		t.Errorf("tcp: %v %v %v", ok, rc, a)
	}
	// What is not a machine of the environment, and another environment's zone, do not exist; the apex is no host.
	for _, name := range []string{"nope.e.wei.internal", "db.other.wei.internal", "e.wei.internal", "wei.internal", "db.wei.internal"} {
		if rc, a, ok := r.query("127.0.0.2", name, dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError || len(a) != 0 {
			t.Errorf("%s: %v %v %v", name, ok, rc, a)
		}
	}
	// None of it raised a question or a log line of a refusal: no rule is asked about the zone.
	if p := r.svc.PendingOf("e"); len(p) != 0 {
		t.Errorf("a zone name raised a question: %+v", p)
	}
}

// A grant adds names: an alias in the zone resolves to its machine; a machine that is stopped has no address to give.
func TestZoneAliasesFollowTheGrants(t *testing.T) {
	auth := egresstest.NewAuthority(t, nil)
	if _, _, err := auth.Ensure(context.Background(), "e"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SetGrant(context.Background(), "e", "db", []string{"api", "admin.e.wei.internal"}, provapi.CertSourcePerson, "test"); err != nil {
		t.Fatal(err)
	}
	r := newTrigWith(t, egress.Config{}, auth)
	for _, name := range []string{"api.e.wei.internal", "admin.e.wei.internal"} {
		if rc, a, ok := r.query("127.0.0.2", name, dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 || a[0] != netip.MustParseAddr("127.0.0.3") {
			t.Errorf("%s: %v %v %v", name, ok, rc, a)
		}
	}
	// An alias that nobody holds, and the same alias in another environment's zone, are not names.
	for _, name := range []string{"other.e.wei.internal", "api.f.wei.internal"} {
		if rc, _, ok := r.query("127.0.0.2", name, dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError {
			t.Errorf("%s: %v %v", name, ok, rc)
		}
	}
}

// With the plugin off the zone still answers the machines' own names, and nothing else.
func TestZoneWithoutAPluginAnswersOwnNamesOnly(t *testing.T) {
	r := newTrig(t, egress.Config{})
	if rc, a, ok := r.query("127.0.0.2", "db.e.wei.internal", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 {
		t.Errorf("own name: %v %v %v", ok, rc, a)
	}
	if rc, _, ok := r.query("127.0.0.2", "api.e.wei.internal", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError {
		t.Errorf("an alias with no plugin: %v %v", ok, rc)
	}
}

// A rule can't make the host inspect (or allow) a name of the zone or an address of the peers range: the creation is refused naming the host.
func TestNoRuleForTheZoneOrThePeersRange(t *testing.T) {
	r := newTrig(t, egress.Config{})
	for _, host := range []string{"db.e.wei.internal", "*.e.wei.internal", "e.wei.internal", "10.99.0.0/16", "10.99.7.5"} {
		for _, inspect := range []bool{true, false} {
			_, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Action: "allow", Host: host, Inspect: inspect}, "t")
			var re *egress.RefusedError
			if err == nil || !errors.As(err, &re) {
				t.Errorf("%s (inspect %v): %v", host, inspect, err)
			}
		}
	}
}

// The machines of an environment whose certs plugin is turned on trust the environment CA (the root of the environment's own names) whatever the
// rules and grants say, and not the inspection CA, which they get only while a rule inspects.
func TestTheEnvironmentCAIsInTheMachinesWhileThePluginIsOn(t *testing.T) {
	r := newIRig(t, true, func(o *egress.Options) { o.GrantsTTL = 30 * time.Millisecond })
	var info provapi.CertAuthority
	waitFor(t, "the environment CA in the machine", func() bool {
		var err error
		if info, _, err = r.auth.Ensure(context.Background(), "e"); err != nil || info.Environment == nil {
			return false
		}
		return envCAFile(r.guest) == info.Environment.Certificate
	})
	if caFile(r.guest) != "" {
		t.Fatal("the inspection CA is in the machine although no rule inspects")
	}
	if info.Inspection == nil || info.Inspection.Fingerprint == info.Environment.Fingerprint {
		t.Fatalf("the two CAs are one: %+v", info)
	}
	// Grants change nothing of that.
	if _, err := r.auth.SetGrant(context.Background(), "e", "web", nil, provapi.CertSourcePerson, "test"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if envCAFile(r.guest) != info.Environment.Certificate || caFile(r.guest) != "" {
		t.Fatal("a grant changed what the machine trusts")
	}
	if v, ok := r.svc.MachineEgress("e", "web"); !ok || v.EnvironmentTrust == nil || v.EnvironmentTrust.State != provapi.InspectionOK || v.EnvironmentTrust.Fingerprint != info.Environment.Fingerprint {
		t.Fatalf("the machine's view: %+v", v.EnvironmentTrust)
	}
	if got := r.host.EnvCAInstalled(); len(got) == 0 {
		t.Fatal("the agent was never asked for the environment CA")
	}
}

// The environment CA is rotated: the machines are given the new one in place.
func TestARotatedEnvironmentCAReplacesTheOldOneInTheMachines(t *testing.T) {
	r := newIRig(t, true)
	a, _, err := r.auth.Ensure(context.Background(), "e")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the environment CA in the machine", func() bool { return envCAFile(r.guest) == a.Environment.Certificate })
	n, err := r.svc.RotateAuthority("e", provapi.CertCAEnvironment, "test")
	if err != nil {
		t.Fatal(err)
	}
	if n.Environment.Fingerprint == a.Environment.Fingerprint || n.Inspection.Fingerprint != a.Inspection.Fingerprint {
		t.Fatal("rotating the environment CA changed the wrong one")
	}
	waitFor(t, "the new environment CA in the machine", func() bool { return envCAFile(r.guest) == n.Environment.Certificate })
}

// A plugin that is down keeps what the machines hold (the environment CA is not a gate); turned off, it takes the environment CA out of them, and turned
// on again it is put back. The inspection CA is another matter: it follows the rules.
func TestTheEnvironmentCAStaysWhileThePluginIsDownAndGoesWhenItIsTurnedOff(t *testing.T) {
	r := newIRig(t, true)
	a, _, err := r.auth.Ensure(context.Background(), "e")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the environment CA in the machine", func() bool { return envCAFile(r.guest) == a.Environment.Certificate })
	r.auth.SetState("e", "error")
	time.Sleep(400 * time.Millisecond)
	if envCAFile(r.guest) != a.Environment.Certificate {
		t.Fatal("a plugin that is down took the environment CA away")
	}
	r.auth.Disable("e")
	waitFor(t, "the environment CA out of the machine", func() bool { return envCAFile(r.guest) == "" })
	if v, _ := r.svc.MachineEgress("e", "web"); v.EnvironmentTrust == nil || v.EnvironmentTrust.State != provapi.InspectionOff {
		t.Fatalf("%+v", v.EnvironmentTrust)
	}
	if len(r.host.EnvCARemoved()) == 0 {
		t.Fatal("the agent was never asked to take it out")
	}
	r.auth.Enable("e")
	waitFor(t, "the environment CA back in the machine", func() bool { return envCAFile(r.guest) == a.Environment.Certificate })
}

// A machine that is not isolated is a machine of the environment too, and its agent is given the environment CA like the isolated ones (and never the
// inspection CA, which only a machine whose traffic is inspected needs). Its trust is listed with the others'; it goes with the plugin and with the machine.
func TestAnOrdinaryMachineGetsTheEnvironmentCAToo(t *testing.T) {
	r := newIRig(t, true)
	plain := r.host.AddPlain("e", "ordinary")
	a, _, err := r.auth.Ensure(context.Background(), "e")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the environment CA in the ordinary machine", func() bool { return envCAFile(plain) == a.Environment.Certificate })
	if caFile(plain) != "" {
		t.Fatal("the inspection CA is in a machine that is not isolated")
	}
	waitFor(t, "its trust in the list", func() bool {
		for _, m := range r.svc.InspectionOf("e") {
			if m.Machine == "ordinary" {
				return m.EnvironmentState == provapi.InspectionOK && m.EnvironmentFingerprint == a.Environment.Fingerprint && m.State == provapi.InspectionOff
			}
		}
		return false
	})
	// Rotated: replaced in place, in the ordinary machine too.
	n, err := r.svc.RotateAuthority("e", provapi.CertCAEnvironment, "test")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the new environment CA in the ordinary machine", func() bool { return envCAFile(plain) == n.Environment.Certificate })
	// A plugin that is down changes nothing; turned off, it takes the CA out of the ordinary machine as well.
	r.auth.SetState("e", "error")
	time.Sleep(300 * time.Millisecond)
	if envCAFile(plain) != n.Environment.Certificate {
		t.Fatal("a plugin that is down took the environment CA out of the ordinary machine")
	}
	r.auth.Disable("e")
	waitFor(t, "the environment CA out of the ordinary machine", func() bool { return envCAFile(plain) == "" })
	r.auth.Enable("e")
	waitFor(t, "the environment CA back in the ordinary machine", func() bool { return envCAFile(plain) == n.Environment.Certificate })
}

// An ordinary machine that is destroyed (and one that was isolated and is not any more) is told to take the environment CA out, once it is not listed.
func TestTheEnvironmentCAIsTakenOutOfAnOrdinaryMachineThatLeaves(t *testing.T) {
	r := newIRig(t, true)
	plain := r.host.AddPlain("e", "ordinary")
	a, _, _ := r.auth.Ensure(context.Background(), "e")
	waitFor(t, "the environment CA in the ordinary machine", func() bool { return envCAFile(plain) == a.Environment.Certificate })
	r.host.Remove("e", "ordinary")
	waitFor(t, "the agent asked to take it out", func() bool { return slices.Contains(r.host.EnvCARemoved(), "e/ordinary") })
}

// A machine whose agent is too old to know the environment CA is told why, and the inspection CA is not touched by it.
func TestAnAgentWithoutTheEnvironmentCACapabilityIsToldSoAndNothingBreaks(t *testing.T) {
	r := newIRig(t, true)
	a, _, _ := r.auth.Ensure(context.Background(), "e")
	waitFor(t, "the environment CA in the machine", func() bool { return envCAFile(r.guest) == a.Environment.Certificate })
	r.guest.NoCA(true) // the agent is replaced by an older one; the environment CA is made again, so the machine has to be asked
	if _, err := r.svc.RotateAuthority("e", provapi.CertCAEnvironment, "test"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the reason", func() bool {
		v, _ := r.svc.MachineEgress("e", "web")
		return v.EnvironmentTrust != nil && v.EnvironmentTrust.State == provapi.InspectionUnsupported && strings.Contains(v.EnvironmentTrust.Reason, "egress-env-ca/1")
	})
}
