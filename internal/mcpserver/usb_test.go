package mcpserver_test

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Attaching the host's USB devices to a machine is a person's act (docs/usb.md): the MCP server, for a token that may do anything it
// can, has no tool that lists, attaches or detaches one, and a call to such a name is refused as an unknown tool.
func TestNoMCPToolMentionsUSB(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.token("*"), "")
	ctx := context.Background()
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		hay := strings.ToLower(tool.Name + " " + tool.Description)
		if strings.Contains(hay, "usb") {
			t.Errorf("the tool %s has to do with USB: attaching a device is for a person (web UI or `wei usb`), not for an AI client", tool.Name)
		}
	}
	for _, name := range []string{"usb_attach", "usb_detach", "usb_list", "machine_usb_attach"} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{"machine": "m", "device": "1-3"}})
		if err == nil && (res == nil || !res.IsError) {
			t.Errorf("a call to %s was not refused", name)
		}
	}
}
