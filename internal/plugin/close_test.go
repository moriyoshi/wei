package plugin_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
)

// gateEngine holds every listing of the machines once it is armed, until the call's context ends (or release is closed), and counts how many
// calls came in and how many went out.
type gateEngine struct {
	engine.Plugger
	armed         atomic.Bool
	in, out       atomic.Int32
	release       chan struct{}
	entered       chan struct{}
	enteredSignal atomic.Bool
}

func (g *gateEngine) IntrospectMachines(ctx context.Context) ([]engine.IntrospectMachine, error) {
	if !g.armed.Load() {
		return g.Plugger.IntrospectMachines(ctx)
	}
	g.in.Add(1)
	defer g.out.Add(1)
	if g.enteredSignal.CompareAndSwap(false, true) {
		close(g.entered)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-g.release:
		return nil, context.Canceled
	}
}

// Close stops what a change of a person started in the background: the look at the plugins that Set asks for right after it. Left running
// past Close it would touch a service that is gone (and add to a WaitGroup that Close is waiting on).
func TestCloseEndsTheReconcileThatAChangeStarted(t *testing.T) {
	g := &gateEngine{release: make(chan struct{}), entered: make(chan struct{})}
	r := newRig(t, func(o *plugin.Options) {
		g.Plugger = o.Engine
		o.Engine = g
	})
	t.Cleanup(func() { close(g.release) }) // runs after the rig's own, so only a leaked call needs it
	g.armed.Store(true)
	r.enable()
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing looked at the machines")
	}
	done := make(chan struct{})
	go func() { r.svc.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return: a call it does not stop holds it")
	}
	if in, out := g.in.Load(), g.out.Load(); in != out {
		t.Errorf("after Close, %d of %d looks at the machines were still running", in-out, in)
	}
	// A change after Close starts nothing.
	before := g.in.Load()
	r.svc.SyncSpec(context.Background(), "shop", nil)
	time.Sleep(50 * time.Millisecond)
	if g.in.Load() != before {
		t.Error("a change after Close started a look at the machines")
	}
}

// relayEngine records the context a relay is attached under, and holds the attachment until that context ends.
type relayEngine struct {
	engine.Plugger
	attached chan context.Context
}

func (e *relayEngine) RelayAttach(ctx context.Context, _, _, _ string, _ agentapi.RelayConfig) (*mux.Session, error) {
	select {
	case e.attached <- ctx:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// A relay that a change of a person started (through the look at the machines that Set asks for right after it, not the loop's) lives as long
// as the service does, not as long as that look: found when every machine of the e2e scenarios had no relay and Gossip said "not on".
func TestARelayStartedByAChangeOutlivesTheLookThatStartedIt(t *testing.T) {
	e := &relayEngine{attached: make(chan context.Context, 4)}
	r := newRig(t, func(o *plugin.Options) {
		e.Plugger = o.Engine
		o.Engine = e
		o.ReconcileEvery = time.Hour // only the look that the change asks for
	})
	st := r.eng
	st.setMachines(running("web"))
	r.enable()
	var ctx context.Context
	select {
	case ctx = <-e.attached:
	case <-time.After(5 * time.Second):
		t.Fatal("no relay was attached")
	}
	time.Sleep(200 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatalf("the relay's context ended with the look that started it: %v", ctx.Err())
	}
	r.svc.Close()
	if ctx.Err() == nil {
		t.Error("the relay's context did not end with the service")
	}
}
