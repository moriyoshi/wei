package tailnet

import (
	"context"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func memberOfList(s *Service, env, machine string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := find(s.list, env, machine); i >= 0 {
		return s.list[i], true
	}
	return Entry{}, false
}

func TestEnableAllReportsEachMachineAndKeepsTheDefault(t *testing.T) {
	f := newFake()
	f.state["shop/cache"] = api.StatePoweroff
	f.id["shop/cache"] = "u2"
	s, c, dir := open(t, f)
	ctx := context.Background()
	no := false
	res, err := s.EnableAll(ctx, "shop", api.TailnetMembersRequest{Settings: api.TailnetRequest{IncomingOnly: true, DNS: &no, SSH: true}, IncludeFuture: true})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]api.TailnetMemberResult{}
	for _, r := range res.Results {
		by[string(r.Machine)] = r
	}
	if len(res.Results) != 3 || !by["web"].OK || !by["cache"].OK || by["cache"].Member.State != api.TailnetHalted {
		t.Fatalf("running and stopped machines are members: %+v", res.Results)
	}
	if db := by["db"]; db.OK || db.Error == nil || db.Error.Code != api.CodeMachineNotCreated {
		t.Fatalf("a machine not made yet is a failure with its code: %+v", db)
	}
	e, _ := memberOfList(s, "shop", "cache")
	if !e.IncomingOnly || e.DNS || !e.SSH {
		t.Fatalf("the settings did not reach the machine: %+v", e)
	}
	if res.Default == nil || !res.Default.Settings.SSH {
		t.Fatalf("the default: %+v", res.Default)
	}
	if o := s.Overview(ctx); len(o.EnvironmentDefaults) != 1 || o.EnvironmentDefaults[0].Environment != "shop" {
		t.Fatalf("overview: %+v", o.EnvironmentDefaults)
	}
	// It is kept across a restart.
	s2, _, _ := reopen(t, f, dir, "", c)
	if o := s2.Overview(ctx); len(o.EnvironmentDefaults) != 1 {
		t.Fatalf("after reopening: %+v", o.EnvironmentDefaults)
	}
}

func TestDefaultJoinsLaterAndRecreatedMachinesButNotOnesTakenOff(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	ctx := context.Background()
	if _, err := s.EnableAll(ctx, "shop", api.TailnetMembersRequest{Settings: api.TailnetRequest{SSH: true}, IncludeFuture: true}); err != nil {
		t.Fatal(err)
	}
	// db is made later: it joins with the default's settings.
	f.state["shop/db"], f.id["shop/db"] = api.StateRunning, "d1"
	s.Reconcile(ctx)
	if e, ok := memberOfList(s, "shop", "db"); !ok || !e.SSH || e.Instance != "d1" {
		t.Fatalf("a machine made later did not join: %+v %v", e, ok)
	}
	// A person takes it off: it stays off.
	if err := s.Disable(ctx, "shop", "db"); err != nil {
		t.Fatal(err)
	}
	s.Reconcile(ctx)
	if _, ok := memberOfList(s, "shop", "db"); ok {
		t.Fatal("put back after a person took it off")
	}
	// Made again (another instance): it joins again.
	f.id["shop/db"] = "d2"
	s.Reconcile(ctx)
	if e, ok := memberOfList(s, "shop", "db"); !ok || e.Instance != "d2" {
		t.Fatalf("a machine made again did not join: %+v %v", e, ok)
	}
	// A machine of another environment is not touched.
	f.state["blog/x"], f.id["blog/x"] = api.StateRunning, "x1"
	s.Reconcile(ctx)
	if _, ok := memberOfList(s, "blog", "x"); ok {
		t.Fatal("another environment joined")
	}
	// Ending the default: later machines stay out.
	if err := s.ClearDefault(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	f.state["shop/new"], f.id["shop/new"] = api.StateRunning, "n1"
	s.Reconcile(ctx)
	if _, ok := memberOfList(s, "shop", "new"); ok {
		t.Fatal("joined without a default")
	}
}

func TestEnableAllWithoutFutureEndsTheDefaultAndDisableAllTakesEveryoneOff(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	ctx := context.Background()
	s.EnableAll(ctx, "shop", api.TailnetMembersRequest{IncludeFuture: true})
	res, err := s.EnableAll(ctx, "shop", api.TailnetMembersRequest{})
	if err != nil || res.Default != nil || len(s.Overview(ctx).EnvironmentDefaults) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	s.EnableAll(ctx, "shop", api.TailnetMembersRequest{IncludeFuture: true})
	off, err := s.DisableAll(ctx, "shop")
	if err != nil || len(off.Results) != 1 || !off.Results[0].OK {
		t.Fatalf("%v %+v", err, off)
	}
	if o := s.Overview(ctx); len(o.Machines) != 0 || len(o.EnvironmentDefaults) != 0 {
		t.Fatalf("not everything went: %+v", o)
	}
	if _, err := s.EnableAll(ctx, "nope", api.TailnetMembersRequest{}); err == nil {
		t.Fatal("an environment that does not exist")
	}
}
