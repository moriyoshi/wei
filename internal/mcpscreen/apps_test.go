package mcpscreen_test

import (
	"testing"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/mcpscreen"
)

func TestTheOrderOfUseCountsDialogsForTheirWindowAndSkipsWhatWasNeverUsed(t *testing.T) {
	ws := []agentapi.DesktopWindow{
		{ID: 1, LastUse: 5},
		{ID: 2, LastUse: 9},
		{ID: 3, ParentID: 1, LastUse: 12}, // a dialog of 1, used last: 1 counts as used then
		{ID: 4},                           // never used
	}
	got := mcpscreen.UseOrder(ws)
	if len(got) != 2 || got[1] != 1 || got[2] != 2 || got[3] != 0 || got[4] != 0 {
		t.Fatalf("%v", got)
	}
}

func TestThePreviousWindowIsTheLastUsedOneOtherThanTheCurrent(t *testing.T) {
	ws := func(focused uint32) []agentapi.DesktopWindow {
		out := []agentapi.DesktopWindow{{ID: 1, LastUse: 5}, {ID: 2, LastUse: 9}, {ID: 3, LastUse: 7}, {ID: 4, ParentID: 2, LastUse: 11}}
		for i := range out {
			out[i].Focused = out[i].ID == focused
		}
		return out
	}
	cases := []struct {
		name    string
		focused uint32
		want    uint32
	}{
		{"the dialog of the last used has the keyboard: its window is the current one", 4, 3},
		{"an older window has it: the last used is the previous", 1, 2},
		{"nothing has it: the last used", 0, 2},
	}
	for _, c := range cases {
		p := mcpscreen.PreviousWindow(ws(c.focused))
		if p == nil || p.ID != c.want {
			t.Errorf("%s: %+v, want %d", c.name, p, c.want)
		}
	}
	if p := mcpscreen.PreviousWindow([]agentapi.DesktopWindow{{ID: 1, LastUse: 1, Focused: true}}); p != nil {
		t.Errorf("a single window has no previous: %+v", p)
	}
	if p := mcpscreen.PreviousWindow(nil); p != nil {
		t.Errorf("%+v", p)
	}
}
