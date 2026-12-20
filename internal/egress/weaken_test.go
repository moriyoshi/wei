package egress

import (
	"context"
	"net"
	"net/netip"
	"os"
	"testing"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

// No setting widens what is never reachable: whatever the configuration, the rules and the environment say, a connection to
// such an address is refused before a rule is read, and nothing dials it.
func TestNoConfigurationWeakensTheRefusedSet(t *testing.T) {
	refused := []string{"10.0.0.5", "127.0.0.1", "169.254.169.254", "192.168.1.1", "172.16.5.5", "100.64.1.1", "::1", "fe80::1", "fd00::1", "224.0.0.1", "0.0.0.0", "203.0.114.7"}
	configs := []Config{
		{Cap: Cap{Allow: []string{"*"}}},
		{Cap: Cap{Allow: []string{"0.0.0.0/0", "::/0"}}},
		{Cap: Cap{Allow: []string{"10.0.0.0/8", "127.0.0.1", "169.254.0.0/16", "192.168.0.0/16", "fe80::/10"}}},
		{Cap: Cap{Ports: []int{1, 80, 443, 65535}}},
		{Cap: Cap{Deny: []string{"nothing.example"}}, SpecRules: SpecHonor},
		{SpecRules: SpecPropose}, {SpecRules: SpecIgnore}, {Ask: false}, {HoldSeconds: 1 << 20, OnceSeconds: 1 << 20},
		{Limits: Limits{ConnectionsPerMachine: 1 << 30, PendingPerMachine: 1 << 30, ConnectionsTotal: 1 << 30, PendingTotal: 1 << 30}},
	}
	for i, cfg := range configs {
		cfg.Enabled, cfg.Ask = true, true
		clk := newClock()
		ref := NewRefuserWith(func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("203.0.114.7/32")} })
		p, err := OpenPolicy("", cfg, ref, clk.now)
		if err != nil {
			t.Fatalf("config %d: %v", i, err)
		}
		// every way a rule can get in
		for _, r := range []Rule{{Action: Allow, Host: "*"}, {Action: Allow, Host: "0.0.0.0/0"}, {Action: Allow, Host: "::/0"}} {
			r.Env = "e"
			_, _ = p.Add(r, "t")
			p.SyncSpec("e", "web", []Rule{r})
		}
		for _, h := range refused {
			for _, r := range []Rule{{Action: Allow, Host: h}, {Action: Allow, Host: h + "/32"}} {
				r.Env = "e"
				if _, err := p.Add(r, "t"); err == nil && !(r.Host == h+"/32" && netip.MustParseAddr(h).Is6()) {
					t.Errorf("config %d: a rule for %s was saved", i, r.Host)
				}
				p.SyncSpec("e", "db", []Rule{r})
			}
		}
		d := &Dialer{Refuser: ref, Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("127.0.0.1")}, nil
		}, Connect: func(_ context.Context, to netip.AddrPort) (net.Conn, error) {
			t.Errorf("config %d: connected to %v", i, to)
			return nil, os.ErrClosed
		}}
		for _, h := range refused {
			for _, mach := range []string{"web", "db", "other"} {
				x, err := dest.ParseTarget(bracket(h), 80)
				if err != nil {
					t.Fatal(h, err)
				}
				v := p.Evaluate(Query{Env: "e", Machine: mach, Target: x, Proto: "tcp", Ask: true})
				if v.Outcome != Refused {
					t.Errorf("config %d: %s from %s: %+v", i, h, mach, v)
				}
				if _, _, err := d.Dial(context.Background(), x); err == nil {
					t.Errorf("config %d: %s was dialed", i, h)
				}
			}
		}
		// a name that resolves only to refused addresses is not dialed either
		x, _ := dest.ParseTarget("rebind.example.org", 80)
		if _, _, err := d.Dial(context.Background(), x); err == nil {
			t.Errorf("config %d: a name that resolves to private addresses was dialed", i)
		}
	}
}

func bracket(h string) string {
	if a, err := netip.ParseAddr(h); err == nil && a.Is6() {
		return "[" + h + "]"
	}
	return h
}

// The seam of the test build is not in this build (the shipped daemon's), and where it is, it sits behind the refusal check.
func TestSeamIsNotThereByDefault(t *testing.T) {
	d := &Dialer{Refuser: NewRefuserWith(func() []netip.Prefix { return nil })}
	applySeam(d, nil)
	if !TestSeam && (d.Resolve != nil || d.Connect != nil) {
		t.Error("the shipped build has a seam")
	}
}
