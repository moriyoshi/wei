package egress

import (
	"strings"
	"testing"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
)

// A machine whose agent could not make its link for systemd-resolved 255 to 257 (a weidns0 that is not the agent's, no dummy module, no permission)
// is on the hosts fallback, and the person is told why in the machine's own reason, as the agent's status gives it.
func TestTheFallbackReasonNamesTheLinkThatCouldNotBeMade(t *testing.T) {
	st := &api.ResolverStatus{State: api.ResolverStateFallback, Pointed: api.ResolverPointedHosts, Coverage: []api.EgressCACoverage{
		{Target: "The system resolver (programs that use getaddrinfo)", State: api.CoverageNot,
			Detail: "the machine's resolution does not reach the agent: the agent's link weidns0 could not be made: an interface named weidns0 exists that the agent did not make (it is a dummy interface with no alias), so it is left alone"},
		{Target: "systemd-resolved", State: api.CoverageNot, Detail: "systemd 257 has no DNS delegates (258 and later have) and the agent's link weidns0 could not be made (...)"},
		{Target: "/etc/hosts (fallback)", State: api.CoverageCovered, Detail: "the names of the machines are lines of the file"},
	}}
	state, reason := resolverStateOf(st)
	if state != provapi.ResolverFallback || !strings.Contains(reason, "weidns0") || !strings.Contains(reason, "did not make") || !strings.Contains(reason, "/etc/hosts") {
		t.Fatalf("%q %q", state, reason)
	}
}
