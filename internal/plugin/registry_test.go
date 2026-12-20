package plugin

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func good() Manifest {
	return Manifest{
		Name: "demo", Title: "Demo", Description: "A demo.", Command: []string{"/usr/lib/wei-plugin/demo"}, Port: 9001,
		Volumes: []Volume{{Name: "data", Path: "/var/lib/demo", QuotaBytes: 64 << 20}},
		Endpoints: []Endpoint{
			{Name: "status", Kind: api.PluginEndpointHTTP, Callers: []string{"machine", "person"}, Methods: []string{"GET"}, Path: "/v1/status", Listener: Listener{Kind: ListenSocket}},
			{Name: "pipe", Kind: api.PluginEndpointStream, Callers: []string{"machine"}, Listener: Listener{Kind: ListenLoopback, Port: 5100}, PluginPort: 9002, IdleSeconds: 30},
			{Name: "health", Kind: api.PluginEndpointHTTP, Callers: []string{"daemon", "person"}, Methods: []string{"GET"}, Path: "/v1/health", Listener: Listener{Kind: ListenSocket},
				MaxResponse: api.MaxHealthBodyBytes},
		},
		Callbacks:   []string{CallbackMachinesList},
		Health:      "health",
		Permissions: []string{"volume:data", "callback:machines.list", "serves-machines:status", "serves-machines:pipe"},
	}
}

func TestTheRegistryRefusesWhatWouldClash(t *testing.T) {
	a, b := &Plugin{Manifest: good()}, &Plugin{Manifest: good()}
	if _, err := NewRegistry(a, b); err == nil {
		t.Error("the same plugin twice")
	}
	c := good()
	c.Name = "demo-pipe"
	c.Endpoints = []Endpoint{c.Endpoints[0], c.Endpoints[2]}
	c.Permissions = c.RequiredPermissions()
	if _, err := NewRegistry(&Plugin{Manifest: good()}, &Plugin{Manifest: c}); err == nil || !strings.Contains(err.Error(), "relay") {
		t.Errorf("two plugins whose relays have one name: %v", err)
	}
	bad := good()
	bad.Port = 1
	if _, err := NewRegistry(&Plugin{Manifest: bad}); err == nil {
		t.Error("an invalid manifest was registered")
	}
}
