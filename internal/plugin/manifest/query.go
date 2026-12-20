package manifest

import (
	"fmt"
	"slices"

	"github.com/moriyoshi/wei/api"
)

// The `otlp-query` capability (.agents/docs/design/observability-plugins.md, "O2 plan"): the plugin keeps what it takes as a log store and answers the daemon's
// reads for the Logs and Telemetry tabs, the command line and the AI tools. It is first-party only: the contract is the one store protocol
// (internal/logstore/remote) and a second plugin may ask for another when it exists. The daemon is the only caller of its endpoints.

// The paths of a store plugin's endpoints.
const (
	QueryPathStore  = "/v1/store"
	QueryPathForget = "/v1/forget"
)

// OTLPQuery names the endpoints of a store: Store carries one request of the protocol in a `POST`, Forget (optional) deletes a machine's records.
type OTLPQuery struct {
	Store  string `json:"store"`
	Forget string `json:"forget,omitempty"`
}

// IsQuery says whether the manifest is a store.
func (m Manifest) IsQuery() bool { return m.OTLPQuery != nil && m.OTLPQuery.Store != "" }

func cloneQuery(q *OTLPQuery) *OTLPQuery {
	if q == nil {
		return nil
	}
	c := *q
	return &c
}

// View is the API's form.
func (q *OTLPQuery) View() *api.PluginOTLPQuery {
	if q == nil {
		return nil
	}
	return &api.PluginOTLPQuery{Store: q.Store, Forget: q.Forget}
}

func (m Manifest) checkOTLPQuery() error {
	q := m.OTLPQuery
	if q == nil {
		if m.ReadsWhileStopped {
			return fmt.Errorf("reads_while_stopped: only a plugin that keeps what it takes (otlp_query) has it")
		}
		return nil
	}
	if m.Image.Kind == api.PluginImagePackage {
		return fmt.Errorf("otlp_query: only a plugin of the daemon's own may keep the logs and telemetry that the Logs and Telemetry tabs show")
	}
	n := m.Normalize()
	for _, c := range []struct{ field, name, path string }{{"store", q.Store, QueryPathStore}, {"forget", q.Forget, QueryPathForget}} {
		if c.name == "" {
			if c.field == "store" {
				return fmt.Errorf("otlp_query/store: names no endpoint")
			}
			continue
		}
		at := "otlp_query/" + c.field
		e, ok := n.EndpointNamed(c.name)
		if !ok {
			return fmt.Errorf("%s: %q is not an endpoint of the manifest", at, c.name)
		}
		switch {
		case e.Kind != api.PluginEndpointHTTP:
			return fmt.Errorf("%s: the endpoint %q is not an http endpoint", at, c.name)
		case !slices.Equal(e.Methods, []string{"POST"}):
			return fmt.Errorf("%s: the endpoint %q answers %v, and a store's endpoint is a POST and nothing else", at, c.name, e.Methods)
		case e.Path != c.path:
			return fmt.Errorf("%s: the endpoint %q is at %q, and the %s endpoint is at %s", at, c.name, e.Path, c.field, c.path)
		case !slices.Equal(e.Callers, []string{api.PluginCallerDaemon}):
			return fmt.Errorf("%s: the endpoint %q is for %v; a store's endpoint is for the daemon alone", at, c.name, e.Callers)
		case e.MCP != nil:
			return fmt.Errorf("%s: the endpoint %q is an MCP tool", at, c.name)
		}
	}
	if q.Store == q.Forget {
		return fmt.Errorf("otlp_query: store and forget are one endpoint")
	}
	return nil
}

// IsQueryEndpoint says whether the named endpoint is one of the store's.
func (m Manifest) IsQueryEndpoint(name string) bool {
	return m.OTLPQuery != nil && name != "" && (name == m.OTLPQuery.Store || name == m.OTLPQuery.Forget)
}
