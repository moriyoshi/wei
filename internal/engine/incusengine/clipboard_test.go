package incusengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
)

func clipText(t *testing.T, r *rig, machine string) string {
	t.Helper()
	rep, err := r.eng.DesktopClipboard(context.Background(), "shop", machine, agentapi.ClipboardRequest{Action: agentapi.ClipRead})
	if err != nil {
		t.Fatal(err)
	}
	return rep.Text
}

func setClip(t *testing.T, r *rig, machine, text string) {
	t.Helper()
	if _, err := r.eng.DesktopClipboard(context.Background(), "shop", machine, agentapi.ClipboardRequest{Action: agentapi.ClipSet, Text: &text}); err != nil {
		t.Fatal(err)
	}
}

// On a Linux desktop the guard removes a person's text, and only that: it
// is asked for with or without a person's offer being known, and what a
// program of the guest copied stays.
func TestTheGuardOfALinuxDesktopRemovesAPersonsTextOnly(t *testing.T) {
	r := vmRig(t)
	if _, err := openDesktop(r, api.ScreenRequest{Width: 800, Height: 600}); err != nil {
		t.Fatal(err)
	}
	disp := r.world.DesktopDisplay(r.machine("shop", "web").Instance)
	disp.PersonOffers("a password from a person's computer")
	ctx := context.Background()
	supported, cleared, err := r.eng.GuardDesktopClipboard(ctx, "shop", "web", true, time.Minute, false)
	if err != nil || !supported || !cleared {
		t.Fatalf("%v %v %v", supported, cleared, err)
	}
	if got := clipText(t, r, "web"); got != "" {
		t.Fatalf("a person's text is still there: %q", got)
	}
	// while barred, a person's offer does not get on; when lifted, it does
	disp.PersonOffers("offered during the bar")
	if got := clipText(t, r, "web"); got != "" {
		t.Fatalf("a person's text got on during the bar: %q", got)
	}
	if _, _, err := r.eng.GuardDesktopClipboard(ctx, "shop", "web", false, 0, false); err != nil {
		t.Fatal(err)
	}
	disp.PersonOffers("offered after the bar")
	if got := clipText(t, r, "web"); got != "offered after the bar" {
		t.Fatalf("%q", got)
	}
}

// The agent that has no clipboard is not an error for the guard: it says it
// cannot, and the tool is refused for it with the reason.
func TestAnAgentWithoutAClipboardIsUnsupportedNotAnError(t *testing.T) {
	r := vmRig(t)
	if _, err := openDesktop(r, api.ScreenRequest{Width: 800, Height: 600}); err != nil {
		t.Fatal(err)
	}
	r.world.OldClipboard(true)
	supported, cleared, err := r.eng.GuardDesktopClipboard(context.Background(), "shop", "web", true, time.Minute, true)
	if err != nil || supported || cleared {
		t.Fatalf("%v %v %v", supported, cleared, err)
	}
	_, err = r.eng.DesktopClipboard(context.Background(), "shop", "web", agentapi.ClipboardRequest{Action: agentapi.ClipRead})
	if !errors.Is(err, engine.ErrClipboardUnsupported) {
		t.Fatalf("%v", err)
	}
}

// A Windows machine's agent clears whatever text there is, since it cannot
// tell where it came from. So the daemon asks for it only when a person's
// viewer may have offered text (the daemon knows that from the viewer's
// messages), and the machine's own clipboard is otherwise left alone.
func TestTheGuardOfAWindowsMachineClearsAnythingAndIsAskedOnlyWhenAPersonMayHaveOffered(t *testing.T) {
	r, _ := windowsConsoleRig(t)
	ctx := context.Background()
	setClip(t, r, "win", "the machine's own text")
	// no person offered since the last clearing: nothing is asked of the agent
	supported, cleared, err := r.eng.GuardDesktopClipboard(ctx, "shop", "win", true, time.Minute, false)
	if err != nil || !supported || cleared {
		t.Fatalf("%v %v %v", supported, cleared, err)
	}
	if got := clipText(t, r, "win"); got != "the machine's own text" {
		t.Fatalf("the machine's own clipboard was touched: %q", got)
	}
	// renewing and lifting are not asked either
	for _, bar := range []bool{true, false} {
		if _, cleared, err := r.eng.GuardDesktopClipboard(ctx, "shop", "win", bar, time.Minute, false); err != nil || cleared {
			t.Fatalf("bar=%v: %v %v", bar, cleared, err)
		}
	}
	if got := clipText(t, r, "win"); got != "the machine's own text" {
		t.Fatalf("%q", got)
	}
	// a person may have offered: the agent clears, anything that is there
	supported, cleared, err = r.eng.GuardDesktopClipboard(ctx, "shop", "win", true, time.Minute, true)
	if err != nil || !supported || !cleared {
		t.Fatalf("%v %v %v", supported, cleared, err)
	}
	if got := clipText(t, r, "win"); got != "" {
		t.Fatalf("%q", got)
	}
	// an agent that cannot do the clipboard is unsupported, not an error
	r.world.OldWindowsClipboard(true)
	supported, _, err = r.eng.GuardDesktopClipboard(ctx, "shop", "win", true, time.Minute, true)
	if err != nil || supported {
		t.Fatalf("%v %v", supported, err)
	}
}
