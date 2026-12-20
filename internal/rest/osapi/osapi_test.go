package osapi

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	iosapi "github.com/lxc/incus-os/incus-osd/api"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/system"
)

func TestEnvelope(t *testing.T) {
	e := startEnv(t, nil)
	status, m := e.call("GET", "/os/1.0/system", "")
	if status != 200 || m["type"] != "sync" || m["status"] != "Success" || m["status_code"] != float64(200) {
		t.Fatalf("sync: %d %v", status, m)
	}
	status, m = e.call("GET", "/os/1.0/nonsense", "")
	if status != 404 || m["type"] != "error" || m["error"] != "not found" || m["error_code"] != float64(404) {
		t.Fatalf("404: %d %v", status, m)
	}
	status, m = e.call("GET", "/os/1.0/system/kernel", "")
	if status != 501 || m["type"] != "error" || m["error"] != "not implemented" || m["error_code"] != float64(501) {
		t.Fatalf("501: %d %v", status, m)
	}
}

func TestRoot(t *testing.T) {
	e := startEnv(t, nil)
	tests := []struct {
		name, method, path string
		status             int
		meta               any
	}{
		{"root through incusd", "GET", "/os/", 200, []any{"/os/1.0"}},
		{"root with a post", "POST", "/os/", 501, nil},
		{"unknown top-level path", "GET", "/os/nothing", 404, nil},
		{"unknown deeper path", "GET", "/os/1.0/applications/incus/extra/path", 404, nil},
		{"/1.0/ with trailing slash is unknown", "GET", "/os/1.0/", 404, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, m := e.call(tt.method, tt.path, "")
			if status != tt.status {
				t.Fatalf("status = %d, body %v", status, m)
			}
			if tt.meta != nil && !equalJSON(md(t, m), tt.meta) {
				t.Fatalf("metadata = %v", md(t, m))
			}
		})
	}
	// Without a proxy header the links are plain.
	w := direct(e.srv, "GET", "/")
	if !strings.Contains(w.Body.String(), `["/1.0"]`) {
		t.Fatalf("body = %s", w.Body)
	}
}

func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestRoot10(t *testing.T) {
	e := startEnv(t, nil)
	status, m := e.call("GET", "/os/1.0", "")
	if status != 200 {
		t.Fatalf("status %d", status)
	}
	env := md(t, m).(map[string]any)["environment"].(map[string]any)
	want := map[string]any{
		"hostname": "wsl-box", "machine_id": "0123456789abcdef0123456789abcdef", "os_name": "Debian GNU/Linux",
		"os_version": "13", "kernel_version": "6.6.87.2-microsoft-standard-WSL2", "system_is_ready": true,
		"uptime": float64(5000), "wei": "wei test",
	}
	if !equalJSON(env, want) {
		t.Fatalf("environment = %v", env)
	}
	for _, v := range env {
		if s, ok := v.(string); ok && strings.Contains(strings.ToLower(s), "incusos") {
			t.Fatalf("claims to be IncusOS: %v", env)
		}
	}
}

