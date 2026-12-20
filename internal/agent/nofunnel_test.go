package agent_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Funnel is a person's act, on the host (docs/tailscale.md): the guest agent and what runs in the guest can neither open a public port nor ask
// for one. The program of the guest has no word for it: nothing in the agent's sources names Funnel, so a route, a command or a field for it
// can't be added without this test saying so.
func TestTheGuestAgentHasNoWayToOpenFunnel(t *testing.T) {
	for _, root := range []string{".", "../../cmd/wei-agent"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(strings.ToLower(string(b)), "funnel") {
				t.Errorf("%s names Funnel: nothing in the guest may open or ask for a public port", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
