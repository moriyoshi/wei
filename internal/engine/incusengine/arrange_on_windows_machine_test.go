package incusengine

import (
	"context"
	"errors"
	"strings"
	"testing"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

func intp(v int) *int { return &v }

// openedWindow starts foot on the Windows machine's desktop and returns its window.
func openedWindow(t *testing.T, r *rig) uint32 {
	t.Helper()
	o, err := windowsOpen(r, agentapi.DesktopOpen{App: "foot", WaitMS: 100})
	if err != nil || o.Window == nil {
		t.Fatalf("%v %+v", err, o)
	}
	return o.Window.ID
}

// A Windows agent that says it can arrange is asked, and its answer is the
// window as it is.
func TestAWindowOnAWindowsMachineIsMovedByAnAgentThatCan(t *testing.T) {
	r, _ := windowsConsoleRig(t)
	id := openedWindow(t, r)
	w, err := r.eng.ArrangeDesktopWindow(context.Background(), "shop", "win", agentapi.WindowArrange{ID: id, X: intp(40), Y: intp(50)})
	if err != nil || w.X != 40 || w.Y != 50 {
		t.Fatalf("%v %+v", err, w)
	}
}

// An agent that does not say it can is not asked: what it would answer is a
// refusal in its own words.
func TestAWindowOnAWindowsMachineWithAnOldAgentIsRefusedByName(t *testing.T) {
	r, _ := windowsConsoleRig(t)
	id := openedWindow(t, r)
	r.world.OldWindowsArrange(true)
	_, err := r.eng.ArrangeDesktopWindow(context.Background(), "shop", "win", agentapi.WindowArrange{ID: id, X: intp(40)})
	if !errors.Is(err, engine.ErrArrangeUnsupported) {
		t.Fatalf("%v", err)
	}
}

// The window of an elevated program is refused with its own reason, and a
// locked screen is the secure desktop.
func TestAnElevatedWindowAndALockedScreenAreRefused(t *testing.T) {
	r, inst := windowsConsoleRig(t)
	id := openedWindow(t, r)
	r.world.ElevateWindows(inst, "foot")
	_, err := r.eng.ArrangeDesktopWindow(context.Background(), "shop", "win", agentapi.WindowArrange{ID: id, X: intp(40)})
	if !errors.Is(err, engine.ErrWindowElevated) {
		t.Fatalf("%v", err)
	}
	r.world.ElevateWindows(inst)
	r.world.SetConsoleSeat(inst, screentest.ConsoleSeat{Refuse: screentest.ConsoleLocked})
	_, err = r.eng.ArrangeDesktopWindow(context.Background(), "shop", "win", agentapi.WindowArrange{ID: id, X: intp(40)})
	var ee *engine.Error
	if !errors.As(err, &ee) || errors.Is(err, engine.ErrWindowElevated) || !strings.Contains(strings.ToLower(ee.Message), "lock") {
		t.Fatalf("a locked screen is the secure desktop, not an elevated window: %v", err)
	}
}