func TestProxyPrefixHandling(t *testing.T) {
	e := startEnv(t, nil)
	tests := []struct {
		name   string
		hdr    []string
		status int
		link   string // expected first link of /1.0/applications
	}{
		{"as incusd sends it", []string{"X-IncusOS-Proxy", "/os"}, 200, "/os/1.0/applications/incus"},
		{"no proxy", nil, 200, "/1.0/applications/incus"},
		{"nested prefix", []string{"X-IncusOS-Proxy", "/a/b-c_d.e"}, 200, "/a/b-c_d.e/1.0/applications/incus"},
		{"client's copy first, incusd's last wins", []string{"X-IncusOS-Proxy", "/evil", "X-IncusOS-Proxy", "/os"}, 200, "/os/1.0/applications/incus"},
		{"authority smuggling", []string{"X-IncusOS-Proxy", "//evil.example"}, 400, ""},
		{"scheme", []string{"X-IncusOS-Proxy", "http://evil.example"}, 400, ""},
		{"dot dot", []string{"X-IncusOS-Proxy", "/os/../x"}, 400, ""},
		{"dot segment", []string{"X-IncusOS-Proxy", "/./os"}, 400, ""},
		{"relative", []string{"X-IncusOS-Proxy", "os"}, 400, ""},
		{"query", []string{"X-IncusOS-Proxy", "/os?x=1"}, 400, ""},
		{"fragment", []string{"X-IncusOS-Proxy", "/os#x"}, 400, ""},
		{"percent", []string{"X-IncusOS-Proxy", "/os%2f.."}, 400, ""},
		{"space", []string{"X-IncusOS-Proxy", "/o s"}, 400, ""},
		{"backslash", []string{"X-IncusOS-Proxy", `/os\x`}, 400, ""},
		{"trailing slash", []string{"X-IncusOS-Proxy", "/os/"}, 400, ""},
		{"too long", []string{"X-IncusOS-Proxy", "/" + strings.Repeat("a", 70)}, 400, ""},
		{"control character", []string{"X-IncusOS-Proxy", "/os\x01"}, 400, ""},
		{"evil last value", []string{"X-IncusOS-Proxy", "/os", "X-IncusOS-Proxy", "//evil"}, 400, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := direct(e.srv, "GET", "/1.0/applications", tt.hdr...)
			if w.Code != tt.status {
				t.Fatalf("status = %d, body %s", w.Code, w.Body)
			}
			var m map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &m)
			if tt.status != 200 {
				if m["type"] != "error" || !strings.Contains(m["error"].(string), "X-IncusOS-Proxy") {
					t.Fatalf("body = %v", m)
				}
				return
			}
			if got := m["metadata"].([]any); len(got) != 1 || got[0] != tt.link {
				t.Fatalf("links = %v, want %s", got, tt.link)
			}
		})
	}
	for _, p := range []string{"", "/os", "/a/b"} {
		if !ValidPrefix(p) {
			t.Errorf("ValidPrefix(%q) = false", p)
		}
	}
}

// Every route upstream has but this package doesn't implement must say 501,
// and everything else 404. This pins the implemented set.
func TestEveryUpstreamRouteIsAccountedFor(t *testing.T) {
	e := startEnv(t, nil)
	implemented := map[string][]string{ // pattern -> methods that are served
		"/1.0":                                   {"GET"},
		"/1.0/applications":                      {"GET"},
		"/1.0/applications/{name}":               {"GET", "PUT"},
		"/1.0/applications/{name}/:check-update": {"POST"},
		"/1.0/applications/{name}/:restart":      {"POST"},
		"/1.0/applications/{name}/:start":        {"POST"},
		"/1.0/applications/{name}/:stop":         {"POST"},
		"/1.0/debug":                             {"GET"},
		"/1.0/debug/log":                         {"GET"},
		"/1.0/debug/processes":                   {"GET"},
		"/1.0/licenses":                          {"GET"},
		"/1.0/licenses/{name}":                   {"GET"},
		"/1.0/services":                          {"GET"},
		"/1.0/services/{name}":                   {"GET"},
		"/1.0/system":                            {"GET"},
		"/1.0/system/:poweroff":                  {"POST"},
		"/1.0/system/network":                    {"GET"},
		"/1.0/system/resources":                  {"GET"},
		"/1.0/system/security":                   {"GET"},
		"/1.0/system/storage":                    {"GET"},
		"/1.0/system/update":                     {"GET"},
		"/1.0/system/update/:check":              {"POST"},
	}
	for _, p := range upstreamPatterns {
		path := strings.NewReplacer("{name}", "incus").Replace(p)
		if strings.Contains(p, "/services/{name}") {
			path = strings.Replace(p, "{name}", "ovn", 1)
		}
		if strings.Contains(p, "/licenses/{name}") {
			path = strings.Replace(p, "{name}", "debian:incus", 1)
		}
		for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			w := direct(e.srv, method, path, "X-IncusOS-Proxy", "/os")
			served := slices.Contains(implemented[p], method)
			if !served && w.Code != 501 {
				t.Errorf("%s %s = %d, want 501", method, p, w.Code)
			}
			if served && w.Code == 501 {
				t.Errorf("%s %s answers 501 but is meant to be implemented", method, p)
			}
		}
	}
	// A new upstream path nobody listed is 404, never 501.
	for _, p := range []string{"/1.0/system/telepathy", "/2.0", "/internal/other", "/metrics", "/1.0/applications/incus/:levitate"} {
		if w := direct(e.srv, "GET", p); w.Code != 404 {
			t.Errorf("GET %s = %d, want 404", p, w.Code)
		}
	}
}

