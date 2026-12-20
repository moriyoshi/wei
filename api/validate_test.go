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
