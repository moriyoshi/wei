package incusengine

import (
	"context"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

// A full read of Incus restores the forwards of every machine, and so looked at
// every machine as changed; each of those published the whole environment,
// which holds all its machines: 20 machines meant 400 machine views every 30
// seconds, each of which hashed the guest agent (17% of a processor with
// nothing going on). An environment is published once for a full read.
func TestAFullReadPublishesEachEnvironmentOnce(t *testing.T) {
	r := newRig(t, func(o *Options) { o.ResyncEvery = time.Hour })
	var specs []api.MachineSpec
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		specs = append(specs, machineSpec(n))
	}
	r.put("shop", specs...)
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	time.Sleep(300 * time.Millisecond) // what the Up still has to say

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := r.eng.WatchState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	drain := func() (envs int) {
		for {
			c, stop := context.WithTimeout(ctx, 300*time.Millisecond)
			ev, err := sub.Next(c)
			stop()
			if err != nil {
				return envs
			}
			if ev.Kind == api.StateKindEnvironment {
				envs++
			}
		}
	}
	drain() // the snapshot and anything left over
	if err := r.eng.resync(ctx); err != nil {
		t.Fatal(err)
	}
	if got := drain(); got > 1 {
		t.Errorf("a full read published %d views of the environment, want at most 1", got)
	}
}

// Reading a machine afresh (GetMachine) used to publish the environment every time, and the tailnet's event stream reads each
// member after every event it sends: every event caused the next, about forty a second, and the web page's rows were replaced
// faster than a click could land. A view that is what watchers were told last is not sent again.
func TestReadingAMachineAgainPublishesNothingWhenNothingChanged(t *testing.T) {
	r := newRig(t, func(o *Options) { o.ResyncEvery = time.Hour })
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := r.eng.WatchState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	count := func() (envs int) {
		for {
			c, stop := context.WithTimeout(ctx, 200*time.Millisecond)
			ev, err := sub.Next(c)
			stop()
			if err != nil {
				return envs
			}
			if ev.Kind == api.StateKindEnvironment {
				envs++
			}
		}
	}
	count()
	for range 30 {
		if _, err := r.eng.GetMachine(ctx, "shop", "web"); err != nil {
			t.Fatal(err)
		}
	}
	if got := count(); got > 1 {
		t.Errorf("30 reads of an unchanged machine published %d environment events, want at most 1", got)
	}
}