func TestApplications(t *testing.T) {
	e := startEnv(t, nil)
	tests := []struct {
		name, method, path string
		status             int
		check              func(t *testing.T, meta any)
	}{
		{"list", "GET", "/os/1.0/applications", 200, func(t *testing.T, m any) {
			if !equalJSON(m, []string{"/os/1.0/applications/incus"}) {
				t.Fatalf("%v", m)
			}
		}},
		{"show", "GET", "/os/1.0/applications/incus", 200, func(t *testing.T, m any) {
			var app iosapi.ApplicationIncus
			b, _ := json.Marshal(m)
			if err := json.Unmarshal(b, &app); err != nil || !app.State.IsPrimary || app.State.FriendlyVersion != "7.7" {
				t.Fatalf("%s %v", b, err)
			}
		}},
		{"unknown application", "GET", "/os/1.0/applications/openfga", 404, nil},
		{"unknown application action", "POST", "/os/1.0/applications/openfga/:restart", 404, nil},
		{"add application is unsupported", "POST", "/os/1.0/applications", 501, nil},
		{"unsupported action", "POST", "/os/1.0/applications/incus/:factory-reset", 501, nil},
		{"restart with GET", "GET", "/os/1.0/applications/incus/:restart", 501, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, m := e.call(tt.method, tt.path, "")
			if status != tt.status {
				t.Fatalf("status = %d, body %v", status, m)
			}
			if tt.check != nil {
				tt.check(t, md(t, m))
			}
		})
	}

	t.Run("not installed", func(t *testing.T) {
		e := startEnv(t, nil)
		e.app.installed = false
		if _, m := e.call("GET", "/os/1.0/applications", ""); !equalJSON(md(t, m), []string{}) {
			t.Fatalf("list = %v", md(t, m))
		}
		for _, p := range []string{"/os/1.0/applications/incus", "/os/1.0/applications/incus/:start", "/os/1.0/applications/incus/:restart"} {
			method := "GET"
			if strings.Contains(p, ":") {
				method = "POST"
			}
			if status, _ := e.call(method, p, ""); status != 404 {
				t.Errorf("%s = %d", p, status)
			}
		}
	})

	t.Run("get fails", func(t *testing.T) {
		e := startEnv(t, nil)
		e.app.getErr = http.ErrAbortHandler
		if status, m := e.call("GET", "/os/1.0/applications/incus", ""); status != 500 || m["type"] != "error" {
			t.Fatalf("%d %v", status, m)
		}
	})
}

// The reply must be written before the restart happens, because the request
// arrives through the Incus server being restarted.
func TestReplyFirstThenAct(t *testing.T) {
	tests := []struct {
		name, method, path, body string
		event                    string
	}{
		{"restart", "POST", "/os/1.0/applications/incus/:restart", "", "restart"},
		{"check-update", "POST", "/os/1.0/applications/incus/:check-update", "", "check-update"},
		{"config", "PUT", "/os/1.0/applications/incus", `{"config":{"pin_current_versions":true}}`, "update-config:pin"},
		{"config unpin", "PUT", "/os/1.0/applications/incus", `{"config":{"pin_current_versions":false}}`, "update-config:unpin"},
		{"update check", "POST", "/os/1.0/system/update/:check", `{"os_only":true}`, "check-update"},
		{"poweroff", "POST", "/os/1.0/system/:poweroff", ``, "poweroff"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := startEnv(t, nil)
			events := e.app.events
			if tt.event == "poweroff" {
				events = e.power.events
			}
			status, m := e.call(tt.method, tt.path, tt.body)
			if status != 200 || m["type"] != "sync" {
				t.Fatalf("%d %v", status, m)
			}
			<-e.clock.seen // the deferred action is waiting on its delay
			none(t, events)
			e.clock.fire()
			if got := recv(t, events); got != tt.event {
				t.Fatalf("event = %q", got)
			}
		})
	}
}

func TestApplicationStartIsSynchronous(t *testing.T) {
	e := startEnv(t, nil)
	if status, _ := e.call("POST", "/os/1.0/applications/incus/:start", ""); status != 200 {
		t.Fatalf("status %d", status)
	}
	if got := recv(t, e.app.events); got != "start" {
		t.Fatal(got)
	}
	e.app.startErr = http.ErrAbortHandler
	if status, m := e.call("POST", "/os/1.0/applications/incus/:start", ""); status != 500 || m["type"] != "error" {
		t.Fatalf("%d %v", status, m)
	}
}

