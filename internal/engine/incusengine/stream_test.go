package incusengine

import (
	"context"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
)

// lists counts the full reads of Incus (every one is first a light read, which
// CallCount's prefix would count again).
func lists(r *rig) int {
	return r.inc.CallCount("ListInstances") - r.inc.CallCount("ListInstancesLight") - r.inc.CallCount("ListInstancesFullExcept")
}

func TestALostEventStreamIsReopenedOnceNotReadAroundInACircle(t *testing.T) {
	r := newRig(t, func(o *Options) {
		o.ResyncEvery = time.Hour // so that only events and the reconnect tell the engine anything
		o.RetryInterval = 100 * time.Millisecond
		o.MinResyncGap = 50 * time.Millisecond
	})
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "web").Instance
	opened, before := r.inc.StreamsOpened(), lists(r)

	r.inc.DropStreams()
	until(t, "the stream to be opened again", func() bool { return r.inc.StreamsOpened() > opened && r.inc.OpenStreams() == 1 })
	time.Sleep(800 * time.Millisecond)
	if n := lists(r) - before; n > 3 {
		t.Fatalf("%d full reads of Incus after one lost stream; one is the reconnect", n)
	}
	if n := r.inc.StreamsOpened() - opened; n != 1 {
		t.Errorf("the stream was opened %d times", n)
	}

	// A change now arrives as an event: no full read is needed to see it.
	reads := lists(r)
	r.inc.Kill(inst)
	until(t, "the change to be seen", func() bool { return r.machine("shop", "web").State == api.StatePoweroff })
	if n := lists(r) - reads; n != 0 {
		t.Errorf("the change was seen through %d full reads, not through an event", n)
	}
}

func TestAStreamThatFailsAgainAtOnceDoesNotMakeFullReadsSpin(t *testing.T) {
	r := newRig(t, func(o *Options) {
		o.ResyncEvery = time.Hour
		o.RetryInterval = time.Millisecond // a mistake in the interval must not be what saves us
		o.MinResyncGap = 100 * time.Millisecond
	})
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	before := lists(r)
	r.inc.FailNextStreams(1 << 20)
	r.inc.DropStreams()
	time.Sleep(time.Second)
	if n := lists(r) - before; n > 14 {
		t.Fatalf("%d full reads in a second with a stream that never stays open (limit 10 a second)", n)
	}
	// And when the stream is good again, the engine settles.
	r.inc.FailNextStreams(0)
	until(t, "a stream to stay open", func() bool { return r.inc.OpenStreams() == 1 })
}

func TestTheQuietEngineReadsIncusOnlyOnItsTimer(t *testing.T) {
	r := newRig(t, func(o *Options) { o.ResyncEvery = 200 * time.Millisecond })
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	before := lists(r)
	time.Sleep(time.Second)
	if n := lists(r) - before; n > 7 {
		t.Errorf("%d full reads in a second with nothing happening and a timer of 200 ms", n)
	}
	if r.inc.StreamsOpened() != 1 {
		t.Errorf("the stream was opened %d times with nothing wrong", r.inc.StreamsOpened())
	}
}

var _ = iapi.Running
