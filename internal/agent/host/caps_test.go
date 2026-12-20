package host

import (
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

// Every capability the agent reports survives the host's validation, with room for more: when the list outgrew the old limit of 16, the
// host dropped the last ones (shell, ssh-agent, relay) and stopped opening terminals over the session.
func TestTheAgentsCapabilitiesFitWhatTheHostKeeps(t *testing.T) {
	caps := guest.Capabilities()
	if len(caps) > maxCapabilities/2 {
		t.Fatalf("the agent reports %d capabilities; raise maxCapabilities (%d) before it is reached", len(caps), maxCapabilities)
	}
	got := validCapabilities(caps)
	for _, c := range caps {
		if !api.HasCapability(got, c) {
			t.Errorf("%s is dropped by the host", c)
		}
	}
}
