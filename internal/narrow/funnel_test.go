package narrow_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/narrow"
)

// A rule that a person opened for the machine as it is now.
var funnelled = narrow.Rule{Env: "shop", Machine: "web", Instance: "i1", Funnel: []narrow.FunnelPort{{PublicPort: 443, MachinePort: 8080, Instance: "i1", Rev: 7}}}

func TestFunnelConnectionReachesThePortOfTheRuleOnly(t *testing.T) {
	c, _ := setup(t, funnelled)
	ctx := context.Background()
	// The program names the public port; the daemon names the machine's port. Nothing else is reachable that way.
	conn, err := c.ConnectFunnel(ctx, "shop", "web", 443)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte("hello"))
	conn.(interface{ CloseWrite() error }).CloseWrite()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if b, err := io.ReadAll(conn); err != nil || string(b) != "hello" {
		t.Fatalf("%q %v", b, err)
	}
	// A public port that has no rule, one that Funnel does not serve, and the plain port route (the rule's port is not on the list of ports).
	_, err = c.ConnectFunnel(ctx, "shop", "web", 8443)
	refusedWith(t, err, http.StatusForbidden, "public_port")
	_, err = c.ConnectFunnel(ctx, "shop", "web", 22)
	refusedWith(t, err, http.StatusBadRequest, "public_port")
	_, err = c.Connect(ctx, "shop", "web", 8080)
	refusedWith(t, err, http.StatusForbidden, "port")
	_, err = c.ConnectFunnel(ctx, "shop", "db", 443)
	refusedWith(t, err, http.StatusForbidden, "machine")
}

func TestFunnelRuleListedOnlyForTheMachineItWasOpenedFor(t *testing.T) {
	c, fe := setup(t, funnelled)
	l, _ := c.List(context.Background())
	if len(l) != 1 || len(l[0].Funnel) != 1 || l[0].Funnel[0].PublicPort != 443 || l[0].Funnel[0].Rev != 7 {
		t.Fatalf("%+v", l)
	}
	// Made again under the same name: the machine is not enabled, and the rule goes with it.
	fe.id = "i2"
	l, _ = c.List(context.Background())
	if len(l[0].Funnel) != 0 {
		t.Fatalf("a rule is told for a machine that was made again: %+v", l)
	}
}

// follow_recreate carries the membership and never a Funnel rule: the machine is enabled, and the rule (made for the one before it) is not served.
func TestFollowRecreateNeverCarriesAFunnelRule(t *testing.T) {
	r := funnelled
	r.FollowRecreate = true
	c, fe := setup(t, r)
	fe.id = "i2"
	ctx := context.Background()
	l, _ := c.List(ctx)
	if len(l) != 1 || l[0].State == "replaced" || len(l[0].Funnel) != 0 {
		t.Fatalf("the membership follows and the rule does not: %+v", l)
	}
	_, err := c.ConnectFunnel(ctx, "shop", "web", 443)
	refusedWith(t, err, http.StatusForbidden, "public_port")
	// A machine whose identity can't be told is not served either.
	fe.id, fe.idErr = "i1", io.ErrClosedPipe
	_, err = c.ConnectFunnel(ctx, "shop", "web", 443)
	refusedWith(t, err, http.StatusForbidden, "public_port")
}

func TestFunnelConnectionsOfOneRuleAreBounded(t *testing.T) {
	c, _ := setupWithOptions(t, narrow.Options{MaxFunnelConns: 2}, funnelled)
	ctx := context.Background()
	var open []io.Closer
	for range 2 {
		conn, err := c.ConnectFunnel(ctx, "shop", "web", 443)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, conn)
	}
	_, err := c.ConnectFunnel(ctx, "shop", "web", 443)
	refusedWith(t, err, http.StatusTooManyRequests, "")
	for _, o := range open {
		o.Close()
	}
}

func TestStatusOfFunnelRulesIsCheckedAndCleaned(t *testing.T) {
	fe := &fakeEngine{state: "running"}
	c, rec := setupHooks(t, fe, funnelled)
	long := strings.Repeat("x", 1000)
	err := c.PutStatus(context.Background(), narrow.StatusReport{Machines: []narrow.MachineStatus{
		{Env: "shop", Machine: "web", ID: "i1", State: "up", Funnel: []narrow.FunnelStatus{{PublicPort: 443, Rev: 7, State: "error", Message: "a\x00b" + long}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f := rec.report[0].Machines[0].Funnel
	if len(f) != 1 || f[0].State != "error" || strings.ContainsRune(f[0].Message, 0) || len([]rune(f[0].Message)) > 300 {
		t.Fatalf("%+v", f)
	}
	for _, bad := range [][]narrow.FunnelStatus{
		{{PublicPort: 80, State: "up"}},
		{{PublicPort: 443, State: "up"}, {PublicPort: 443, State: "up"}},
		{{PublicPort: 443, State: "serving"}},
		{{PublicPort: 443, State: "up"}, {PublicPort: 8443, State: "up"}, {PublicPort: 10000, State: "up"}, {PublicPort: 443, State: "up"}},
	} {
		err := c.PutStatus(context.Background(), narrow.StatusReport{Machines: []narrow.MachineStatus{{Env: "shop", Machine: "web", ID: "i1", State: "up", Funnel: bad}}})
		refusedWith(t, err, http.StatusBadRequest, "funnel")
	}
}