func TestStopPrimaryIsRefused(t *testing.T) {
	e := startEnv(t, nil)
	status, m := e.call("POST", "/os/1.0/applications/incus/:stop", "")
	if status != 400 || !strings.Contains(m["error"].(string), "fallback listener") {
		t.Fatalf("%d %v", status, m)
	}
	none(t, e.app.events)
}

func TestApplicationPutValidation(t *testing.T) {
	tests := []struct {
		name, body string
		status     int
		msg        string
	}{
		{"unsupported logging", `{"config":{"logging":{"debug":true}}}`, 400, "logging.debug"},
		{"unsupported lxcfs", `{"config":{"lxcfs":{"cpu_shares":true,"load_average":true}}}`, 400, "lxcfs.cpu_shares, lxcfs.load_average"},
		{"malformed", `{`, 400, "invalid request body"},
		{"wrong type", `{"config":"x"}`, 400, "invalid config"},
		{"typo in a key must not unpin", `{"config":{"pin_current_version":true}}`, 400, "unknown field"},
		{"empty body must not unpin", ``, 400, "invalid request body"},
		{"no config", `{"state":{}}`, 400, "config is required"},
		{"the whole object as edit returns it", `{"state":{"is_primary":true,"version":"x"},"config":{"pin_current_versions":false,"logging":{"debug":false,"verbose":false},"lxcfs":{"cpu_shares":false,"load_average":false}}}`, 200, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := startEnv(t, nil)
			status, m := e.call("PUT", "/os/1.0/applications/incus", tt.body)
			if status != tt.status || (tt.msg != "" && !strings.Contains(m["error"].(string), tt.msg)) {
				t.Fatalf("%d %v", status, m)
			}
			if tt.status != 200 {
				select {
				case <-e.clock.seen:
					t.Fatal("rejected request still scheduled an action")
				case <-time.After(20 * time.Millisecond):
				}
			}
		})
	}
}

func TestServices(t *testing.T) {
	e := startEnv(t, nil)
	_, m := e.call("GET", "/os/1.0/services", "")
	want := []string{"/os/1.0/services/ceph", "/os/1.0/services/iscsi", "/os/1.0/services/lvm", "/os/1.0/services/ovn"}
	if !equalJSON(md(t, m), want) {
		t.Fatalf("services = %v", md(t, m))
	}
	for _, name := range []string{"ceph", "iscsi", "lvm", "ovn"} {
		status, m := e.call("GET", "/os/1.0/services/"+name, "")
		if status != 200 {
			t.Fatalf("%s: %d", name, status)
		}
		meta := md(t, m).(map[string]any)
		cfg := meta["config"].(map[string]any)
		// incusd reads exactly config.enabled
		if enabled, ok := cfg["enabled"].(bool); !ok || enabled {
			t.Fatalf("%s config = %v", name, cfg)
		}
	}
	if status, _ := e.call("GET", "/os/1.0/services/tailscale", ""); status != 404 {
		t.Fatalf("unsupported service: %d", status)
	}
	for _, c := range [][2]string{{"PUT", "/os/1.0/services/ovn"}, {"POST", "/os/1.0/services/ovn/:action"}, {"POST", "/os/1.0/services/ovn/:reset"}, {"PUT", "/os/1.0/services/ceph"}} {
		if status, _ := e.call(c[0], c[1], `{"config":{"enabled":true}}`); status != 501 {
			t.Errorf("%s %s = %d, want 501", c[0], c[1], status)
		}
	}
}

