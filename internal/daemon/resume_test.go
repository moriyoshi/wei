package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// Incus starts after this daemon, sometimes minutes later. An operation that
// was running when the last daemon stopped must wait for it, still running and
// still holding its machine, rather than fail because it can't be reached yet:
// its provisioner may well still be running in the guest.
func TestResumedOperationWaitsForIncus(t *testing.T) {
	o, inc, world := realOptsWorld(t)
	ctx := context.Background()
	c := client.NewUnix(o.SocketPath)

	d1, err := Start(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	until(t, "Incus to be seen", func() bool {
		s, err := c.Server(ctx)
		return err == nil && s.Host.IncusReady
	})
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.Owner{UID: 1000, GID: 1000},
		Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}}
	p := api.NewShellProvisioner("long", "echo started\nwait g")
	spec.Machines[0].Provisioners = []api.ProvisionerSpec{{Shell: &p}}
	if _, err := c.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "shop", &api.ProvisioningRequest{Provision: api.ProvisionAuto})
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the provisioner to start", func() bool { return len(world.AllStarts()) == 1 })

	// The daemon stops with the operation unfinished, then comes back while
	// Incus is still down.
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	_ = d1.Shutdown(short)
	cancel()
	inc.SetDown("Incus is starting")
	d2, err := Start(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = d2.Shutdown(sctx)
	})

	// Start returned without waiting for Incus. The operation keeps running
	// for as long as Incus is away.
	for i := 0; i < 15; i++ {
		got, err := c.GetOperation(ctx, op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != api.OpRunning {
			t.Fatalf("the operation is %s while Incus is down: %s", got.Status, got.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Its machine stays locked, so nothing else can touch it meanwhile.
	if _, err := c.Halt(ctx, "shop", &api.StoppingRequest{}); err == nil {
		t.Error("the machine of a resumed operation was free to use while it waited")
	}

	inc.SetDown("")
	world.Open("g")
	done, err := op.Wait(ctx)
	if err != nil || done.Status != api.OpSucceeded {
		t.Fatalf("after Incus came back: %+v %v", done, err)
	}
	total := 0
	for _, n := range world.AllStarts() {
		total += n
	}
	if total != 1 {
		t.Errorf("the provisioner was started %d times: %v", total, world.AllStarts())
	}
}

// Stopping the daemon (a package upgrade, systemctl restart) in the middle of
// a long provisioner must not hold the stop up for the operation: it is left
// running on disk and the next daemon finishes it.
func TestStoppingDuringAProvisionerIsPrompt(t *testing.T) {
	o, inc, world := realOptsWorld(t)
	ctx := context.Background()
	c := client.NewUnix(o.SocketPath)
	d1, err := Start(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	until(t, "Incus to be seen", func() bool {
		s, err := c.Server(ctx)
		return err == nil && s.Host.IncusReady
	})
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.Owner{UID: 1000, GID: 1000},
		Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}}
	p := api.NewShellProvisioner("long", "echo started\nwait g")
	spec.Machines[0].Provisioners = []api.ProvisionerSpec{{Shell: &p}}
	if _, err := c.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "shop", &api.ProvisioningRequest{Provision: api.ProvisionAuto})
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the provisioner to start", func() bool { return len(world.AllStarts()) == 1 })

	sctx, cancel := context.WithTimeout(ctx, ShutdownTimeout)
	t0 := time.Now()
	err = d1.Shutdown(sctx)
	cancel()
	if d := time.Since(t0); err != nil || d > 3*time.Second {
		t.Fatalf("the daemon took %s to stop: %v", d, err)
	}

	d2, err := Start(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = d2.Shutdown(sctx)
	})
	_ = inc
	world.Open("g")
	done, err := op.Wait(ctx)
	if err != nil || done.Status != api.OpSucceeded {
		t.Fatalf("after the restart: %+v %v", done, err)
	}
}
