package guest

import "github.com/moriyoshi/wei/internal/agent/api"

// noProxyList is what the machine's programs must not send to the proxy: itself, and what the host listed.
func noProxyList(p api.EgressProxy) []string {
	out := []string{"localhost", "127.0.0.0/8", "::1"}
	for _, e := range p.NoProxy {
		dup := false
		for _, o := range out {
			dup = dup || o == e
		}
		if !dup {
			out = append(out, e)
		}
	}
	return out
}
