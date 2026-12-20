package egress_test

import (
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
)

// egress.dns.gate: connect. A lookup of a name that nothing decides is answered with no question (the question comes with the
// connection to what it answered); a name that a deny rule covers, and the rate of lookups, are what they were.
func TestDNSGateConnectAnswersAnUnknownNameAndAsksWithTheConnection(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 30, DNSGate: egress.GateConnect})
	r.net.Name("new.example.org", "8.8.8.8")
	start := time.Now()
	rc, a, ok := r.query("127.0.0.2", "new.example.org", dnsmessage.TypeA, false)
	if !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 || a[0] != netip.MustParseAddr("8.8.8.8") {
		t.Fatalf("the lookup: %v %v %v", ok, rc, a)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("the lookup waited %v for nobody", time.Since(start))
	}
	if p := r.svc.PendingOf("e"); len(p) != 0 {
		t.Fatalf("a lookup raised a question under gate connect: %+v", p)
	}
	// The connection to the address it got is the question, and it names the lookup.
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.to("127.0.0.2", "8.8.8.8:443")
		c, err := r.dial("127.0.0.2")
		if err == nil {
			c.SetReadDeadline(time.Now().Add(3 * time.Second))
			c.Read(make([]byte, 1))
			c.Close()
		}
	}()
	p := r.waitPending(1)[0]
	if p.Kind == "dns" || p.Port != 443 || p.Address != "8.8.8.8" || len(p.Names) != 1 || p.Names[0] != "new.example.org" {
		t.Fatalf("the question of the connection: %+v", p)
	}
	_, _ = r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "deny", Scope: "once"}, "me")
	<-done
}

func TestDNSGateConnectStillAnswersNXDOMAINForADeniedName(t *testing.T) {
	r := newTrig(t, egress.Config{DNSGate: egress.GateConnect})
	r.net.Name("bad.example.org", "8.8.4.4")
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Action: "deny", Host: "bad.example.org"}, "t"); err != nil {
		t.Fatal(err)
	}
	if rc, a, ok := r.query("127.0.0.2", "bad.example.org", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError || len(a) != 0 {
		t.Errorf("a denied name: %v %v %v", ok, rc, a)
	}
	// A name that resolves to an address that is never reachable is not answered either.
	r.net.Name("inside.example.org", "10.1.2.3")
	if rc, _, ok := r.query("127.0.0.2", "inside.example.org", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError {
		t.Errorf("a private answer: %v %v", ok, rc)
	}
	// A machine that is not asked about anything: an unknown name is refused, gate or no gate.
	r.svc.Policy().SetAsk("e", "db", false)
	r.net.Name("free.example.org", "8.8.8.8")
	if rc, _, ok := r.query("127.0.0.3", "free.example.org", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError {
		t.Errorf("a machine that is not asked about: %v %v", ok, rc)
	}
}

func TestDNSGateStrictIsTheDefaultAndShownInTheOverview(t *testing.T) {
	r := newTrig(t, egress.Config{})
	if g := r.svc.Overview().Settings.DNSGate; g != egress.GateStrict {
		t.Errorf("the default gate is %q", g)
	}
	r2 := newTrig(t, egress.Config{DNSGate: egress.GateConnect})
	if g := r2.svc.Overview().Settings.DNSGate; g != egress.GateConnect {
		t.Errorf("the gate is %q", g)
	}
}
