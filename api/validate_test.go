package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

type obj = map[string]any

func baseSpec() obj {
	return obj{
		"project_path": "/home/u/shop",
		"owner":        obj{"uid": 1000, "gid": 1000},
		"machines": []any{
			obj{
				"name": "web", "box": "images:debian/13/cloud",
				"networks": []any{
					obj{"type": "forwarded_port", "guest": 80, "host": 8080},
					obj{"type": "private_network", "ip": "192.168.56.10"},
				},
				"synced_folders": []any{obj{"host": "/home/u/shop", "guest": "/vagrant"}},
				"provisioners": []any{
					obj{"type": "shell", "name": "bootstrap", "script": "echo hi"},
				},
			},
			obj{"name": "db", "box": "images:debian/13/cloud", "type": "vm"},
		},
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// edit applies fn to a fresh base spec and returns the JSON.
func edit(t *testing.T, fn func(s obj)) []byte {
	t.Helper()
	s := baseSpec()
	fn(s)
	return mustJSON(t, s)
}

func machine(s obj, i int) obj { return s["machines"].([]any)[i].(obj) }

func hasError(errs FieldErrors, pointer, substr string) bool {
	for _, e := range errs {
		if e.Pointer == pointer && strings.Contains(e.Reason, substr) {
			return true
		}
	}
	return false
}

func TestValidSpecAppliesDefaults(t *testing.T) {
	spec, errs := DecodeEnvironmentSpec(mustJSON(t, baseSpec()), SpecOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	web, db := spec.Machines[0], spec.Machines[1]
	if web.Type != MachineContainer || !web.Autostart || web.BootTimeoutSeconds != 300 || web.SSH.User != "vagrant" || web.Primary {
		t.Errorf("machine defaults wrong: %+v", web)
	}
	if db.Type != MachineVM {
		t.Errorf("type = %q", db.Type)
	}
	fp := web.Networks[0].Forwarded
	if fp == nil || fp.Protocol != ProtocolTCP || fp.AutoCorrect {
		t.Errorf("forwarded port defaults wrong: %+v", fp)
	}
	pn := web.Networks[1].Private
	if pn == nil || pn.PrefixLength != 24 || !pn.AutoConfig {
		t.Errorf("private network defaults wrong: %+v", pn)
	}
	sh := web.Provisioners[0].Shell
	if sh == nil || sh.Run != RunOnce || !sh.Privileged || sh.Reboot {
		t.Errorf("shell defaults wrong: %+v", sh)
	}
	if web.Provisioners[0].RunPolicy() != RunOnce {
		t.Error("RunPolicy")
	}
}

func TestExplicitFalseOverridesDefaultTrue(t *testing.T) {
	spec, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
		machine(s, 0)["autostart"] = false
		machine(s, 0)["provisioners"].([]any)[0].(obj)["privileged"] = false
		machine(s, 0)["networks"].([]any)[1].(obj)["auto_config"] = false
	}), SpecOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	m := spec.Machines[0]
	if m.Autostart || m.Provisioners[0].Shell.Privileged || m.Networks[1].Private.AutoConfig {
		t.Fatalf("explicit false lost: %+v", m)
	}
}

func TestSpecRoundTrip(t *testing.T) {
	spec, errs := DecodeEnvironmentSpec(mustJSON(t, baseSpec()), SpecOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	out, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	again, errs := DecodeEnvironmentSpec(out, SpecOptions{})
	if len(errs) > 0 {
		t.Fatalf("re-decode of own output failed: %v\n%s", errs, out)
	}
	if !reflect.DeepEqual(spec, again) {
		t.Fatalf("round trip changed the spec:\n%+v\n%+v", spec, again)
	}
	if err := json.Unmarshal(out, new(map[string]any)); err != nil {
		t.Fatal(err)
	}
}

func TestSpecErrors(t *testing.T) {
	longName := strings.Repeat("a", 64)
	tests := []struct {
		name    string
		edit    func(s obj)
		pointer string
		reason  string
	}{
		{"unknown top-level field", func(s obj) { s["extra"] = 1 }, "/extra", "unknown field"},
		{"unknown machine field", func(s obj) { machine(s, 1)["gpu"] = true }, "/machines/1/gpu", "unknown field"},
		{"unknown deep field", func(s obj) {
			machine(s, 0)["provisioners"].([]any)[0].(obj)["sudo"] = true
		}, "/machines/0/provisioners/0/sudo", "unknown field"},
		{"unknown field in owner", func(s obj) { s["owner"].(obj)["name"] = "x" }, "/owner/name", "unknown field"},
		{"unknown field in ssh", func(s obj) { machine(s, 0)["ssh"] = obj{"port": 22} }, "/machines/0/ssh/port", "unknown field"},
		{"missing project_path", func(s obj) { delete(s, "project_path") }, "/project_path", "required"},
		{"missing owner uid", func(s obj) { delete(s["owner"].(obj), "uid") }, "/owner/uid", "required"},
		{"relative project_path", func(s obj) { s["project_path"] = "shop" }, "/project_path", "absolute"},
		{"negative uid", func(s obj) { s["owner"].(obj)["uid"] = -1 }, "/owner/uid", "at least 0"},
		{"no machines", func(s obj) { s["machines"] = []any{} }, "/machines", "at least 1"},
		{"machines wrong type", func(s obj) { s["machines"] = "web" }, "/machines", "must be an array"},
		{"machine not an object", func(s obj) { s["machines"] = []any{"web"} }, "/machines/0", "must be an object"},
		{"plugin not a name or an object", func(s obj) { s["plugins"] = []any{3} }, "/plugins/0", "must be a name"},
		{"plugin with an unknown field", func(s obj) {
			s["plugins"] = []any{obj{"name": "pgbackup", "sha256": strings.Repeat("a", 64), "settings": obj{}}}
		}, "/plugins/0/settings", ""},
		{"plugin with a bad digest", func(s obj) { s["plugins"] = []any{obj{"name": "pgbackup", "sha256": "zz"}} }, "/plugins/0/sha256", ""},
		{"null field", func(s obj) { machine(s, 0)["box"] = nil }, "/machines/0/box", "null"},
		{"name too long", func(s obj) { machine(s, 0)["name"] = longName }, "/machines/0/name", "must start"},
		{"name with slash", func(s obj) { machine(s, 0)["name"] = "a/b" }, "/machines/0/name", "must start"},
		{"name with colon", func(s obj) { machine(s, 0)["name"] = "a:up" }, "/machines/0/name", "must start"},
		{"name leading dot", func(s obj) { machine(s, 0)["name"] = ".hidden" }, "/machines/0/name", "must start"},
		{"empty box", func(s obj) { machine(s, 0)["box"] = "" }, "/machines/0/box", "at least 1"},
		{"box with space", func(s obj) { machine(s, 0)["box"] = "a b" }, "/machines/0/box", "whitespace"},
		{"box with at sign", func(s obj) { machine(s, 0)["box"] = "team/web@1" }, "/machines/0/box", "'@'"},
		{"box with hash", func(s obj) { machine(s, 0)["box"] = "team/web#vm" }, "/machines/0/box", "'#'"},
		{"bad machine type", func(s obj) { machine(s, 0)["type"] = "lxc" }, "/machines/0/type", "one of: container, vm"},
		{"type wrong json type", func(s obj) { machine(s, 0)["type"] = 3 }, "/machines/0/type", "must be a string"},
		{"cpus zero", func(s obj) { machine(s, 0)["cpus"] = 0 }, "/machines/0/cpus", "at least 1"},
		{"memory too small", func(s obj) { machine(s, 0)["memory_mib"] = 63 }, "/machines/0/memory_mib", "at least 64"},
		{"disk zero", func(s obj) { machine(s, 0)["disk_gib"] = 0 }, "/machines/0/disk_gib", "at least 1"},
		{"boot timeout zero", func(s obj) { machine(s, 0)["boot_timeout_seconds"] = 0 }, "/machines/0/boot_timeout_seconds", "at least 1"},
		{"float for integer", func(s obj) { machine(s, 0)["cpus"] = 1.5 }, "/machines/0/cpus", "must be an integer"},
		{"string for integer", func(s obj) { machine(s, 0)["cpus"] = "2" }, "/machines/0/cpus", "must be an integer"},
		{"huge integer", func(s obj) { machine(s, 0)["cpus"] = json.Number("99999999999999999999") }, "/machines/0/cpus", "must be an integer"},
		{"bool for string", func(s obj) { machine(s, 0)["hostname"] = true }, "/machines/0/hostname", "must be a string"},
		{"string for bool", func(s obj) { machine(s, 0)["primary"] = "yes" }, "/machines/0/primary", "must be a boolean"},
		{"bad hostname", func(s obj) { machine(s, 0)["hostname"] = "my_box" }, "/machines/0/hostname", "host name"},
		{"hostname with newline", func(s obj) { machine(s, 0)["hostname"] = "a\nb" }, "/machines/0/hostname", "host name"},
		{"hostname too long", func(s obj) { machine(s, 0)["hostname"] = strings.Repeat("a", 254) }, "/machines/0/hostname", "at most 253"},
		{"bad ssh user", func(s obj) { machine(s, 0)["ssh"] = obj{"user": "Root"} }, "/machines/0/ssh/user", "user name"},
		{"authorized key with newline", func(s obj) {
			machine(s, 0)["ssh"] = obj{"authorized_keys": []any{"ssh-ed25519 AAA\nssh-rsa BBB"}}
		}, "/machines/0/ssh/authorized_keys/0", "single line"},
		{"empty authorized key", func(s obj) {
			machine(s, 0)["ssh"] = obj{"authorized_keys": []any{""}}
		}, "/machines/0/ssh/authorized_keys/0", "at least 1"},
		{"duplicate machine", func(s obj) { machine(s, 1)["name"] = "web" }, "/machines/1/name", "duplicate machine name"},
		{"duplicate machine differing in case", func(s obj) { machine(s, 1)["name"] = "WEB" }, "/machines/1/name", "duplicate machine name"},
		{"two primaries", func(s obj) {
			machine(s, 0)["primary"] = true
			machine(s, 1)["primary"] = true
		}, "/machines/1/primary", "only one machine may be primary"},
		{"duplicate provisioner", func(s obj) {
			p := machine(s, 0)["provisioners"].([]any)
			machine(s, 0)["provisioners"] = append(p, obj{"type": "shell", "name": "bootstrap", "script": "x"})
		}, "/machines/0/provisioners/1/name", "duplicate provisioner name"},
		{"same provisioner name on different machines is fine, but empty name is not", func(s obj) {
			machine(s, 0)["provisioners"].([]any)[0].(obj)["name"] = ""
		}, "/machines/0/provisioners/0/name", "at least 1"},
		{"duplicate guest port", func(s obj) {
			n := machine(s, 0)["networks"].([]any)
			machine(s, 0)["networks"] = append(n, obj{"type": "forwarded_port", "guest": 80, "host": 8081})
		}, "/machines/0/networks/2/guest", "duplicate guest port"},
		{"same guest port other protocol is fine, same host port is not", func(s obj) {
			n := machine(s, 0)["networks"].([]any)
			machine(s, 0)["networks"] = append(n, obj{"type": "forwarded_port", "guest": 81, "host": 8080})
		}, "/machines/0/networks/2/host", "already forwarded"},
		{"duplicate host port across machines", func(s obj) {
			machine(s, 1)["networks"] = []any{obj{"type": "forwarded_port", "guest": 5432, "host": 8080}}
		}, "/machines/1/networks/0/host", "already forwarded"},
		{"vm with udp", func(s obj) {
			machine(s, 1)["networks"] = []any{obj{"type": "forwarded_port", "guest": 53, "host": 5353, "protocol": "udp"}}
		}, "/machines/1/networks/0/protocol", "tcp forwarding only"},
		{"bad protocol", func(s obj) {
			machine(s, 0)["networks"].([]any)[0].(obj)["protocol"] = "sctp"
		}, "/machines/0/networks/0/protocol", "one of: tcp, udp"},
		{"guest port 0", func(s obj) { machine(s, 0)["networks"].([]any)[0].(obj)["guest"] = 0 }, "/machines/0/networks/0/guest", "at least 1"},
		{"host port 65536", func(s obj) { machine(s, 0)["networks"].([]any)[0].(obj)["host"] = 65536 }, "/machines/0/networks/0/host", "at most 65535"},
		{"missing host port", func(s obj) { delete(machine(s, 0)["networks"].([]any)[0].(obj), "host") }, "/machines/0/networks/0/host", "required"},
		{"bad host_ip", func(s obj) { machine(s, 0)["networks"].([]any)[0].(obj)["host_ip"] = "localhost" }, "/machines/0/networks/0/host_ip", "IP address"},
		{"network without type", func(s obj) { machine(s, 0)["networks"] = []any{obj{"guest": 1, "host": 2}} }, "/machines/0/networks/0/type", "required"},
		{"unknown network type", func(s obj) { machine(s, 0)["networks"] = []any{obj{"type": "public_network"}} }, "/machines/0/networks/0/type", "one of: forwarded_port, private_network"},
		{"network type not a string", func(s obj) { machine(s, 0)["networks"] = []any{obj{"type": 4}} }, "/machines/0/networks/0/type", "must be a string"},
		{"field of the wrong variant", func(s obj) {
			machine(s, 0)["networks"] = []any{obj{"type": "private_network", "guest": 80}}
		}, "/machines/0/networks/0/guest", "unknown field"},
		{"invalid ip", func(s obj) { machine(s, 0)["networks"].([]any)[1].(obj)["ip"] = "192.168.56.300" }, "/machines/0/networks/1/ip", "IPv4"},
		{"ipv6 private ip", func(s obj) { machine(s, 0)["networks"].([]any)[1].(obj)["ip"] = "fd00::10" }, "/machines/0/networks/1/ip", "IPv4"},
		{"ip with leading zero", func(s obj) { machine(s, 0)["networks"].([]any)[1].(obj)["ip"] = "192.168.056.10" }, "/machines/0/networks/1/ip", "IPv4"},
		{"network address", func(s obj) { machine(s, 0)["networks"].([]any)[1].(obj)["ip"] = "192.168.56.0" }, "/machines/0/networks/1/ip", "network address"},
		{"broadcast address", func(s obj) { machine(s, 0)["networks"].([]any)[1].(obj)["ip"] = "192.168.56.255" }, "/machines/0/networks/1/ip", "broadcast"},
		{"broadcast in a /30", func(s obj) {
			n := machine(s, 0)["networks"].([]any)[1].(obj)
			n["ip"], n["prefix_length"] = "10.0.0.3", 30
		}, "/machines/0/networks/1/ip", "broadcast"},
		{"network address with a wide prefix", func(s obj) {
			n := machine(s, 0)["networks"].([]any)[1].(obj)
			n["ip"], n["prefix_length"] = "10.0.0.0", 8
		}, "/machines/0/networks/1/ip", "network address"},
		{"loopback ip", func(s obj) { machine(s, 0)["networks"].([]any)[1].(obj)["ip"] = "127.0.0.2" }, "/machines/0/networks/1/ip", "not a usable"},
		{"prefix too long", func(s obj) { machine(s, 0)["networks"].([]any)[1].(obj)["prefix_length"] = 31 }, "/machines/0/networks/1/prefix_length", "at most 30"},
		{"prefix too short", func(s obj) { machine(s, 0)["networks"].([]any)[1].(obj)["prefix_length"] = 7 }, "/machines/0/networks/1/prefix_length", "at least 8"},
		{"duplicate private ip", func(s obj) {
			machine(s, 1)["networks"] = []any{obj{"type": "private_network", "ip": "192.168.56.10"}}
		}, "/machines/1/networks/0/ip", "already used"},
		{"relative synced folder host", func(s obj) { machine(s, 0)["synced_folders"].([]any)[0].(obj)["host"] = "src" }, "/machines/0/synced_folders/0/host", "absolute"},
		{"relative synced folder guest", func(s obj) { machine(s, 0)["synced_folders"].([]any)[0].(obj)["guest"] = "vagrant" }, "/machines/0/synced_folders/0/guest", "absolute"},
		{"duplicate guest folder", func(s obj) {
			f := machine(s, 0)["synced_folders"].([]any)
			machine(s, 0)["synced_folders"] = append(f, obj{"host": "/other", "guest": "/vagrant/"})
		}, "/machines/0/synced_folders/1/guest", "duplicate guest folder"},
		{"guest folder is root", func(s obj) { machine(s, 0)["synced_folders"].([]any)[0].(obj)["guest"] = "/" }, "/machines/0/synced_folders/0/guest", "root directory"},
		{"bad folder owner", func(s obj) { machine(s, 0)["synced_folders"].([]any)[0].(obj)["owner"] = "a b" }, "/machines/0/synced_folders/0/owner", "user or group"},
		{"unknown provisioner type", func(s obj) {
			machine(s, 0)["provisioners"] = []any{obj{"type": "puppet", "name": "p"}}
		}, "/machines/0/provisioners/0/type", "one of: ansible_local, file, shell"},
		{"shell without script", func(s obj) { delete(machine(s, 0)["provisioners"].([]any)[0].(obj), "script") }, "/machines/0/provisioners/0/script", "required"},
		{"bad run policy", func(s obj) { machine(s, 0)["provisioners"].([]any)[0].(obj)["run"] = "sometimes" }, "/machines/0/provisioners/0/run", "one of: once, always, never"},
		{"env must be strings", func(s obj) { machine(s, 0)["provisioners"].([]any)[0].(obj)["env"] = obj{"A": 1} }, "/machines/0/provisioners/0/env/A", "must be a string"},
		{"bad env name", func(s obj) { machine(s, 0)["provisioners"].([]any)[0].(obj)["env"] = obj{"A=B": "1"} }, "/machines/0/provisioners/0/env/A=B", "invalid key"},
		{"sensitive_env not in env", func(s obj) {
			machine(s, 0)["provisioners"].([]any)[0].(obj)["sensitive_env"] = []any{"TOKEN"}
		}, "/machines/0/provisioners/0/sensitive_env/0", "not a key of env"},
		{"file provisioner bad upload id", func(s obj) {
			machine(s, 0)["provisioners"] = []any{obj{"type": "file", "name": "f", "upload": "abc", "destination": "/etc/x"}}
		}, "/machines/0/provisioners/0/upload", "64 lower-case hex"},
		{"file provisioner relative destination", func(s obj) {
			machine(s, 0)["provisioners"] = []any{obj{"type": "file", "name": "f", "upload": strings.Repeat("a", 64), "destination": "x"}}
		}, "/machines/0/provisioners/0/destination", "absolute"},
		{"ansible without playbook", func(s obj) {
			machine(s, 0)["provisioners"] = []any{obj{"type": "ansible_local", "name": "a"}}
		}, "/machines/0/provisioners/0/playbook", "required"},
		{"incus_config user.provision", func(s obj) {
			machine(s, 0)["incus_config"] = obj{"user.wei.env": "x"}
		}, "/machines/0/incus_config/user.wei.env", "managed by the daemon"},
		{"incus_config raw.idmap", func(s obj) { machine(s, 0)["incus_config"] = obj{"raw.idmap": "both 1 1"} }, "/machines/0/incus_config/raw.idmap", "managed by the daemon"},
		{"incus_config limits.cpu", func(s obj) { machine(s, 0)["incus_config"] = obj{"limits.cpu": "2"} }, "/machines/0/incus_config/limits.cpu", "managed by the daemon"},
		{"incus_config limits.memory", func(s obj) { machine(s, 0)["incus_config"] = obj{"limits.memory": "1GiB"} }, "/machines/0/incus_config/limits.memory", "managed by the daemon"},
		{"incus_config non-string value", func(s obj) { machine(s, 0)["incus_config"] = obj{"security.nesting": true} }, "/machines/0/incus_config/security.nesting", "must be a string"},
		{"incus_config odd key", func(s obj) { machine(s, 0)["incus_config"] = obj{"a b": "x"} }, "/machines/0/incus_config/a b", "invalid key"},
		{"host step for unknown machine", func(s obj) {
			s["host_steps"] = []any{obj{"machine": "cache", "description": "trigger"}}
		}, "/host_steps/0/machine", "no machine named"},
		{"host step without description", func(s obj) { s["host_steps"] = []any{obj{}} }, "/host_steps/0/description", "required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, errs := DecodeEnvironmentSpec(edit(t, tt.edit), SpecOptions{})
			if spec != nil || len(errs) == 0 {
				t.Fatalf("expected errors, got spec %+v", spec)
			}
			if !hasError(errs, tt.pointer, tt.reason) {
				t.Fatalf("want %s containing %q; got:\n%v", tt.pointer, tt.reason, errs)
			}
		})
	}
}

func TestJSONPointerEscaping(t *testing.T) {
	_, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
		machine(s, 0)["incus_config"] = obj{"a/b~c": "x"}
		s["we/ird~"] = 1
	}), SpecOptions{})
	if !hasError(errs, "/we~1ird~0", "unknown field") {
		t.Errorf("unknown field pointer not escaped: %v", errs)
	}
	if !hasError(errs, "/machines/0/incus_config/a~1b~0c", "invalid key") {
		t.Errorf("config key pointer not escaped: %v", errs)
	}
}

