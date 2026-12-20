package catalog

import (
	"strings"
	"testing"
)

// The tools that a machine's own AI agent may be granted never include Funnel or the tailnet: a machine can't make its own service public.
func TestNoToolOfAMachinesAgentTouchesFunnelOrTheTailnet(t *testing.T) {
	for _, tool := range Tools() {
		text := strings.ToLower(tool.Name + " " + tool.Group)
		for _, bad := range []string{"funnel", "tailnet", "tailscale"} {
			if strings.Contains(text, bad) {
				t.Errorf("tool %s mentions %q", tool.Name, bad)
			}
		}
	}
	for _, g := range Groups() {
		if strings.Contains(strings.ToLower(g.Name), "funnel") || strings.Contains(strings.ToLower(g.Name), "tailnet") {
			t.Errorf("group %s", g.Name)
		}
	}
}
