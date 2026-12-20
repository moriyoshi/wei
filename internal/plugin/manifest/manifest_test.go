package manifest

import (
	"slices"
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

func TestAGoodManifestValidates(t *testing.T) {
	if err := good().Validate(); err != nil {
		t.Fatal(err)
	}
}

// Each wrong field is named in the error, and nothing is guessed.
func TestAManifestThatIsWrongNamesTheField(t *testing.T) {
	for _, c := range []struct {
		field string
		edit  func(*Manifest)
	}{
		{"name", func(m *Manifest) { m.Name = "Demo" }},
		{"name", func(m *Manifest) { m.Name = "mcp" }},
		{"name", func(m *Manifest) { m.Name = "callback" }},
		{"name", func(m *Manifest) { m.Name = "ssh" }},
		{"title", func(m *Manifest) { m.Title = "" }},
		{"description", func(m *Manifest) { m.Description = "" }},
		{"command", func(m *Manifest) { m.Command = []string{"demo"} }},
		{"command", func(m *Manifest) { m.Command = nil }},
		{"volumes/0/path", func(m *Manifest) { m.Volumes[0].Path = "/var/../x" }},
		{"volumes/0/path", func(m *Manifest) { m.Volumes[0].Path = "/etc/x" }},
		{"volumes/0/path", func(m *Manifest) { m.Volumes[0].Path = "rel" }},
		{"volumes/0/quota_bytes", func(m *Manifest) { m.Volumes[0].QuotaBytes = 1 }},
		{"volumes/0/name", func(m *Manifest) { m.Volumes[0].Name = "Data" }},
		{"endpoints/0/callers", func(m *Manifest) { m.Endpoints[0].Callers = nil }},
		{"endpoints/0/callers", func(m *Manifest) { m.Endpoints[0].Callers = []string{"guest"} }},
		{"endpoints/0/callers", func(m *Manifest) { m.Endpoints[0].Callers = []string{"person", "person"} }},
		{"endpoints/0/methods", func(m *Manifest) { m.Endpoints[0].Methods = nil }},
		{"endpoints/0/methods", func(m *Manifest) { m.Endpoints[0].Methods = []string{"TRACE"} }},
		{"endpoints/0/path", func(m *Manifest) { m.Endpoints[0].Path = "/v1/../x" }},
		{"endpoints/0/path", func(m *Manifest) { m.Endpoints[0].Path = "/v1/a?b" }},
		{"endpoints/0/path", func(m *Manifest) { m.Endpoints[0].Path = "" }},
		{"endpoints/0/max_request", func(m *Manifest) { m.Endpoints[0].MaxRequest = MaxMaxRequest + 1 }},
		{"endpoints/0/rate", func(m *Manifest) { m.Endpoints[0].Rate = -1 }},
		{"endpoints/0/concurrent", func(m *Manifest) { m.Endpoints[0].Concurrent = 1000 }},
		{"endpoints/0/listener/kind", func(m *Manifest) { m.Endpoints[0].Listener.Kind = "tcp" }},
		{"endpoints/0/name", func(m *Manifest) { m.Endpoints[0].Name = "a_b" }},
		{"endpoints/1/name", func(m *Manifest) { m.Endpoints[1].Name = "status" }},
		{"endpoints/1", func(m *Manifest) { m.Endpoints[1].Path = "/x" }},
		{"endpoints/1/plugin_port", func(m *Manifest) { m.Endpoints[1].PluginPort = 80 }},
		{"endpoints/1/listener/port", func(m *Manifest) { m.Endpoints[1].Listener.Port = 22 }},
		{"endpoints/1/port_setting", func(m *Manifest) { m.Endpoints[1].PortSetting = "port" }},                                // no such setting
		{"endpoints/0/zone_name", func(m *Manifest) { m.Endpoints[0].ZoneName = true }},                                        // a socket endpoint has no name in the machine
		{"endpoints/0/port_setting", func(m *Manifest) { m.Settings = []string{"port"}; m.Endpoints[0].PortSetting = "port" }}, // nor a port
		{"endpoints/1/idle_seconds", func(m *Manifest) { m.Endpoints[1].IdleSeconds = MaxIdleSeconds + 1 }},
		{"port", func(m *Manifest) { m.Port = 0 }},
		{"port", func(m *Manifest) { m.Port = 80 }},
		{"callbacks", func(m *Manifest) { m.Callbacks = []string{"volumes.put"} }},
		{"egress/0", func(m *Manifest) { m.Egress = []string{"github.com"} }},
		{"egress/0", func(m *Manifest) { m.Egress = []string{"10.0.0.1:443"} }},
		{"egress/0", func(m *Manifest) { m.Egress = []string{"*:443"} }},
		{"egress/0", func(m *Manifest) { m.Egress = []string{"GitHub.com:443"} }},
		{"egress/1", func(m *Manifest) { m.Egress = []string{"github.com:443", "github.com:443"} }},
		{"needs", func(m *Manifest) { m.Needs = []string{"everything"} }},
		{"memory_mib", func(m *Manifest) { m.MemoryMiB = 4 }},
		{"cpus", func(m *Manifest) { m.CPUs = 99 }},
		{"settings", func(m *Manifest) { m.Settings = []string{"A B"} }},
		{"health", func(m *Manifest) { m.Health = "" }},
		{"health", func(m *Manifest) { m.Health = "nothing" }},
		{"health", func(m *Manifest) { m.Health = "status" }}, // for machines, and not for the daemon
		{"health", func(m *Manifest) { m.Health = "pipe" }},   // a stream
		{"health", func(m *Manifest) { m.Endpoints[2].MaxResponse = api.MaxHealthBodyBytes + 1 }},
		{"health", func(m *Manifest) { m.Endpoints[2].Methods = []string{"POST"} }},
		{"health", func(m *Manifest) { m.Endpoints[2].Callers = []string{"person"} }},
		{"health", func(m *Manifest) {
			m.Endpoints[2].Callers = []string{"daemon", "machine"}
			m.Permissions = append(m.Permissions, "serves-machines:health")
		}},
		{"permissions", func(m *Manifest) { m.Permissions = m.Permissions[1:] }},                                    // the manifest uses volume:data and does not list it
		{"permissions/4", func(m *Manifest) { m.Permissions = append(m.Permissions, "feature:egress-inspection") }}, // nothing uses it
		{"permissions/4", func(m *Manifest) { m.Permissions = append(m.Permissions, "volume:data") }},
		{"permissions/0", func(m *Manifest) { m.Permissions[0] = "root:everything" }},
		{"permissions/0", func(m *Manifest) { m.Permissions[0] = "volume:da ta" }},
	} {
		m := good()
		c.edit(&m)
		err := m.Validate()
		if err == nil {
			t.Errorf("%s: a wrong manifest was accepted", c.field)
			continue
		}
		if !strings.HasPrefix(err.Error(), c.field) {
			t.Errorf("%s: the error does not name it: %v", c.field, err)
		}
	}
}

// A first-party plugin may ask for hosts and ports, and for the daemon's rules; the permission list says so in words a person reads.
func TestEgressOfAFirstPartyManifest(t *testing.T) {
	m := good()
	m.Egress = []string{"github.com:443", "**.example.org:443", "daemon"}
	m.Permissions = append(slices.Clone(m.Permissions), "egress:github.com:443", "egress:**.example.org:443", "egress:daemon")
	slices.Sort(m.Permissions)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, v := range m.PermissionViews() {
		all = append(all, v.Summary)
	}
	words := strings.Join(all, "\n")
	for _, want := range []string{"May ask to reach github.com:443", "the remotes of the environment's Gossip repository"} {
		if !strings.Contains(words, want) {
			t.Errorf("the permission words lack %q: %s", want, words)
		}
	}
	// The list that the manifest must carry changes with it.
	m.Permissions = m.Permissions[:len(m.Permissions)-1]
	if err := m.Validate(); err == nil {
		t.Error("a manifest that does not list a permission it uses was accepted")
	}
}

// The relays of a manifest: the sockets of the http endpoints are one relay named after the plugin; a stream and a loopback endpoint each have
// one named after the endpoint. The hash changes with anything a person confirmed.
func TestRelaysAndHash(t *testing.T) {
	m := good()
	rs := RelaysOf(m)
	if len(rs) != 2 || rs[0].Name != "demo" || rs[1].Name != "demo-pipe" || !rs[1].Stream || rs[1].Listener.Port != 5100 {
		t.Fatalf("%+v", rs)
	}
	h := m.Hash("img")
	if h != good().Hash("img") || h == m.Hash("img2") {
		t.Error("the hash is not a function of the manifest and the image")
	}
	m2 := good()
	m2.Endpoints[0].Callers = append(m2.Endpoints[0].Callers, "daemon")
	if m2.Hash("img") == h {
		t.Error("an endpoint that took another caller did not change the hash")
	}
	if v := m.View("img", ""); v.Hash != h || len(v.Endpoints) != 3 || v.Endpoints[1].Listener != "loopback:5100" || v.MemoryMiB != DefaultMemoryMiB {
		t.Errorf("%+v", v)
	}
}

// FuzzManifestValidate: whatever the fields hold, the validator does not panic, and a manifest it accepts has relays whose names are valid.
func FuzzManifestValidate(f *testing.F) {
	f.Add("demo", "/v1/x", "GET", "socket", 9001, 5100, "machine", "/usr/lib/x")
	f.Add("Demo", "/a/../b", "TRACE", "tcp", 0, 70000, "guest", "x")
	f.Add("a--b", "//", "", "loopback", -1, 1024, "", "/")
	f.Fuzz(func(t *testing.T, name, p, method, lk string, port, lport int, caller, cmd string) {
		m := Manifest{Name: name, Title: "t", Description: "d", Command: []string{cmd}, Port: port,
			Endpoints: []Endpoint{{Name: "e", Kind: api.PluginEndpointHTTP, Callers: []string{caller}, Methods: []string{method}, Path: p, Listener: Listener{Kind: lk, Port: lport}}}}
		if err := m.Validate(); err != nil {
			return
		}
		for _, r := range RelaysOf(m) {
			if len(r.Name) == 0 || len(r.Name) > 31 {
				t.Fatalf("accepted a manifest with the relay %q", r.Name)
			}
		}
		_ = m.Hash("x")
		_ = m.View("x", "")
	})
}

func TestMemorySettingIsCheckedAndGivesTheMemory(t *testing.T) {
	lo, hi := int64(128), int64(4096)
	base := func() Manifest {
		m := good()
		m.MemoryMiB = 256
		m.MemorySetting = "memory-mib"
		m.Settings = []string{"memory-mib"}
		m.SettingDefs = []api.PluginSetting{{Name: "memory-mib", Title: "Memory", Type: api.PluginSettingInt, Default: "256", Min: &lo, Max: &hi}}
		return m
	}
	m := base().Normalize()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for cfg, want := range map[string]int{"": 256, "512": 512, "4096": 4096, "x": 256, "8": 256, "99999": 256} {
		c := map[string]string{}
		if cfg != "" {
			c["memory-mib"] = cfg
		}
		if got := m.MemoryFor(c); got != want {
			t.Errorf("memory %q: %d, want %d", cfg, got, want)
		}
	}
	for what, mut := range map[string]func(*Manifest){
		"not declared": func(m *Manifest) { m.SettingDefs = nil; m.Settings = nil },
		"wrong type": func(m *Manifest) {
			m.SettingDefs[0].Type = api.PluginSettingString
			m.SettingDefs[0].Min, m.SettingDefs[0].Max = nil, nil
			m.SettingDefs[0].MaxLength = 8
		},
		"default":  func(m *Manifest) { m.SettingDefs[0].Default = "300" },
		"too low":  func(m *Manifest) { v := int64(8); m.SettingDefs[0].Min = &v },
		"too high": func(m *Manifest) { v := int64(1 << 20); m.SettingDefs[0].Max = &v },
	} {
		m := base()
		mut(&m)
		if err := m.Normalize().Validate(); err == nil || !strings.Contains(err.Error(), "memory_setting") && what != "wrong type" {
			t.Errorf("%s: %v", what, err)
		}
	}
	if (Manifest{MemoryMiB: 77}).MemoryFor(map[string]string{"memory-mib": "512"}) != 77 {
		t.Error("a manifest without the field takes no setting")
	}
}