func TestAllProblemsAreReportedTogether(t *testing.T) {
	_, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
		s["bogus"] = true
		delete(s["owner"].(obj), "gid")
		m0, m1 := machine(s, 0), machine(s, 1)
		m0["cpus"] = 0
		m0["primary"], m1["primary"] = true, true
		m1["name"] = "web"
		m1["networks"] = []any{obj{"type": "forwarded_port", "guest": 53, "host": 53, "protocol": "udp"}}
		m0["networks"].([]any)[1].(obj)["ip"] = "10.0.0.256"
		m0["incus_config"] = obj{"raw.idmap": "x"}
		m0["synced_folders"] = []any{obj{"host": "/a", "guest": "/x"}, obj{"host": "/b", "guest": "/x"}}
	}), SpecOptions{})
	want := []string{
		"/bogus", "/owner/gid", "/machines/0/cpus", "/machines/1/primary", "/machines/1/name",
		"/machines/1/networks/0/protocol", "/machines/0/networks/1/ip", "/machines/0/incus_config/raw.idmap",
		"/machines/0/synced_folders/1/guest",
	}
	for _, p := range want {
		found := false
		for _, e := range errs {
			found = found || e.Pointer == p
		}
		if !found {
			t.Errorf("missing an error at %s; got:\n%v", p, errs)
		}
	}
}

