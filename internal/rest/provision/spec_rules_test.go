package provision_test

import (
	"testing"

	"github.com/moriyoshi/wei/api"
)

// Every rule the daemon enforces on a spec that needs nothing but the spec and
// its configuration is a 400 with JSON pointers when the spec is stored, with
// nothing stored. Rules that need live state are checked by `up` instead.
func TestPutEnvironmentRefusesWhatTheEngineCannotHonour(t *testing.T) {
	machine := func(name string, extra map[string]any) map[string]any {
		m := map[string]any{"name": name, "box": "images:debian/13/cloud"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	fwd := func(guest, host int, extra map[string]any) map[string]any {
		n := map[string]any{"type": "forwarded_port", "guest": guest, "host": host}
		for k, v := range extra {
			n[k] = v
		}
		return n
	}
	priv := func(ip string, prefix int) map[string]any {
		n := map[string]any{"type": "private_network"}
		if ip != "" {
			n["ip"] = ip
		}
		if prefix != 0 {
			n["prefix_length"] = prefix
		}
		return n
	}
	tests := []struct {
		name     string
		machines []any
		pointers []string
	}{
		{"synced folder owner other than the SSH user",
			[]any{machine("web", map[string]any{"synced_folders": []any{
				map[string]any{"host": "/a", "guest": "/a"},
				map[string]any{"host": "/b", "guest": "/b", "owner": "www-data"}}})},
			[]string{"/machines/0/synced_folders/1/owner"}},
		{"synced folder group other than the SSH user",
			[]any{machine("web", map[string]any{"synced_folders": []any{map[string]any{"host": "/a", "guest": "/a", "group": "staff"}}})},
			[]string{"/machines/0/synced_folders/0/group"}},
		{"owner naming a custom SSH user is fine for that user",
			[]any{machine("web", map[string]any{"ssh": map[string]any{"user": "dev"},
				"synced_folders": []any{map[string]any{"host": "/a", "guest": "/a", "owner": "dev", "group": "dev"}}})},
			nil},
		{"reserved incus_config keys",
			[]any{machine("web", map[string]any{"incus_config": map[string]any{
				"raw.idmap": "x", "limits.cpu": "2", "limits.memory": "1GiB", "boot.autostart": "true",
				"migration.stateful": "false", "volatile.eth0.hwaddr": "x", "image.os": "x", "user.wei.managed": "x",
				"security.nesting": "true"}})},
			[]string{"/machines/0/incus_config/raw.idmap", "/machines/0/incus_config/limits.cpu", "/machines/0/incus_config/limits.memory",
				"/machines/0/incus_config/boot.autostart", "/machines/0/incus_config/migration.stateful",
				"/machines/0/incus_config/volatile.eth0.hwaddr", "/machines/0/incus_config/image.os", "/machines/0/incus_config/user.wei.managed"}},
		{"the web UI port",
			[]any{machine("web", map[string]any{"networks": []any{fwd(80, 8460, nil)}})},
			[]string{"/machines/0/networks/0/host"}},
		{"Incus's API port on any address",
			[]any{machine("web", map[string]any{"networks": []any{fwd(80, 8443, map[string]any{"host_ip": "0.0.0.0"})}})},
			[]string{"/machines/0/networks/0/host"}},
		{"UDP forwarding on a virtual machine",
			[]any{machine("vm", map[string]any{"type": "vm", "networks": []any{fwd(53, 5300, map[string]any{"protocol": "udp"})}})},
			[]string{"/machines/0/networks/0/protocol"}},
		{"the same private address on two machines",
			[]any{machine("a", map[string]any{"networks": []any{priv("192.168.60.10", 24)}}),
				machine("b", map[string]any{"networks": []any{priv("192.168.60.10", 24)}})},
			[]string{"/machines/1/networks/0/ip"}},
		{"overlapping private subnets of different sizes",
			[]any{machine("a", map[string]any{"networks": []any{priv("192.168.61.10", 24)}}),
				machine("b", map[string]any{"networks": []any{priv("192.168.61.20", 16)}})},
			[]string{"/machines/1/networks/0/prefix_length"}},
		{"DHCP networks of different sizes share 172.28.128.0",
			[]any{machine("a", map[string]any{"networks": []any{priv("", 24)}}),
				machine("b", map[string]any{"networks": []any{priv("", 16)}})},
			[]string{"/machines/1/networks/0/prefix_length"}},
		{"several problems at once are all reported",
			[]any{machine("web", map[string]any{
				"synced_folders": []any{map[string]any{"host": "/a", "guest": "/a", "owner": "other"}},
				"incus_config":   map[string]any{"limits.cpu": "2"},
				"networks":       []any{fwd(80, 8460, nil)}})},
			[]string{"/machines/0/synced_folders/0/owner", "/machines/0/incus_config/limits.cpu", "/machines/0/networks/0/host"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, 0)
			body := specBody()
			body["machines"] = tt.machines
			r := e.do("PUT", "/environments/shop", body)
			if tt.pointers == nil {
				if r.status != 200 {
					t.Fatalf("a valid spec was refused: %d %s", r.status, r.raw)
				}
				return
			}
			if r.status != 400 {
				t.Fatalf("status %d: %s", r.status, r.raw)
			}
			got := map[string]bool{}
			for _, f := range r.fields() {
				got[f["pointer"].(string)] = true
				if f["reason"] == "" {
					t.Error("empty reason")
				}
			}
			for _, p := range tt.pointers {
				if !got[p] {
					t.Errorf("missing %s in %s", p, r.raw)
				}
			}
			if len(got) != len(tt.pointers) {
				t.Errorf("unexpected pointers: got %v, want %v", got, tt.pointers)
			}
			if r := e.do("GET", "/environments/shop", nil); r.status != 404 {
				t.Errorf("a refused spec was stored: %d", r.status)
			}
		})
	}
	_ = api.Version
}