func TestSystemEndpoints(t *testing.T) {
	e := startEnv(t, nil)
	_, m := e.call("GET", "/os/1.0/system", "")
	if !equalJSON(md(t, m), []string{"/os/1.0/system/network", "/os/1.0/system/resources", "/os/1.0/system/security", "/os/1.0/system/storage", "/os/1.0/system/update"}) {
		t.Fatalf("system = %v", md(t, m))
	}

	t.Run("network", func(t *testing.T) {
		_, m := e.call("GET", "/os/1.0/system/network", "")
		var n iosapi.SystemNetwork
		b, _ := json.Marshal(md(t, m))
		if err := json.Unmarshal(b, &n); err != nil {
			t.Fatal(err)
		}
		if got := n.State.GetInterfaceNamesByRole("instances"); !slices.Contains(got, "eth0") || !slices.Contains(got, "incusbr0") {
			t.Fatalf("instances = %v: `incus network list` would miss them", got)
		}
		if n.State.Interfaces["eth0"].Hwaddr != "00:15:5d:01:02:03" {
			t.Fatalf("eth0 = %+v", n.State.Interfaces["eth0"])
		}
	})
	t.Run("network answers 200 even when the host can't be read", func(t *testing.T) {
		e := startEnv(t, func(o *Options) {
			o.Host = system.New(system.Options{Root: t.TempDir(), Runner: &recRunner{}, Net: failNet{}})
		})
		status, m := e.call("GET", "/os/1.0/system/network", "")
		if status != 200 || m["type"] != "sync" {
			t.Fatalf("%d %v", status, m)
		}
		var n iosapi.SystemNetwork
		b, _ := json.Marshal(md(t, m))
		if err := json.Unmarshal(b, &n); err != nil || n.State.Interfaces == nil || n.Config == nil {
			t.Fatalf("network = %s (%v)", b, err)
		}
	})
	t.Run("security is truthful", func(t *testing.T) {
		_, m := e.call("GET", "/os/1.0/system/security", "")
		st := md(t, m).(map[string]any)["state"].(map[string]any)
		if st["system_state_is_trusted"] != false || st["secure_boot_enabled"] != false || st["tpm_status"] != "none" ||
			!strings.Contains(st["system_state_status"].(string), "not trusted") {
			t.Fatalf("state = %v", st)
		}
	})
	t.Run("storage", func(t *testing.T) {
		_, m := e.call("GET", "/os/1.0/system/storage", "")
		st := md(t, m).(map[string]any)["state"].(map[string]any)
		drives := st["drives"].([]any)
		if len(drives) != 1 || drives[0].(map[string]any)["id"] != "sda" {
			t.Fatalf("drives = %v", drives)
		}
		if st["root_partition"].(map[string]any)["size_in_bytes"].(float64) <= 0 {
			t.Fatalf("root = %v", st["root_partition"])
		}
	})
	t.Run("resources", func(t *testing.T) {
		_, m := e.call("GET", "/os/1.0/system/resources", "")
		if cpu := md(t, m).(map[string]any)["cpu"].(map[string]any); cpu["total"] != float64(4) {
			t.Fatalf("cpu = %v", cpu)
		}
	})
	t.Run("resources failure is a 500", func(t *testing.T) {
		e := startEnv(t, func(o *Options) { o.Host = brokenHost{o.Host} })
		if status, m := e.call("GET", "/os/1.0/system/resources", ""); status != 500 || m["type"] != "error" {
			t.Fatalf("%d %v", status, m)
		}
	})
	t.Run("update", func(t *testing.T) {
		e.app.checked = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		e.app.note = "update available: 1:7.8-1 (installed 1:7.7-1)"
		_, m := e.call("GET", "/os/1.0/system/update", "")
		meta := md(t, m).(map[string]any)
		st := meta["state"].(map[string]any)
		if st["status"] != e.app.note || st["needs_reboot"] != false || !strings.HasPrefix(st["last_check"].(string), "2026-12-15T10:00:00") ||
			meta["config"].(map[string]any)["check_frequency"] != "never" {
			t.Fatalf("update = %v", meta)
		}
	})
	t.Run("writes are unsupported", func(t *testing.T) {
		for _, p := range []string{"network", "security", "storage", "update", "resources"} {
			if status, _ := e.call("PUT", "/os/1.0/system/"+p, `{}`); status != 501 {
				t.Errorf("PUT %s = %d", p, status)
			}
		}
	})
}

// brokenHost fails resources and returns a Network built from nothing.
type brokenHost struct{ Host }

func (brokenHost) Resources() (*incusapi.Resources, error) { return nil, http.ErrAbortHandler }

// failNet is a host whose interfaces can't be listed at all.
type failNet struct{}

func (failNet) Interfaces() ([]net.Interface, error) {
	return nil, errors.New("netlink: operation not permitted")
}
func (failNet) Addrs(net.Interface) ([]net.Addr, error) { return nil, errors.New("unreachable") }
