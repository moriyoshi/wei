//go:build !windows

package desktop

import (
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// A request that reaches a desktop whose compositor has stopped (it is going
// away) is told so, whatever it asks: an empty window list, an empty clipboard
// or a guard that found nothing would each be an answer about a desktop that is
// no more.
func TestARequestToADesktopThatHasEndedIsToldSo(t *testing.T) {
	td := newTestDesk(t, nil)
	td.d.cancel()
	for end := time.Now().Add(5 * time.Second); !td.d.comp.Ended() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	if !td.d.comp.Ended() {
		t.Fatal("the compositor did not stop")
	}
	text := "x"
	for _, r := range []CtlRequest{
		{Op: "windows"},
		{Op: "status"},
		{Op: "capture"},
		{Op: "clipboard", Clipboard: &api.ClipboardRequest{Action: api.ClipRead}},
		{Op: "clipboard", Clipboard: &api.ClipboardRequest{Action: api.ClipSet, Text: &text}},
		{Op: "clipboard", Clipboard: &api.ClipboardRequest{Action: api.ClipGuard, Bar: true, LeaseS: 60}},
	} {
		rep := td.d.handle(r)
		if rep.OK || rep.Error != "the desktop has ended" || rep.Windows != nil || rep.Clipboard != nil {
			t.Errorf("%s: %+v", r.Op, rep)
		}
	}
}