func TestNoEchoErrorsFromBadValues(t *testing.T) {
	// A wrong-typed port decodes to zero; that must not also produce
	// "duplicate guest port 0" style noise.
	_, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
		machine(s, 0)["networks"] = []any{
			obj{"type": "forwarded_port", "guest": "x", "host": 1},
			obj{"type": "forwarded_port", "guest": "y", "host": 2},
		}
	}), SpecOptions{})
	for _, e := range errs {
		if strings.Contains(e.Reason, "duplicate") {
			t.Errorf("echo error: %v", e)
		}
	}
	if len(errs) != 2 {
		t.Errorf("want exactly the two type errors, got %v", errs)
	}
}

func TestBodyShapeErrors(t *testing.T) {
	tests := []struct {
		name, body, reason string
	}{
		{"empty", "", "required"},
		{"whitespace", "  \n", "required"},
		{"not json", "{", "invalid JSON"},
		{"trailing data", `{"a":1} {"b":2}`, "unexpected data"},
		{"array", `[]`, "must be an object"},
		{"null", `null`, "must not be null"},
		{"string", `"x"`, "must be an object"},
		{"too deep", strings.Repeat("[", 100) + strings.Repeat("]", 100), "too deeply"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := DecodeEnvironmentSpec([]byte(tt.body), SpecOptions{})
			if len(errs) == 0 || !strings.Contains(errs[0].Reason, tt.reason) {
				t.Fatalf("got %v, want %q", errs, tt.reason)
			}
			if errs[0].Pointer != "" {
				t.Errorf("body-level errors use the empty pointer, got %q", errs[0].Pointer)
			}
		})
	}
}

func TestSpecOptions(t *testing.T) {
	upload := strings.Repeat("c", 64)
	body := edit(t, func(s obj) {
		machine(s, 0)["provisioners"] = []any{
			obj{"type": "file", "name": "f", "upload": upload, "destination": "/x"},
			obj{"type": "ansible_local", "name": "a", "playbook": "p.yml", "upload": upload},
		}
		machine(s, 1)["networks"] = []any{
			obj{"type": "forwarded_port", "guest": 80, "host": 8460},
			obj{"type": "forwarded_port", "guest": 81, "host": 8460, "protocol": "udp"},
			obj{"type": "forwarded_port", "guest": 82, "host": 8460, "host_ip": "10.1.1.1"},
		}
		machine(s, 1)["type"] = "container"
	})
	opts := SpecOptions{
		UploadExists:   func(UploadID) bool { return false },
		ForwardAddress: "127.0.0.1",
		ReservedPorts:  []HostPort{{IP: "127.0.0.1", Port: 8460}},
	}
	_, errs := DecodeEnvironmentSpec(body, opts)
	for _, want := range [][2]string{
		{"/machines/0/provisioners/0/upload", "no such upload"},
		{"/machines/0/provisioners/1/upload", "no such upload"},
		{"/machines/1/networks/0/host", "reserved for the web UI"},
	} {
		if !hasError(errs, want[0], want[1]) {
			t.Errorf("missing %v in %v", want, errs)
		}
	}
	if hasError(errs, "/machines/1/networks/1/host", "reserved") {
		t.Error("udp doesn't collide with the UI's TCP port")
	}
	if hasError(errs, "/machines/1/networks/2/host", "reserved") {
		t.Error("a different address doesn't collide")
	}
	opts.UploadExists = func(id UploadID) bool { return string(id) == upload }
	if _, errs := DecodeEnvironmentSpec(body, opts); hasError(errs, "/machines/0/provisioners/0/upload", "no such upload") {
		t.Errorf("existing upload rejected: %v", errs)
	}
	// An unspecified address overlaps the UI's loopback address.
	body = edit(t, func(s obj) {
		machine(s, 0)["networks"] = []any{obj{"type": "forwarded_port", "guest": 1, "host": 8460, "host_ip": "0.0.0.0"}}
	})
	if _, errs := DecodeEnvironmentSpec(body, opts); !hasError(errs, "/machines/0/networks/0/host", "reserved") {
		t.Errorf("0.0.0.0 should collide: %v", errs)
	}
}

