//go:build windows

package guest

import (
	"github.com/moriyoshi/wei/internal/agent/api"
)

// Cover says what the machine store covers. The agent changes nothing else on Windows: programs with a trust store of their own (Firefox, Java,
// Node.js, Python's certifi) are named in the report so that a person knows to expect their handshakes to fail. UNPROVEN on a real Windows.
func (winCAStore) Cover(cas, gone []coverCA) []api.EgressCACoverage {
	return []api.EgressCACoverage{
		{Target: "Programs that use the Windows certificate store (Edge, Chrome, .NET, WinHTTP, WinINet, curl.exe with schannel)", State: api.CoverageCovered,
			Detail: caNames(cas) + ": in the machine's Trusted Root Certification Authorities store"},
		{Target: "Firefox, Java, Node.js and Python (certifi)", State: api.CoverageNot,
			Detail: "they keep a store of their own and the agent does not change it on Windows: their connections to inspected sites fail their handshake"},
		{Target: "Programs that pin a certificate or carry their own bundle", State: api.CoverageNot,
			Detail: "they refuse the host's certificate and fail their handshake; the egress log of the environment names the connection"},
	}
}

// Uncover has nothing to take away: Remove takes the certificate out of the store.
func (winCAStore) Uncover([]coverCA) error { return nil }
