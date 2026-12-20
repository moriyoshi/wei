package manifest

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// checkHealth is the manifest's check of its health endpoint: it exists, is an http GET for the daemon, and its answer is limited to what
// the daemon will parse.
func (m Manifest) checkHealth() error {
	if m.Health == "" {
		return errors.New("health: every plugin names the endpoint that answers its health")
	}
	e, ok := m.EndpointNamed(m.Health)
	if !ok {
		return fmt.Errorf("health: %q is not an endpoint of the manifest", m.Health)
	}
	n := m.Normalize()
	e, _ = n.EndpointNamed(m.Health)
	if e.Kind != api.PluginEndpointHTTP || !slices.Contains(e.Methods, "GET") {
		return fmt.Errorf("health: the endpoint %s is not an http endpoint that answers GET", m.Health)
	}
	if !slices.Contains(e.Callers, api.PluginCallerDaemon) {
		return fmt.Errorf("health: the endpoint %s is not for the daemon, which is the one that asks", m.Health)
	}
	if slices.Contains(e.Callers, api.PluginCallerMachine) || slices.Contains(e.Callers, api.PluginCallerMCP) {
		return fmt.Errorf("health: the endpoint %s is for machines or AI agents, and a plugin's health is for the daemon and people", m.Health)
	}
	if strings.HasSuffix(e.Path, "/") {
		return fmt.Errorf("health: the endpoint %s has a prefix for a path, and the daemon asks for one path", m.Health)
	}
	if e.MaxResponse > api.MaxHealthBodyBytes {
		return fmt.Errorf("health: the endpoint %s allows an answer of %d bytes, and a health report is at most %d", m.Health, e.MaxResponse, api.MaxHealthBodyBytes)
	}
	return nil
}
