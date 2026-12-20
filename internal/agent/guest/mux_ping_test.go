package guest

import (
	"testing"

	"github.com/moriyoshi/wei/internal/agent/mux"
)

func TestGuestPingIsLongerThanTheHostsOnLinuxOnly(t *testing.T) {
	if got := guestPing("linux"); got != mux.PingGuest || got <= mux.PingHost {
		t.Errorf("linux: %v", got)
	}
	if got := guestPing("windows"); got != 0 {
		t.Errorf("windows: %v (0 is the default of 5 s, the same as the host's)", got)
	}
}
