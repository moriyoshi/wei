package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// An environment that a person called "catalog-build", with a machine named as an entry of the catalog is, keeps its egress rules
// (and its machine's view of them) across a build of that entry: the build's machine is in a daemon-owned environment that no
// person can name, and the service's forgetting of it is not the person's.
func TestAnEnvironmentCalledCatalogBuildKeepsItsEgressRulesAcrossABuild(t *testing.T) {
	o, _ := realOpts(t)
	d := start(t, o)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := client.NewUnix(o.SocketPath)
	until(t, "Incus to be seen", func() bool {
		s, err := c.Server(ctx)
		return err == nil && s.Host.IncusReady
	})
	m := api.NewMachineSpec("base", "images:debian/13/cloud")
	m.Egress = &api.EgressSpec{Isolation: api.IsolationAlone, Via: api.EgressProxy}
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{m}}
	if _, err := c.PutEnvironment(ctx, "catalog-build", spec); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "catalog-build", &api.ProvisioningRequest{Provision: api.ProvisionAuto, Parallel: true})
	if err != nil {
		t.Fatal(err)
	}
	if done, err := op.Wait(ctx); err != nil || done.Status != api.OpSucceeded {
		t.Fatalf("%+v %v", done, err)
	}
	if _, err := c.AddEgressRule(ctx, "catalog-build", api.EgressRuleRequest{Host: "mine.example.org", Ports: []int{443}}); err != nil {
		t.Fatal(err)
	}
	rules := func() []string {
		rs, err := c.EgressRules(ctx, "catalog-build")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rs {
			out = append(out, r.Host)
		}
		return out
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		d.Egress().Reconcile(ctx) // the service looks every 5 s; look now
		if v, err := c.MachineEgress(ctx, "catalog-build", "base"); err == nil && v.State == "ok" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the person's machine has no proxy")
		}
		time.Sleep(50 * time.Millisecond)
	}

	bop, err := c.CreateCatalogBox(ctx, api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "base"}})
	if err != nil {
		t.Fatal(err)
	}
	done, err := bop.Wait(ctx)
	if err != nil || done.Status != api.OpSucceeded {
		t.Fatalf("the build: %+v %v", done, err)
	}
	// The service forgets what it had of the build's environment; give it a few looks.
	d.Egress().Reconcile(ctx)
	if got := rules(); len(got) != 1 || got[0] != "mine.example.org" {
		t.Errorf("the person's rules after a build: %v", got)
	}
	v, err := c.MachineEgress(ctx, "catalog-build", "base")
	if err != nil || v.State != "ok" {
		t.Errorf("the person's machine after a build: %+v %v", v, err)
	}
	env, err := c.EnvironmentEgress(ctx, "catalog-build")
	if err != nil || len(env.Machines) != 1 || len(env.Rules) != 1 {
		t.Errorf("the person's environment shows %+v %v", env, err)
	}
	// A name that no person can give reaches nothing of the daemon's.
	if _, err := c.EnvironmentEgress(ctx, "daemon:catalog-build"); err == nil {
		t.Error("the daemon's environment is served")
	}
}
