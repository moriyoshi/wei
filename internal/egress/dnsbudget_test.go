package egress_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/egress"
)

// The budgets of the names that no rule covers (dnsbudget.go, "egress.dns.limits"): with dns.gate: connect such a name is answered, so a stream of
// different, long ones would be a way out for data. Past the budget the lookup is REFUSED, whichever path asks (the machine's resolver, the gateway's DNS).

type budgetRig struct {
	*trig
	mu  sync.Mutex
	now time.Time
}

func newBudgetRig(t *testing.T, l egress.DNSLimits) *budgetRig {
	b := &budgetRig{now: time.Now()}
	b.trig = newTrigClock(t, egress.Config{DNSGate: egress.GateConnect, HoldSeconds: 5, DNSLimits: l}, func() time.Time { b.mu.Lock(); defer b.mu.Unlock(); return b.now })
	return b
}

func (b *budgetRig) advance(d time.Duration) { b.mu.Lock(); b.now = b.now.Add(d); b.mu.Unlock() }

func (b *budgetRig) ask(machine, name string) api.ResolverAnswer {
	b.t.Helper()
	// a pause between lookups keeps the rate limit out of what is measured here
	b.advance(50 * time.Millisecond)
	return b.svc.ResolveFor(context.Background(), "e", machine, q(name, dnsmessage.TypeA))
}

func TestTheNamesNoRuleCoversHaveABudgetAMinute(t *testing.T) {
	r := newBudgetRig(t, egress.DNSLimits{UnmatchedNamesPerMinute: 5, LongLabelNamesPerMinute: -1})
	for i := 0; i < 5; i++ {
		n := fmt.Sprintf("n%d.example.org", i)
		r.net.Name(n, "8.8.8.8")
		if a := r.ask("web", n); a.RCode != 0 || len(a.Addrs) != 1 {
			t.Fatalf("%s: %+v", n, a)
		}
	}
	r.net.Name("n5.example.org", "8.8.8.8")
	a := r.ask("web", "n5.example.org")
	if a.RCode != api.ResolverRCodeRefused || a.EDE != api.ResolverEDEProhibited || !strings.Contains(a.Why, "unmatched_names_per_minute") {
		t.Fatalf("the sixth different name in a minute: %+v", a)
	}
	// a name that was counted is answered again: a repeat carries nothing
	if a := r.ask("web", "n0.example.org"); a.RCode != 0 || len(a.Addrs) != 1 {
		t.Fatalf("%+v", a)
	}
	// the budget is the machine's own
	if a := r.ask("db", "n5.example.org"); a.RCode != 0 {
		t.Fatalf("another machine: %+v", a)
	}
	// a minute later the first names have left the window: a new name fits
	r.advance(time.Minute)
	if a := r.ask("web", "n5.example.org"); a.RCode != 0 || len(a.Addrs) != 1 {
		t.Fatalf("after a minute: %+v", a)
	}
	// the refusal is one aggregated line, with the count, and no name in it (the names of a tunnel would make a line each)
	var lines int
	for _, e := range r.svc.Log("e", time.Time{}, 200) {
		if e.Kind == "limit" && strings.Contains(e.Detail, "that no rule covers") {
			lines++
			if e.Destination != "" || e.Count != 1 {
				t.Errorf("%+v", e)
			}
		}
	}
	if lines != 1 {
		t.Fatalf("%d lines", lines)
	}
}

func TestANameWithALongLabelHasASmallerBudget(t *testing.T) {
	r := newBudgetRig(t, egress.DNSLimits{UnmatchedNamesPerMinute: -1, LongLabelNamesPerMinute: 3})
	long := func(i int) string {
		return fmt.Sprintf("%s%d.example.org", strings.Repeat("x", egress.LongLabel-2), 10+i)
	} // 40 characters
	for i := 0; i < 3; i++ {
		r.net.Name(long(i), "8.8.8.8")
		if a := r.ask("web", long(i)); a.RCode != 0 {
			t.Fatalf("%d: %+v", i, a)
		}
	}
	r.net.Name(long(3), "8.8.8.8")
	if a := r.ask("web", long(3)); a.RCode != api.ResolverRCodeRefused || !strings.Contains(a.Why, "long_label_names_per_minute") {
		t.Fatalf("%+v", a)
	}
	// a name of labels under 40 characters is not counted in it, and none of this limits the other budget (turned off)
	for i := 0; i < 30; i++ {
		n := fmt.Sprintf("api%d.example.org", i)
		r.net.Name(n, "8.8.8.8")
		if a := r.ask("web", n); a.RCode != 0 {
			t.Fatalf("%s: %+v", n, a)
		}
	}
}

func TestADefaultBudgetIsTheDesignsAndANameARuleCoversIsNoneOfItsBusiness(t *testing.T) {
	r := newBudgetRig(t, egress.DNSLimits{})
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "**.allowed.example.org", Ports: []int{443}}, "t"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < egress.DefaultUnmatchedNamesPerMinute; i++ {
		n := fmt.Sprintf("n%d.example.org", i)
		r.net.Name(n, "8.8.8.8")
		if a := r.ask("web", n); a.RCode != 0 {
			t.Fatalf("%s: %+v", n, a)
		}
	}
	r.net.Name("over.example.org", "8.8.8.8")
	if a := r.ask("web", "over.example.org"); a.RCode != api.ResolverRCodeRefused {
		t.Fatalf("the 121st different name: %+v", a)
	}
	// names that a rule allows are never counted
	for i := 0; i < 200; i++ {
		n := fmt.Sprintf("%s%d.allowed.example.org", strings.Repeat("y", 50), i)
		r.net.Name(n, "8.8.4.4")
		if a := r.ask("web", n); a.RCode != 0 || len(a.Addrs) != 1 {
			t.Fatalf("%d: %+v", i, a)
		}
	}
}

func TestTheBudgetsHoldForTheGatewaysDNSToo(t *testing.T) {
	r := newBudgetRig(t, egress.DNSLimits{UnmatchedNamesPerMinute: 2})
	for i, want := range []dnsmessage.RCode{dnsmessage.RCodeSuccess, dnsmessage.RCodeSuccess, dnsmessage.RCodeRefused} {
		n := fmt.Sprintf("g%d.example.org", i)
		r.net.Name(n, "8.8.8.8")
		r.advance(50 * time.Millisecond)
		if rc, _, ok := r.query("127.0.0.2", n, dnsmessage.TypeA, false); !ok || rc != want {
			t.Fatalf("%s: %v %v, want %v", n, ok, rc, want)
		}
	}
}