func TestAutoCorrectedHostPortsMayRepeat(t *testing.T) {
	_, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
		machine(s, 1)["networks"] = []any{obj{"type": "forwarded_port", "guest": 5432, "host": 8080, "auto_correct": true}}
	}), SpecOptions{})
	if len(errs) > 0 {
		t.Fatalf("auto_correct resolves the clash at runtime: %v", errs)
	}
}

func TestValidateSpecMatchesServer(t *testing.T) {
	spec, _ := DecodeEnvironmentSpec(mustJSON(t, baseSpec()), SpecOptions{})
	if errs := ValidateSpec(*spec, SpecOptions{}); len(errs) != 0 {
		t.Fatal(errs)
	}
	spec.Machines[0].CPUs = -1
	if errs := ValidateSpec(*spec, SpecOptions{}); !hasError(errs, "/machines/0/cpus", "at least 1") {
		t.Fatal(errs)
	}
}

func TestGoBuiltSpecsMarshalWithDefaults(t *testing.T) {
	m := NewMachineSpec("web", "images:debian/13/cloud")
	sh := NewShellProvisioner("hello", "echo hi")
	m.Provisioners = []ProvisionerSpec{{Shell: &sh}}
	pn := NewPrivateNetwork("192.168.56.10")
	fp := NewForwardedPort(80, 8080)
	m.Networks = []NetworkSpec{{Forwarded: &fp}, {Private: &pn}}
	spec := EnvironmentSpec{ProjectPath: "/p", Owner: Owner{UID: 1000, GID: 1000}, Machines: []MachineSpec{m}}
	if errs := ValidateSpec(spec, SpecOptions{}); len(errs) != 0 {
		t.Fatal(errs)
	}
	b, _ := json.Marshal(spec)
	if !strings.Contains(string(b), `"autostart":true`) || !strings.Contains(string(b), `"privileged":true`) {
		t.Errorf("constructor defaults lost: %s", b)
	}
}

func TestRedacted(t *testing.T) {
	spec, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
		machine(s, 0)["provisioners"] = []any{obj{
			"type": "shell", "name": "s", "script": "x",
			"env":           obj{"TOKEN": "hunter2", "MODE": "prod"},
			"sensitive_env": []any{"TOKEN"},
		}}
	}), SpecOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	r := spec.Redacted()
	env := r.Machines[0].Provisioners[0].Shell.Env
	if env["TOKEN"] != "***" || env["MODE"] != "prod" {
		t.Errorf("redacted env = %v", env)
	}
	if got := spec.Machines[0].Provisioners[0].Shell.Env["TOKEN"]; got != "hunter2" {
		t.Errorf("Redacted modified the original: %q", got)
	}
	out, _ := json.Marshal(r)
	if strings.Contains(string(out), "hunter2") {
		t.Error("secret leaked in JSON")
	}
}

func TestRequestDecoding(t *testing.T) {
	t.Run("provisioning defaults", func(t *testing.T) {
		var r ProvisioningRequest
		if errs := DecodeRequest([]byte(`{}`), &r); len(errs) != 0 {
			t.Fatal(errs)
		}
		if r.Provision != ProvisionAuto || !r.Parallel || len(r.Machines) != 0 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("provisioning explicit", func(t *testing.T) {
		var r ProvisioningRequest
		if errs := DecodeRequest([]byte(`{"machines":["web"],"provision":"always","only":["x"],"parallel":false}`), &r); len(errs) != 0 {
			t.Fatal(errs)
		}
		if r.Provision != ProvisionAlways || r.Parallel || r.Machines[0] != "web" || r.Only[0] != "x" {
			t.Fatalf("%+v", r)
		}
	})
	tests := []struct {
		name    string
		body    string
		into    any
		pointer string
		reason  string
	}{
		{"bad machine name", `{"machines":["a/b"]}`, &ProvisioningRequest{}, "/machines/0", "must start"},
		{"bad mode", `{"provision":"maybe"}`, &ProvisioningRequest{}, "/provision", "one of"},
		{"unknown field", `{"force":true}`, &ProvisioningRequest{}, "/force", "unknown field"},
		{"parallel type", `{"parallel":"yes"}`, &ProvisionRequest{}, "/parallel", "boolean"},
		{"provision has no provision field", `{"provision":"auto"}`, &ProvisionRequest{}, "/provision", "unknown field"},
		{"selection unknown", `{"force":true}`, &SelectionRequest{}, "/force", "unknown field"},
		{"upload missing fields", `{}`, &UploadRequest{}, "/upload", "required"},
		{"upload destination", `{"upload":"` + strings.Repeat("a", 64) + `","destination":"x"}`, &UploadRequest{}, "/destination", "absolute"},
		{"package missing box", `{}`, &PackageRequest{}, "/box", "required"},
		{"box too long", `{"box":"` + strings.Repeat("a", 256) + `"}`, &PackageRequest{}, "/box", "at most 255"},
		{"package live and stop", `{"box":"x","live":true,"stop_first":true}`, &PackageRequest{}, "/stop_first", "not both"},
		{"package unknown field", `{"box":"x","halted":true}`, &PackageRequest{}, "/halted", "unknown field"},
		{"package suggestion twice", `{"box":"x","suggested_plugins":["gossip","gossip"]}`, &PackageRequest{}, "/suggested_plugins/1", "twice"},
		{"package suggestion shape", `{"box":"x","suggested_plugins":["Gossip"]}`, &PackageRequest{}, "/suggested_plugins/0", ""},
		{"package too many suggestions", `{"box":"x","suggested_plugins":["a","b","c","d","e","f","g","h","i"]}`, &PackageRequest{}, "/suggested_plugins", "at most"},
		{"snapshot restore mode", `{"provision":"x"}`, &SnapshotRestoreRequest{}, "/provision", "one of"},
		{"snapshot save force type", `{"force":1}`, &SnapshotSaveRequest{}, "/force", "boolean"},
		{"box add both", `{"name":"x","url":"https://e.com/b","upload":"` + strings.Repeat("a", 64) + `"}`, &BoxAdd{}, "/upload", "at most one"},
		{"box add at sign", `{"name":"web@1"}`, &BoxAdd{}, "/name", "'@'"},
		{"box add hash", `{"name":"web#vm"}`, &BoxAdd{}, "/name", "'#'"},
		{"box add http", `{"name":"x","url":"http://e.com/b"}`, &BoxAdd{}, "/url", "https"},
		{"box add bad checksum", `{"name":"x","checksum_sha256":"ZZ"}`, &BoxAdd{}, "/checksum_sha256", "hex"},
		{"box add bad type", `{"name":"x","type":"docker"}`, &BoxAdd{}, "/type", "one of"},
		{"login missing", `{}`, &LoginRequest{}, "/login_token", "required"},
		{"login extra", `{"login_token":"a","x":1}`, &LoginRequest{}, "/x", "unknown field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := DecodeRequest([]byte(tt.body), tt.into)
			if !hasError(errs, tt.pointer, tt.reason) {
				t.Fatalf("want %s %q; got %v", tt.pointer, tt.reason, errs)
			}
		})
	}
	t.Run("restore defaults", func(t *testing.T) {
		var r SnapshotRestoreRequest
		if errs := DecodeRequest([]byte(`{}`), &r); len(errs) != 0 || !r.Start || r.Provision != ProvisionAuto {
			t.Fatalf("%v %+v", errs, r)
		}
		if errs := DecodeRequest([]byte(`{"start":false}`), &r); len(errs) != 0 || r.Start {
			t.Fatalf("%v %+v", errs, r)
		}
	})
	t.Run("box add defaults", func(t *testing.T) {
		var r BoxAdd
		if errs := DecodeRequest([]byte(`{"name":"images:alpine/3.20"}`), &r); len(errs) != 0 || r.Type != MachineContainer {
			t.Fatalf("%v %+v", errs, r)
		}
	})
	t.Run("stopping defaults", func(t *testing.T) {
		var r StoppingRequest
		if errs := DecodeRequest([]byte(`{"force":true}`), &r); len(errs) != 0 || !r.Force || !r.Parallel {
			t.Fatalf("%v %+v", errs, r)
		}
	})
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"a", "web-1", "A_b.c", strings.Repeat("a", 63)} {
		if !ValidName(n) {
			t.Errorf("%q should be valid", n)
		}
	}
	for _, n := range []string{"", "-a", ".a", "a b", "a/b", "a:b", "..", strings.Repeat("a", 64), "é"} {
		if ValidName(n) {
			t.Errorf("%q should be invalid", n)
		}
	}
}

