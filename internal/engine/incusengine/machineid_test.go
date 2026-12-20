package incusengine

import (
	"context"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
)

// A machine made again under the same name has another identity, so a rule that
// enabled the first one does not enable it (internal/narrow).
func TestMachineIDChangesWhenTheMachineIsMadeAgain(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	first, err := r.eng.MachineID(ctx, "shop", "web")
	if err != nil || first == "" {
		t.Fatalf("%q %v", first, err)
	}
	if again, _ := r.eng.MachineID(ctx, "shop", "web"); again != first {
		t.Fatalf("the identity of one machine changed: %q then %q", first, again)
	}
	r.ok(r.eng.Destroy(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	second, err := r.eng.MachineID(ctx, "shop", "web")
	if err != nil || second == first {
		t.Fatalf("a machine made again has the old identity: %q %q %v", first, second, err)
	}
}

// While Incus has not been read (the daemon has just started, or Incus restarts) no instance is known; that is
// "can't tell yet" (503), not "there is no such machine": a program that takes devices away for a machine that
// is not there would log every device out on each restart of the daemon.
func TestMachineIDWhileIncusIsDownIsUnavailableNotMissing(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.inc.SetDown("Incus is restarting")
	until(t, "the engine to know that Incus is away", func() bool {
		srv, err := r.eng.Server(ctx)
		return err == nil && !srv.Host.IncusReady
	})
	_, err := r.eng.MachineID(ctx, "shop", "web")
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindUnavailable {
		t.Fatalf("MachineID while Incus is away: %v", err)
	}
}

// A machine that an operation holds can be absent from the engine's view for a moment (a snapshot restore on a real
// Incus: tailnet_lifecycle lost the device and its address to it, now and then). While the operation runs that is
// "can't tell yet"; once it is over, a machine that is not there is not there.
func TestMachineIDWhileAnOperationHoldsAMissingMachineIsUnavailable(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	release := make(chan struct{})
	started := make(chan struct{})
	if _, err := r.ops.Start(operation.Spec{Action: api.ActionSnapshotRestore, Environment: "shop", Machines: []string{"web"},
		Run: func(ctx context.Context, op *operation.Op) error { close(started); <-release; return nil }}); err != nil {
		t.Fatal(err)
	}
	<-started
	r.inc.Remove(machine.InstanceName("shop", "web"))
	until(t, "the engine to lose the instance", func() bool { return r.eng.instanceFor("shop", "web") == nil })
	_, err := r.eng.MachineID(ctx, "shop", "web")
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindUnavailable {
		t.Fatalf("MachineID while an operation holds the missing machine: %v", err)
	}
	close(release)
	until(t, "the operation to end", func() bool { return r.ops.Holder("shop", "web") == "" })
	_, err = r.eng.MachineID(ctx, "shop", "web")
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindNotFound {
		t.Fatalf("MachineID of a machine that is gone: %v", err)
	}
}
