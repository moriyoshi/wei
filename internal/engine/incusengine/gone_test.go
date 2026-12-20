package incusengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
)

// watchOpenWindows holds the window list's long poll open on the machine,
// with a desktop running, and returns what the call ends with.
func watchOpenWindows(t *testing.T, r *rig) (<-chan error, func()) {
	t.Helper()
	s, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	w, err := r.eng.WatchDesktopWindows(context.Background(), "shop", "web", agentapi.WindowsWatch{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.eng.WatchDesktopWindows(context.Background(), "shop", "web", agentapi.WindowsWatch{After: w.Revision, WaitMS: 10000})
		done <- err
	}()
	time.Sleep(100 * time.Millisecond) // the poll is open
	return done, func() { s.Close() }
}

func wantMachineGone(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		// What a real Incus gave was a plain error, and a 500 with an ERROR
		// line in the log: a halted machine is not a failure of the daemon.
		var ee *engine.Error
		if !errors.As(err, &ee) || ee.Kind != engine.KindConflict || ee.Code != api.CodeScreenUnavailable {
			t.Fatalf("the long poll that was cut by the machine's going away ended with %T %v, not 409 screen_unavailable", err, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the long poll was not cut")
	}
}

func TestAWindowListLongPollCutByAHaltIsTheMachineStopping(t *testing.T) {
	r := vmRig(t)
	done, closeScreen := watchOpenWindows(t, r)
	defer closeScreen()
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	wantMachineGone(t, done)
}

func TestAWindowListLongPollCutByADestroyIsTheMachineStopping(t *testing.T) {
	r := vmRig(t)
	done, closeScreen := watchOpenWindows(t, r)
	defer closeScreen()
	r.ok(r.eng.Destroy(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	wantMachineGone(t, done)
}

func TestAWindowListLongPollCutByTheGuestPoweringOffIsTheMachineStopping(t *testing.T) {
	r := vmRig(t)
	done, closeScreen := watchOpenWindows(t, r)
	defer closeScreen()
	// Nothing of this daemon's asking, and no event yet: the connection is
	// cut before anything says why.
	r.inc.StopQuietly(r.machine("shop", "web").Instance)
	wantMachineGone(t, done)
}

func TestALostAgentConnectionOnARunningMachineIsStillTheAgentsError(t *testing.T) {
	defer func(d time.Duration) { goneSettle = d }(goneSettle)
	goneSettle = 150 * time.Millisecond
	r := vmRig(t)
	ctx := context.Background()
	for name, lost := range map[string]error{
		"unreachable": fmt.Errorf("%w: Get x: EOF", host.ErrUnreachable),
		"closed pipe": io.ErrClosedPipe,
		"eof":         io.EOF,
	} {
		err := r.eng.desktopErr(ctx, "shop", "web", lost, "")
		var ee *engine.Error
		if errors.As(err, &ee) || !errors.Is(err, lost) {
			t.Errorf("%s on a machine that runs was turned into %T %v", name, err, err)
		}
	}
	// Errors that are not a lost connection are never taken for one, whatever
	// the machine is doing.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	boom := errors.New("the desktop failed to draw")
	var ee *engine.Error
	if err := r.eng.desktopErr(ctx, "shop", "web", boom, ""); errors.As(err, &ee) && ee.Kind == engine.KindConflict {
		t.Errorf("%v", err)
	}
}

func TestALostConnectionOfACancelledRequestIsTheCancellation(t *testing.T) {
	r := vmRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	err := r.eng.desktopErr(ctx, "shop", "web", fmt.Errorf("%w: EOF", host.ErrUnreachable), "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

func TestALostConnectionDuringAnAgentUpgradeIsToldAsThat(t *testing.T) {
	r := vmRig(t)
	inst := r.machine("shop", "web").Instance
	done := r.eng.up.ensuring(inst)
	defer done(false)
	err := r.eng.desktopErr(context.Background(), "shop", "web", fmt.Errorf("%w: EOF", host.ErrUnreachable), "")
	if ee := asEngineError(t, err); ee.Kind != engine.KindConflict || ee.Code != api.CodeScreenUnavailable {
		t.Fatalf("%+v", ee)
	}
}

func TestALostConnectionAfterAnAgentWasReplacedIsToldAsThat(t *testing.T) {
	r := vmRig(t)
	inst := r.machine("shop", "web").Instance
	lost := fmt.Errorf("%w: EOF", host.ErrUnreachable)
	r.eng.up.ensuring(inst)(true)
	if ee := asEngineError(t, r.eng.desktopErr(context.Background(), "shop", "web", lost, "")); ee.Code != api.CodeScreenUnavailable {
		t.Fatalf("%+v", ee)
	}
}

func TestATerminalEndedByTheMachineStoppingIsTheMachineStopping(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	err := r.eng.terminalEnd(ctx, "shop", "web", io.ErrUnexpectedEOF)
	if ee := asEngineError(t, err); ee.Code != api.CodeScreenUnavailable {
		t.Fatalf("%+v", ee)
	}
}

// Why a machine's screens and shells are going away is what this daemon asked
// for and what Incus said (engine.LeavingReporter), which a screen that sees
// its channel end, and the machine still read as running, asks for.
func TestTheEngineSaysWhyTheMachineIsLeaving(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	inst := r.machine("shop", "web").Instance
	if got := r.eng.Leaving("shop", "web"); got != engine.NotLeaving {
		t.Fatalf("a machine that runs undisturbed is leaving: %q", got)
	}

	done := r.eng.up.ensuring(inst)
	if got := r.eng.Leaving("shop", "web"); got != engine.AgentReplaced {
		t.Errorf("while the agent is ensured: %q", got)
	}
	done(false)
	time.Sleep(10 * time.Millisecond)

	// A guest that went down by itself and is expected back (a VM's first
	// boot restarts it): a restart, not a stop.
	r.inc.StopQuietly(inst)
	r.eng.refresh(ctx, inst)
	if got := r.eng.Leaving("shop", "web"); got != engine.Restarting {
		t.Errorf("a guest that went down with no stop asked for: %q", got)
	}

	// A stop that was asked for comes first, though the machine still reads as running.
	r.eng.noteStop(inst)
	if got := r.eng.Leaving("shop", "web"); got != engine.Stopping {
		t.Errorf("a stop was asked for: %q", got)
	}
	r.eng.noteStart(inst)
}
