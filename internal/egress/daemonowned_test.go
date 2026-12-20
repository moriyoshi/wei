package egress_test

import (
	"context"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
)

// A person's environment may be called "catalog-build" and may have a machine named like an entry of the catalog. The machines that
// build the boxes of the catalog live in a daemon-owned environment, a name no person can give: the two share no machine, no rule
// and no change log line, and the end of a build, or the daemon's forgetting of a build that is gone, touches nothing of the person's.
func TestAPersonsEnvironmentCalledCatalogBuildIsNotTheBuildMachines(t *testing.T) {
	const person = "catalog-build"
	const owned = provapi.DaemonOwnedPrefix + "catalog-build"
	if provapi.ValidName(owned) {
		t.Fatalf("%q is a name a person can give", owned)
	}
	dir := t.TempDir()
	cl, err := changelog.Open(changelog.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	host := egresstest.NewHost(t)
	host.Add(person, "base") // the person's machine, named as the catalog's entry is
	host.Add(owned, "base")  // the build machine
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: host, Dir: dir, Changes: cl, Now: clock, ReconcileEvery: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	svc.Start(context.Background())
	t.Cleanup(svc.Close)

	waitOK := func(env string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if m, ok := svc.MachineEgress(env, "base"); ok && m.State == "ok" {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("the proxy of %s/base did not attach", env)
	}
	waitOK(person)
	waitOK(owned)

	// What each was given.
	if _, err := svc.AddRule(person, provapi.EgressRuleRequest{Host: "mine.example.org", Ports: []int{443}}, "test"); err != nil {
		t.Fatal(err)
	}
	if probs := svc.SyncDaemon(owned, "base", []provapi.EgressRuleSpec{{Host: "deb.debian.org", Ports: []int{443}}}); len(probs) > 0 {
		t.Fatal(probs)
	}
	hosts := func(env string) []string {
		var out []string
		for _, r := range svc.Rules(env) {
			out = append(out, r.Host)
		}
		return out
	}
	if got := hosts(person); len(got) != 1 || got[0] != "mine.example.org" {
		t.Fatalf("the person's rules: %v", got)
	}
	if got := hosts(owned); len(got) != 1 || got[0] != "deb.debian.org" {
		t.Fatalf("the build's rules: %v", got)
	}
	if e := svc.Environment(person); len(e.Machines) != 1 || len(e.Rules) != 1 {
		t.Errorf("the person's environment shows the build: %+v", e)
	}

	// The end of a build: the rules of the build go, the person's stay.
	svc.ForgetQuietly(owned)
	if got := hosts(person); len(got) != 1 || got[0] != "mine.example.org" {
		t.Errorf("the end of a build took the person's rules: %v", got)
	}
	if got := hosts(owned); len(got) != 0 {
		t.Errorf("the build's rules are left: %v", got)
	}
	if _, ok := svc.MachineEgress(person, "base"); !ok {
		t.Error("the person's machine is gone from the service")
	}

	// The build machine is gone (the build ended); a minute later the service forgets the environment. A rule that crash left
	// behind goes without a line in the change log, and the person's machine, rules and log are as they were.
	svc.SyncDaemon(owned, "base", []provapi.EgressRuleSpec{{Host: "left.example.org", Ports: []int{443}}})
	host.Remove(owned, "base")
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for len(svc.Rules(owned)) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := hosts(owned); len(got) != 0 {
		t.Fatalf("the service kept the rules of a build that is gone: %v", got)
	}
	if got := hosts(person); len(got) != 1 || got[0] != "mine.example.org" {
		t.Errorf("the forgetting of the build took the person's rules: %v", got)
	}
	l, err := cl.List(changelog.Query{Environment: owned, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Entries) != 0 {
		t.Errorf("a build machine's environment has lines in the change log: %+v", l.Entries)
	}
	l, err = cl.List(changelog.Query{Environment: person, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Entries {
		if e.Action == "forget_environment" {
			t.Errorf("the person's environment was forgotten: %+v", e)
		}
	}
}
