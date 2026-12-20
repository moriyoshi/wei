package screensession

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/state"
)

// lagged is a running machine "shop/web" whose desktop a viewer is connected
// to, with the fake that runs it.
type lagged struct {
	fake *enginetest.Fake
	c    *fakeConn
	done func()
	wait func(op api.Operation, err error)
}

func newLagged(t *testing.T) *lagged {
	t.Helper()
	goroutines(t)
	st, err := state.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	ops, err := operation.Open(operation.Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	// An operation a test leaves running writes into the store's folder; it ends before the folder is removed (cleanups run last in, first out).
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = ops.Shutdown(ctx)
	})
	fake := enginetest.New(enginetest.Options{Operations: ops})
	ctx := context.Background()
	spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1000, GID: 1000},
		Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}}
	if _, err := fake.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}
	wait := func(op api.Operation, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2000; i++ {
			if o, err := ops.Get(op.ID); err == nil && o.Status != api.OpRunning {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the operation did not finish")
	}
	wait(fake.Up(ctx, "shop", api.ProvisioningRequest{Provision: "never"}))

	m := New(fast())
	wctx, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	go m.Watch(wctx, fake)

	scr, err := fake.OpenScreen(ctx, "shop", "web", api.ScreenRequest{Kind: api.ScreenDesktop})
	if err != nil {
		t.Fatal(err)
	}
	info, err := m.Open("", "shop", "web", scr)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Get(info.ID, "shop", "web")
	t.Cleanup(func() {
		s.end("the test is over")
		fake.SetSlowStop(0)
		fake.SetLeaving("shop", "web", engine.NotLeaving)
		wait(fake.Halt(ctx, "shop", api.StoppingRequest{})) // its desktop runs until the machine stops
	})
	c, done := serve(t, s)
	c.send(t, link(2))
	<-c.out
	return &lagged{fake: fake, c: c, done: done, wait: wait}
}

// stillOpen fails the test if the connection was closed within d.
func (c *fakeConn) stillOpen(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-c.closed:
		code, reason := c.status()
		t.Fatalf("closed too soon with %d %q", code, reason)
	case <-time.After(d):
	}
}

// When a container stops, the channel to its screen ends before the engine's
// state stream says why, and by more than the grace. The viewer must still
// hear "the machine stopped": the session asks the engine for the state when
// a channel ends without a reason. The fake is told to lag as the real engine
// does (SetStateLag); without the question the viewer got a plain close.
func TestAChannelThatEndsBeforeTheStateStreamStillGetsTheReason(t *testing.T) {
	l := newLagged(t)

	// The real watcher is seconds behind; the viewer must not wait for it.
	const lag = 4 * time.Second
	l.fake.SetStateLag(lag)
	start := time.Now()
	l.wait(l.fake.Halt(context.Background(), "shop", api.StoppingRequest{}))
	code, reason := l.c.waitClosed(t)
	l.done()
	if code != CloseGoingAway || reason != "the machine stopped" {
		t.Fatalf("closed with %d %q", code, reason)
	}
	if took := time.Since(start); took >= lag {
		t.Fatalf("the viewer waited for the state stream (%s)", took)
	}
}

// A guest that is slow to shut down: its screen is gone at once, and the
// machine still reads as running for longer than the grace. A stop was asked
// for, which the engine knows: the viewer is told that the machine stopped,
// when it did, and not "the session ended" after a second of silence (the
// release round's chain_session, on a guest that took its time). Without the
// engine's word the channel closed with no reason after the grace.
func TestAChannelOfAMachineThatIsSlowToStopWaitsForTheStop(t *testing.T) {
	l := newLagged(t)

	const slow = 3 * time.Second // three times endGrace
	l.fake.SetSlowStop(slow)
	start := time.Now()
	op, err := l.fake.Halt(context.Background(), "shop", api.StoppingRequest{})
	l.c.stillOpen(t, endGrace+500*time.Millisecond)
	code, reason := l.c.waitClosed(t)
	l.done()
	if code != CloseGoingAway || reason != "the machine stopped" {
		t.Fatalf("closed with %d %q", code, reason)
	}
	if took := time.Since(start); took < slow-100*time.Millisecond {
		t.Fatalf("the viewer was told before the machine stopped (%s)", took)
	}
	l.wait(op, err)
}

// What the viewer waits for is bounded: a stop that takes longer than the
// engine allows for it is said to be in progress.
func TestAStopThatTakesTooLongIsSaidToBeInProgress(t *testing.T) {
	old := engine.StopWait
	engine.StopWait = 1500 * time.Millisecond
	defer func() { engine.StopWait = old }()
	l := newLagged(t)
	l.fake.SetLeaving("shop", "web", engine.Stopping)
	l.fake.DropScreenConns("shop", "web")
	code, reason := l.c.waitClosed(t)
	l.done()
	if code != CloseGoingAway || reason != "the machine is stopping" {
		t.Fatalf("closed with %d %q", code, reason)
	}
}

// A machine that is restarting, or whose agent is being replaced, has its own
// words, at once.
func TestARestartAndAReplacedAgentHaveWordsOfTheirOwn(t *testing.T) {
	for _, tc := range []struct {
		l    engine.Leaving
		want string
	}{
		{engine.Restarting, "the machine is restarting"},
		{engine.AgentReplaced, "the guest agent was replaced"},
	} {
		t.Run(string(tc.l), func(t *testing.T) {
			l := newLagged(t)
			l.fake.SetLeaving("shop", "web", tc.l)
			start := time.Now()
			l.fake.DropScreenConns("shop", "web")
			code, reason := l.c.waitClosed(t)
			l.done()
			if code != CloseGoingAway || reason != tc.want {
				t.Fatalf("closed with %d %q", code, reason)
			}
			if took := time.Since(start); took >= endGrace {
				t.Fatalf("took %s", took)
			}
		})
	}
}

// A guest that powers itself off with no stop event is not known to be
// leaving: the channel closes after the grace as it always did, and the session
// stays for the state stream to end.
func TestAChannelOfAGuestThatPowersItselfOffClosesAfterTheGraceWithTheSessionAlive(t *testing.T) {
	l := newLagged(t)
	l.fake.DropScreenConns("shop", "web")
	start := time.Now()
	code, reason := l.c.waitClosed(t)
	l.done()
	if code != CloseNormal || reason != "" {
		t.Fatalf("closed with %d %q", code, reason)
	}
	if took := time.Since(start); took < endGrace-100*time.Millisecond {
		t.Fatalf("closed after %s, before the grace", took)
	}
}