func TestEventMarshalling(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	pct := 40
	tests := []struct {
		name string
		ev   OperationEvent
		want string
	}{
		{"step", OperationEvent{Kind: EventStep, Time: now, Machine: "web", Message: "Booting"}, `{"kind":"step","time":"2026-01-02T03:04:05Z","machine":"web","message":"Booting"}`},
		{"step without machine", OperationEvent{Kind: EventStep, Time: now, Message: "x"}, `{"kind":"step","time":"2026-01-02T03:04:05Z","message":"x"}`},
		{"progress", OperationEvent{Kind: EventProgress, Time: now, Message: "Downloading", Percent: &pct}, `{"kind":"progress","time":"2026-01-02T03:04:05Z","message":"Downloading","percent":40}`},
		{"output", OperationEvent{Kind: EventOutput, Time: now, Machine: "web", Provisioner: "p", Stream: StreamStderr, Data: []byte("hi\n")}, `{"kind":"output","time":"2026-01-02T03:04:05Z","machine":"web","provisioner":"p","stream":"stderr","data":"aGkK"}`},
		{"empty output keeps data", OperationEvent{Kind: EventOutput, Time: now, Machine: "web", Provisioner: "p", Stream: StreamStdout}, `{"kind":"output","time":"2026-01-02T03:04:05Z","machine":"web","provisioner":"p","stream":"stdout","data":""}`},
		{"done", OperationEvent{Kind: EventDone, Time: now, Operation: &Operation{ID: "i", Action: ActionUp, Status: OpSucceeded, CreatedAt: now}}, `{"kind":"done","time":"2026-01-02T03:04:05Z","operation":{"id":"i","action":"up","status":"succeeded","created_at":"2026-01-02T03:04:05Z"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(tt.ev)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tt.want {
				t.Fatalf("got  %s\nwant %s", b, tt.want)
			}
			var back OperationEvent
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			if back.Kind != tt.ev.Kind || back.Message != tt.ev.Message || string(back.Data) != string(tt.ev.Data) {
				t.Fatalf("round trip: %+v", back)
			}
		})
	}
	if _, err := json.Marshal(OperationEvent{Kind: "bogus"}); err == nil {
		t.Error("unknown kind should not marshal")
	}
}

func TestStateEventMarshalling(t *testing.T) {
	srv := &Server{Version: "1", APIVersion: Version, Host: ServerHost{IncusReady: true}}
	b, err := json.Marshal(StateEvent{Kind: StateKindSnapshot, Server: srv})
	if err != nil || !strings.Contains(string(b), `"server":{"version":"1"`) || !strings.HasSuffix(string(b), `"environments":[],"operations":[]}`) {
		t.Fatalf("%s %v", b, err)
	}
	// The contract requires `server` in a snapshot even when the caller forgot it.
	if b, _ := json.Marshal(StateEvent{Kind: StateKindSnapshot}); !strings.Contains(string(b), `"server":{`) {
		t.Errorf("snapshot without a server: %s", b)
	}
	b, err = json.Marshal(StateEvent{Kind: StateKindServer, Server: srv})
	if err != nil || !strings.HasPrefix(string(b), `{"kind":"server","server":{"version":"1"`) {
		t.Fatalf("%s %v", b, err)
	}
	var sback StateEvent
	if err := json.Unmarshal(b, &sback); err != nil || sback.Kind != StateKindServer || sback.Server == nil || !sback.Server.Host.IncusReady {
		t.Fatalf("%+v %v", sback, err)
	}
	b, _ = json.Marshal(StateEvent{Kind: StateKindEnvironmentRemoved, Name: "x"})
	if string(b) != `{"kind":"environment_removed","name":"x"}` {
		t.Fatal(string(b))
	}
	b, _ = json.Marshal(StateEvent{Kind: StateKindBoxes})
	if string(b) != `{"kind":"boxes"}` {
		t.Fatal(string(b))
	}
	var back StateEvent
	if err := json.Unmarshal([]byte(`{"kind":"operation","operation":{"id":"a","action":"up","status":"running","created_at":"2026-01-02T03:04:05Z"}}`), &back); err != nil || back.Operation == nil || back.Operation.ID != "a" {
		t.Fatalf("%+v %v", back, err)
	}
	if _, err := json.Marshal(StateEvent{Kind: "x"}); err == nil {
		t.Error("unknown kind should not marshal")
	}
}

func TestFieldErrorsString(t *testing.T) {
	e := FieldErrors{{Pointer: "/a", Reason: "bad"}, {Reason: "body"}}
	if got := e.Error(); got != "/a: bad; (body): body" {
		t.Fatal(got)
	}
}

func TestEnvironmentSnapshotRequests(t *testing.T) {
	var save EnvSnapshotSaveRequest
	if errs := DecodeRequest([]byte(`{}`), &save); len(errs) != 0 || !save.Pause || save.Force || len(save.Machines) != 0 {
		t.Fatalf("defaults: %+v %v", save, errs)
	}
	save = NewEnvSnapshotSaveRequest()
	if errs := DecodeRequest([]byte(`{"pause":false,"force":true,"machines":["web"]}`), &save); len(errs) != 0 || save.Pause || !save.Force || len(save.Machines) != 1 {
		t.Fatalf("%+v %v", save, errs)
	}
	for _, bad := range []string{`{"pause":"yes"}`, `{"extra":1}`, `{"machines":["no good"]}`, `{"machines":"web"}`} {
		var q EnvSnapshotSaveRequest
		if errs := DecodeRequest([]byte(bad), &q); len(errs) == 0 {
			t.Errorf("%s was accepted", bad)
		}
	}
	var restore EnvSnapshotRestoreRequest
	if errs := DecodeRequest([]byte(`{}`), &restore); len(errs) != 0 || !restore.Start || restore.Provision != ProvisionAuto {
		t.Fatalf("defaults: %+v %v", restore, errs)
	}
	for _, bad := range []string{`{"provision":"sometimes"}`, `{"start":1}`, `{"force":true}`} {
		var q EnvSnapshotRestoreRequest
		if errs := DecodeRequest([]byte(bad), &q); len(errs) == 0 {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// A Windows machine's file provisioner names a drive path; the interpreter of a
// shell provisioner is one of the two; anything else is refused naming the field.
func TestWindowsPathsAndInterpreter(t *testing.T) {
	spec := func(dest, interp string) EnvironmentSpec {
		m := NewMachineSpec("win", "win/server")
		sh := NewShellProvisioner("s", "echo hi")
		sh.Interpreter = interp
		m.Provisioners = []ProvisionerSpec{{Shell: &sh}, {File: &FileProvisioner{Type: ProvFile, Name: "f", Run: RunOnce, Upload: "u_0123456789abcdef0123456789abcdef", Destination: GuestPath(dest)}}}
		return EnvironmentSpec{Machines: []MachineSpec{m}}
	}
	for dest, want := range map[string]bool{`C:/data/x`: true, `C:\data\x`: true, `d:/x`: true, "/etc/x": true, "x": false, `C:x`: false, `\\srv\x`: false, "": false} {
		errs := ValidateSpec(spec(dest, ""), SpecOptions{})
		if got := !hasError(errs, "/machines/0/provisioners/1/destination", ""); got != want && dest != "" {
			t.Errorf("%q: errors %v", dest, errs)
		}
	}
	for _, in := range []string{"", "powershell", "cmd"} {
		if errs := ValidateSpec(spec("/x", in), SpecOptions{}); hasError(errs, "/machines/0/provisioners/0/interpreter", "") {
			t.Errorf("%q: %v", in, errs)
		}
	}
	if errs := ValidateSpec(spec("/x", "perl"), SpecOptions{}); !hasError(errs, "/machines/0/provisioners/0/interpreter", "must be one of") {
		t.Errorf("%v", errs)
	}
}

func TestEgressSpecRules(t *testing.T) {
	decode := func(egress any, opts SpecOptions, extra func(m obj)) FieldErrors {
		_, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
			m := machine(s, 0)
			m["egress"] = egress
			if extra != nil {
				extra(m)
			}
		}), opts)
		return errs
	}
	noPrivate := func(m obj) { m["networks"] = []any{obj{"type": "forwarded_port", "guest": 80, "host": 8080}} }
	t.Run("the levels and no way out are accepted", func(t *testing.T) {
		for _, e := range []obj{{"isolation": "peers"}, {"isolation": "alone", "via": "none"}, {"isolation": "none"}, {}} {
			if errs := decode(e, SpecOptions{}, noPrivate); len(errs) != 0 {
				t.Errorf("%v: %v", e, errs)
			}
		}
	})
	t.Run("a level that does not exist, and a field that does not", func(t *testing.T) {
		if errs := decode(obj{"isolation": "island"}, SpecOptions{}, noPrivate); !hasError(errs, "/machines/0/egress/isolation", "") {
			t.Errorf("%v", errs)
		}
		if errs := decode(obj{"isolation": "peers", "bogus": 1}, SpecOptions{}, noPrivate); !hasError(errs, "/machines/0/egress/bogus", "") {
			t.Errorf("%v", errs)
		}
	})
	t.Run("transparent needs a card, and is refused naming via where it can't be carried", func(t *testing.T) {
		if errs := decode(obj{"isolation": "peers", "via": "transparent"}, SpecOptions{}, noPrivate); len(errs) != 0 {
			t.Errorf("peers: %v", errs)
		}
		errs := decode(obj{"isolation": "alone", "via": "transparent"}, SpecOptions{}, noPrivate)
		if !hasError(errs, "/machines/0/egress/via", "needs isolation peers") {
			t.Errorf("alone: %v", errs)
		}
		if errs := decode(obj{"isolation": "peers", "via": "transparent", "proxy_port": 3129}, SpecOptions{}, noPrivate); !hasError(errs, "/machines/0/egress/proxy_port", "transparent") {
			t.Errorf("a proxy port with transparent: %v", errs)
		}
		// A kernel that lacks a part: named. The default of peers is judged the same way, and the message says it is the default.
		lacks := SpecOptions{Egress: &EgressOptions{Enabled: true, TransparentUnavailable: "the kernel lacks nft_redir (the redirect)"}}
		for _, e := range []obj{{"isolation": "peers", "via": "transparent"}, {"isolation": "peers"}} {
			errs := decode(e, lacks, noPrivate)
			if !hasError(errs, "/machines/0/egress/via", "nft_redir") || errs[0].Code != CodeEgressOff {
				t.Errorf("%v: %v", e, errs)
			}
		}
		if errs := decode(obj{"isolation": "peers"}, lacks, noPrivate); !hasError(errs, "/machines/0/egress/via", "default") {
			t.Errorf("%v", errs)
		}
		for _, e := range []obj{{"isolation": "peers", "via": "proxy"}, {"isolation": "peers", "via": "none"}, {"isolation": "alone"}} {
			if errs := decode(e, lacks, noPrivate); len(errs) != 0 {
				t.Errorf("%v: %v", e, errs)
			}
		}
		// An environment that has rules between its machines (or is restricted) keeps routed peers: another level, or no peers' network at all, is
		// refused naming the field, with the code, and what to do first.
		kept := SpecOptions{Egress: &EgressOptions{Enabled: true, PeerPolicyKept: "the environment has 2 rule(s) between its machines"}}
		for _, e := range []obj{{"isolation": "peers", "peer_network": "filtered"}, {"isolation": "peers"}, {"isolation": "peers", "peer_network": "open"}} {
			errs := decode(e, kept, noPrivate)
			if !hasError(errs, "/machines/0/egress/peer_network", "2 rule(s)") || errs[0].Code != CodePeerNetworkNotRouted {
				t.Errorf("%v: %v", e, errs)
			}
		}
		if errs := decode(obj{"isolation": "alone"}, kept, noPrivate); !hasError(errs, "/machines/0/egress/isolation", "2 rule(s)") {
			t.Errorf("alone: %v", errs)
		}
		if errs := decode(obj{"isolation": "peers", "peer_network": "routed"}, kept, noPrivate); hasError(errs, "/machines/0/egress/peer_network", "rule(s)") {
			t.Errorf("routed stays routed: %v", errs)
		}
		// The daemon's allow_via, and the feature switched off (the default is then nothing, an explicit way is refused).
		onlyProxy := SpecOptions{Egress: &EgressOptions{Enabled: true, AllowVia: []EgressVia{EgressProxy}}}
		if errs := decode(obj{"isolation": "peers", "via": "transparent"}, onlyProxy, noPrivate); !hasError(errs, "/machines/0/egress/via", "allow_via") {
			t.Errorf("%v", errs)
		}
		if errs := decode(obj{"isolation": "peers"}, onlyProxy, noPrivate); !hasError(errs, "/machines/0/egress/via", "allow_via") {
			t.Errorf("the default of peers is not allowed: %v", errs)
		}
		off := SpecOptions{Egress: &EgressOptions{Enabled: false}}
		if errs := decode(obj{"isolation": "peers"}, off, noPrivate); len(errs) != 0 {
			t.Errorf("the default with the feature off: %v", errs)
		}
		if errs := decode(obj{"isolation": "peers", "via": "transparent"}, off, noPrivate); !hasError(errs, "/machines/0/egress/via", "egress.enabled") {
			t.Errorf("%v", errs)
		}
		if errs := decode(obj{"isolation": "peers", "via": "proxy", "proxy_port": 3129, "ask": false, "allow": []any{obj{"host": "pypi.org", "ports": []any{443}}}}, SpecOptions{}, noPrivate); len(errs) != 0 {
			t.Errorf("proxy: %v", errs)
		}
	})
	t.Run("peer_network: filtered is the default, routed is opt-in, open can be forbidden, the kernel's lack is named", func(t *testing.T) {
		for _, lv := range []string{"filtered", "routed", "open"} {
			if errs := decode(obj{"isolation": "peers", "peer_network": lv}, SpecOptions{}, noPrivate); len(errs) != 0 {
				t.Errorf("%s: %v", lv, errs)
			}
		}
		// Routed is refused, naming the field and what is missing, where the host can't route (the Incus server without the extension, the
		// firewall program without its sysctl), and where it can't even filter; the default is not routed, so it is not asked of the default.
		cannot := SpecOptions{Egress: &EgressOptions{Enabled: true, PeerRoutedUnavailable: "the Incus server lacks the API extension instance_nic_bridged_port_isolation"}}
		errs := decode(obj{"isolation": "peers", "peer_network": "routed"}, cannot, noPrivate)
		if !hasError(errs, "/machines/0/egress/peer_network", "instance_nic_bridged_port_isolation") || errs[0].Code != CodeEgressOff {
			t.Errorf("routed where it cannot be: %v", errs)
		}
		for _, e := range []obj{{"isolation": "peers"}, {"isolation": "peers", "peer_network": "filtered"}, {"isolation": "peers", "peer_network": "open"}} {
			if errs := decode(e, cannot, noPrivate); len(errs) != 0 {
				t.Errorf("%v: %v", e, errs)
			}
		}
		noFilter := SpecOptions{Egress: &EgressOptions{Enabled: true, PeerFilterUnavailable: "the kernel lacks the ingress hook of nftables' netdev family"}}
		if errs := decode(obj{"isolation": "peers", "peer_network": "routed"}, noFilter, noPrivate); !hasError(errs, "/machines/0/egress/peer_network", "ingress hook") || errs[0].Code != CodeEgressOff {
			t.Errorf("routed on a kernel that cannot filter: %v", errs)
		}
		if errs := decode(obj{"isolation": "peers", "peer_network": "bridged"}, SpecOptions{}, noPrivate); !hasError(errs, "/machines/0/egress/peer_network", "") {
			t.Errorf("an unknown level: %v", errs)
		}
		for _, e := range []obj{{"isolation": "alone", "via": "none", "peer_network": "open"}, {"isolation": "none", "peer_network": "filtered"}} {
			if errs := decode(e, SpecOptions{}, noPrivate); !hasError(errs, "/machines/0/egress/peer_network", "needs isolation peers") {
				t.Errorf("%v: %v", e, errs)
			}
		}
		// open is the daemon's to forbid; filtered is never refused for that.
		forbid := SpecOptions{Egress: &EgressOptions{Enabled: true, ForbidOpenPeers: true}}
		errs = decode(obj{"isolation": "peers", "peer_network": "open"}, forbid, noPrivate)
		if !hasError(errs, "/machines/0/egress/peer_network", "egress.allow_open_peers") || errs[0].Code != CodeEgressOff {
			t.Errorf("open forbidden: %v", errs)
		}
		if errs := decode(obj{"isolation": "peers"}, forbid, noPrivate); len(errs) != 0 {
			t.Errorf("the default with open forbidden: %v", errs)
		}
		// A kernel that cannot filter: the default and filtered are refused naming the field and the part; open and alone are not.
		lacks := SpecOptions{Egress: &EgressOptions{Enabled: true, PeerFilterUnavailable: "the kernel lacks the ingress hook of nftables' netdev family"}}
		for _, e := range []obj{{"isolation": "peers"}, {"isolation": "peers", "peer_network": "filtered"}} {
			errs := decode(e, lacks, noPrivate)
			if !hasError(errs, "/machines/0/egress/peer_network", "ingress hook") || errs[0].Code != CodeEgressOff {
				t.Errorf("%v: %v", e, errs)
			}
		}
		if errs := decode(obj{"isolation": "peers"}, lacks, noPrivate); !hasError(errs, "/machines/0/egress/peer_network", "default") {
			t.Errorf("the message must say it is the default: %v", errs)
		}
		for _, e := range []obj{{"isolation": "peers", "peer_network": "open"}, {"isolation": "alone", "via": "none"}, {}} {
			if errs := decode(e, lacks, noPrivate); len(errs) != 0 {
				t.Errorf("%v: %v", e, errs)
			}
		}
	})
	t.Run("an environment has one level of peer_network", func(t *testing.T) {
		two := func(a, b obj) FieldErrors {
			_, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
				m2 := obj{}
				for k, v := range machine(s, 0) {
					m2[k] = v
				}
				machine(s, 0)["egress"], m2["egress"], m2["name"] = a, b, "other"
				machine(s, 0)["networks"], m2["networks"] = []any{}, []any{}
				s["machines"] = []any{machine(s, 0), m2}
			}), SpecOptions{})
			return errs
		}
		errs := two(obj{"isolation": "peers"}, obj{"isolation": "peers", "peer_network": "open"})
		if !hasError(errs, "/machines/1/egress/peer_network", "one level") {
			t.Errorf("filtered and open: %v", errs)
		}
		// alone and machines that are not isolated do not share the network
		for _, b := range []obj{{"isolation": "alone", "via": "none"}, {"isolation": "none"}} {
			if errs := two(obj{"isolation": "peers"}, b); hasError(errs, "/machines/1/egress/peer_network", "") {
				t.Errorf("%v: %v", b, errs)
			}
		}
		if errs := two(obj{"isolation": "peers", "peer_network": "open"}, obj{"isolation": "peers", "peer_network": "open"}); len(errs) != 0 {
			t.Errorf("both open: %v", errs)
		}
	})
	t.Run("the daemon's setting decides whether a proxy may be asked for", func(t *testing.T) {
		off := SpecOptions{Egress: &EgressOptions{Enabled: false}}
		errs := decode(obj{"isolation": "peers", "via": "proxy"}, off, noPrivate)
		if !hasError(errs, "/machines/0/egress/via", "egress.enabled") || errs[0].Code != CodeEgressOff {
			t.Errorf("%v", errs)
		}
		on := SpecOptions{Egress: &EgressOptions{Enabled: true, AllowVia: []EgressVia{EgressNone}}}
		if errs := decode(obj{"isolation": "peers", "via": "proxy"}, on, noPrivate); !hasError(errs, "/machines/0/egress/via", "allow_via") {
			t.Errorf("%v", errs)
		}
	})
	t.Run("rules name their field, and what is never reachable has a code", func(t *testing.T) {
		rule := func(r obj) FieldErrors {
			return decode(obj{"isolation": "peers", "via": "proxy", "allow": []any{r}}, SpecOptions{Egress: &EgressOptions{Enabled: true, CheckRule: func(r EgressRuleSpec) (string, string) {
				if r.Host == "evil.example" {
					return CodeEgressCap, "no"
				}
				return "", ""
			}}}, noPrivate)
		}
		for h, code := range map[string]string{"10.0.0.0/8": CodeEgressRefusedDestination, "127.0.0.1": CodeEgressRefusedDestination, "169.254.169.254": CodeEgressRefusedDestination,
			"evil.example": CodeEgressCap, "not a name": ""} {
			errs := rule(obj{"host": h})
			if len(errs) != 1 || errs[0].Pointer != "/machines/0/egress/allow/0/host" || errs[0].Code != code {
				t.Errorf("%s: %v", h, errs)
			}
		}
		// `*` is a whole host, or the first label as `*.name` (one label) and `**.name` (any depth); anything else names the field.
		for _, h := range []string{"a*.example.com", "*x.example.com", "x.*.example.com", "***.example.com", "**", "**.", "*.", "**.*.example.com", "*.**.example.com", "**x.example.com"} {
			errs := rule(obj{"host": h})
			if len(errs) != 1 || errs[0].Pointer != "/machines/0/egress/allow/0/host" || errs[0].Code != "" {
				t.Errorf("%s: %v", h, errs)
			}
			errs = rule(obj{"host": h, "action": "deny"})
			if len(errs) != 1 || errs[0].Pointer != "/machines/0/egress/allow/0/host" {
				t.Errorf("deny %s: %v", h, errs)
			}
		}
		for _, h := range []string{"*", "*.example.com", "**.example.com", "**.EXAMPLE.com.", "*.bücher.example"} {
			if errs := rule(obj{"host": h}); len(errs) != 0 {
				t.Errorf("%s: %v", h, errs)
			}
		}
		// A deny rule may name a refused range: it asks for nothing.
		if errs := rule(obj{"host": "10.0.0.0/8", "action": "deny"}); len(errs) != 0 {
			t.Errorf("deny: %v", errs)
		}
		for name, r := range map[string]obj{
			"methods on tls":    {"host": "a.org", "protocol": "tls", "methods": []any{"GET"}},
			"lower-case method": {"host": "a.org", "methods": []any{"get"}},
			"dot dot":           {"host": "a.org", "path_prefixes": []any{"/a/../b"}},
			"encoded slash":     {"host": "a.org", "path_prefixes": []any{"/a%2fb"}},
			"two time boxes":    {"host": "a.org", "during": "provision", "until_stop": true},
			"ech on ssh":        {"host": "a.org", "protocol": "ssh", "ech": "allow"},
			"unknown field":     {"host": "a.org", "bogus": 1},
			"port out of range": {"host": "a.org", "ports": []any{70000}},
			"methods on a deny": {"host": "a.org", "action": "deny", "methods": []any{"GET"}},
		} {
			if errs := rule(r); len(errs) == 0 {
				t.Errorf("%s was accepted", name)
			}
		}
	})
	t.Run("via needs isolation", func(t *testing.T) {
		if errs := decode(obj{"via": "none"}, SpecOptions{}, noPrivate); !hasError(errs, "/machines/0/egress/via", "needs isolation") {
			t.Errorf("%v", errs)
		}
	})
	t.Run("isolation refuses a private network, naming it", func(t *testing.T) {
		errs := decode(obj{"isolation": "alone"}, SpecOptions{}, nil)
		if !hasError(errs, "/machines/0/networks/1", "private_network") {
			t.Errorf("%v", errs)
		}
	})
	t.Run("the daemon's forced level", func(t *testing.T) {
		force := SpecOptions{ForceIsolation: IsolationPeers}
		if errs := decode(obj{"isolation": "none"}, force, noPrivate); !hasError(errs, "/machines/0/egress/isolation", "egress.force_isolation") {
			t.Errorf("weaker: %v", errs)
		}
		for _, e := range []obj{{"isolation": "peers"}, {"isolation": "alone"}} {
			if errs := decode(e, force, noPrivate); len(errs) != 0 {
				t.Errorf("%v: %v", e, errs)
			}
		}
		// A machine that says nothing is raised by the engine, not refused; one with a private network is refused.
		_, errs := DecodeEnvironmentSpec(edit(t, func(s obj) { noPrivate(machine(s, 0)) }), force)
		if len(errs) != 0 {
			t.Errorf("unset: %v", errs)
		}
	})
	t.Run("a launch carries it, and names its own fields", func(t *testing.T) {
		l, errs := DecodeBoxLaunch([]byte(`{"name":"x","egress":{"isolation":"alone"}}`), SpecOptions{})
		if len(errs) != 0 || l.LaunchSpec(Box{Name: "b"}).Machines[0].EffectiveIsolation() != IsolationAlone {
			t.Fatalf("%v %+v", errs, l)
		}
		_, errs = DecodeBoxLaunch([]byte(`{"name":"x","egress":{"isolation":"alone","via":"transparent"}}`), SpecOptions{})
		if !hasError(errs, "/egress/via", "needs isolation peers") {
			t.Errorf("%v", errs)
		}
	})
}

func TestEffectiveViaIsTheDefaultOfTheIsolation(t *testing.T) {
	for _, c := range []struct {
		e    *EgressSpec
		want EgressVia
		def  bool
	}{
		{nil, EgressNone, false},
		{&EgressSpec{Isolation: IsolationNone}, EgressNone, false},
		{&EgressSpec{Isolation: IsolationPeers}, EgressTransparent, true},
		{&EgressSpec{Isolation: IsolationAlone}, EgressProxy, true},
		{&EgressSpec{Isolation: IsolationPeers, Via: EgressProxy}, EgressProxy, false},
		{&EgressSpec{Isolation: IsolationPeers, Via: EgressNone}, EgressNone, false},
		{&EgressSpec{Isolation: IsolationAlone, Via: EgressNone}, EgressNone, false},
	} {
		m := MachineSpec{Egress: c.e}
		if got := m.EffectiveVia(); got != c.want || m.ViaIsDefault() != c.def {
			t.Errorf("%+v: %s (default %v), want %s (%v)", c.e, got, m.ViaIsDefault(), c.want, c.def)
		}
	}
}

func TestSSHAgentSpec(t *testing.T) {
	fp := "SHA256:" + strings.Repeat("A", 43)
	decode := func(forward bool, agent any) FieldErrors {
		_, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
			m := machine(s, 0)
			ssh := obj{"forward_agent": forward}
			if agent != nil {
				ssh["agent"] = agent
			}
			m["ssh"] = ssh
		}), SpecOptions{})
		return errs
	}
	if errs := decode(true, obj{"keys": []any{fp}, "hosts": []any{"github.com", "h SHA256:x"}, "confirm": "each", "source": "any"}); len(errs) != 0 {
		t.Errorf("a good policy: %v", errs)
	}
	if errs := decode(true, nil); len(errs) != 0 {
		t.Errorf("forwarding alone: %v", errs)
	}
	if errs := decode(false, obj{"confirm": "never"}); !hasError(errs, "/machines/0/ssh/agent", "ssh.forward_agent") {
		t.Errorf("a policy without forwarding: %v", errs)
	}
	if errs := decode(true, obj{"keys": []any{fp, "nope"}}); !hasError(errs, "/machines/0/ssh/agent/keys/1", "SHA256") {
		t.Errorf("a key that is not a fingerprint: %v", errs)
	}
	if errs := decode(true, obj{"hosts": []any{"  "}}); !hasError(errs, "/machines/0/ssh/agent/hosts/0", "host entry") {
		t.Errorf("an empty host: %v", errs)
	}
	if errs := decode(true, obj{"bogus": 1}); !hasError(errs, "/machines/0/ssh/agent/bogus", "") {
		t.Errorf("an unknown field: %v", errs)
	}
}

// A list that a field limits (`maxitems`) is refused naming the field, before its items are looked at; the Vagrantfile's Gossip remotes are one.
func TestMaxItemsRefusesALongListNamingIt(t *testing.T) {
	var remotes []GossipRemoteSpec
	for i := 0; i < MaxGossipRemotes+1; i++ {
		remotes = append(remotes, GossipRemoteSpec{Name: Name("r" + string(rune('a'+i))), URL: "https://git.example.org/r.git"})
	}
	spec := EnvironmentSpec{Machines: []MachineSpec{{Name: "web", Box: "debian/bookworm64"}}, Gossip: &EnvironmentGossipSpec{Remotes: remotes}}
	errs := ValidateSpec(spec, SpecOptions{})
	found := false
	for _, e := range errs {
		if e.Pointer == "/gossip/remotes" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a spec with %d remotes: %v", len(remotes), errs)
	}
	spec.Gossip.Remotes = remotes[:1]
	for _, e := range ValidateSpec(spec, SpecOptions{}) {
		if strings.HasPrefix(e.Pointer, "/gossip") {
			t.Errorf("one remote is refused: %v", e)
		}
	}
}

// What a project says about the rules between its machines: routed peers only, machines of the spec, a peer_default that every machine says, and allow rules only
// with peer_default deny. Each refusal names the field.
func TestPeerRulesOfASpec(t *testing.T) {
	spec := func(level PeerNetwork, def string, rules map[int][]PeerRuleRequest) EnvironmentSpec {
		var s EnvironmentSpec
		for i, n := range []Name{"web", "db", "cache"} {
			m := NewMachineSpec(n, "box/x")
			m.Egress = &EgressSpec{Isolation: IsolationPeers, PeerNetwork: level, PeerDefault: def, PeerRules: rules[i]}
			s.Machines = append(s.Machines, m)
		}
		return s
	}
	allow := PeerRuleRequest{From: "web", To: "db", Ports: []PeerPortRange{{From: 5432}}}
	deny := PeerRuleRequest{Action: "deny", From: "*", To: "db"}
	ok := ValidateSpec(spec(PeerRouted, "deny", map[int][]PeerRuleRequest{0: {allow, deny, {From: "web", To: "*", Proto: "icmp"}}}), SpecOptions{})
	if len(ok) != 0 {
		t.Errorf("a spec that is right: %v", ok)
	}
	if errs := ValidateSpec(spec(PeerRouted, "", map[int][]PeerRuleRequest{0: {deny}}), SpecOptions{}); len(errs) != 0 {
		t.Errorf("a deny rule needs no peer_default: %v", errs)
	}
	for _, c := range []struct {
		name string
		s    EnvironmentSpec
		ptr  string
		code string
		sub  string
	}{
		{"filtered", spec(PeerFiltered, "", map[int][]PeerRuleRequest{0: {deny}}), "/machines/0/egress/peer_rules", CodePeerNetworkNotRouted, "peer_network routed"},
		{"open, a default", spec(PeerOpen, "deny", nil), "/machines/0/egress/peer_default", CodePeerNetworkNotRouted, "peer_network open"},
		{"an allow rule with no default", spec(PeerRouted, "", map[int][]PeerRuleRequest{1: {allow}}), "/machines/1/egress/peer_default", "", "allows what is allowed"},
		{"a default that one machine does not say", spec(PeerRouted, "", map[int][]PeerRuleRequest{}), "", "", ""},
		{"a machine that is not one", spec(PeerRouted, "deny", map[int][]PeerRuleRequest{0: {{From: "web", To: "nobody"}}}), "/machines/0/egress/peer_rules/0/to", "", "nobody"},
		{"an address", spec(PeerRouted, "deny", map[int][]PeerRuleRequest{0: {{From: "10.99.1.2", To: "db"}}}), "/machines/0/egress/peer_rules/0/from", "", "10.99.1.2"},
		{"itself", spec(PeerRouted, "deny", map[int][]PeerRuleRequest{0: {{From: "web", To: "web"}}}), "/machines/0/egress/peer_rules/0/to", "", "itself"},
		{"ports of icmp", spec(PeerRouted, "deny", map[int][]PeerRuleRequest{0: {{From: "web", To: "db", Proto: "icmp", Ports: []PeerPortRange{{From: 1}}}}}), "/machines/0/egress/peer_rules/0/ports", "", "tcp or udp"},
		{"a range backwards", spec(PeerRouted, "deny", map[int][]PeerRuleRequest{0: {{From: "web", To: "db", Ports: []PeerPortRange{{From: 90, To: 80}}}}}), "/machines/0/egress/peer_rules/0/ports/0/to", "", "backwards"},
	} {
		if c.ptr == "" {
			continue
		}
		errs := ValidateSpec(c.s, SpecOptions{})
		if !hasError(errs, c.ptr, c.sub) {
			t.Errorf("%s: %v", c.name, errs)
			continue
		}
		for _, e := range errs {
			if e.Pointer == c.ptr && c.code != "" && e.Code != c.code {
				t.Errorf("%s: the code is %q", c.name, e.Code)
			}
		}
	}
	// the machines share one peer_default: one that says deny and one that says nothing is refused, naming the one that does not
	mixed := spec(PeerRouted, "deny", map[int][]PeerRuleRequest{0: {allow}})
	mixed.Machines[2].Egress.PeerDefault = ""
	if errs := ValidateSpec(mixed, SpecOptions{}); !hasError(errs, "/machines/2/egress/peer_default", "one peer_default") {
		t.Errorf("%v", errs)
	}
	// peer_default and rules of a machine with no isolation at all
	none := spec(PeerRouted, "", nil)
	none.Machines[1].Egress = &EgressSpec{Isolation: IsolationAlone, Via: EgressNone, PeerDefault: "deny"}
	if errs := ValidateSpec(none, SpecOptions{}); !hasError(errs, "/machines/1/egress/peer_default", "needs isolation peers") {
		t.Errorf("%v", errs)
	}
}
