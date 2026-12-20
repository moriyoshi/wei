package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name    string
		in      string
		want    Config
		wantErr string
	}{
		{name: "empty file gives defaults", in: "", want: Default()},
		{name: "comment only", in: "# nothing\n", want: Default()},
		{
			name: "wsl package",
			in:   "incusos_api: true\nbootstrap: true\nstorage:\n  pool: local\n  path: /var/lib/wei-storage/pool\nforward_address: 127.0.0.1\nui:\n  listen: 127.0.0.1:8460\n",
			want: Config{IncusOSAPI: true, Bootstrap: true, Storage: Storage{Pool: "local", Path: "/var/lib/wei-storage/pool"}, ForwardAddress: "127.0.0.1", UI: UI{Listen: "127.0.0.1:8460"}},
		},
		{
			name: "explicit empty listen turns the UI off",
			in:   "ui:\n  listen: \"\"\n",
			want: Config{ForwardAddress: "127.0.0.1"},
		},
		{name: "ipv6 loopback", in: "ui:\n  listen: \"[::1]:9000\"\n", want: Config{ForwardAddress: "127.0.0.1", UI: UI{Listen: "[::1]:9000"}}},
		{name: "port zero lets the OS choose", in: "ui:\n  listen: 127.0.0.1:0\n", want: Config{ForwardAddress: "127.0.0.1", UI: UI{Listen: "127.0.0.1:0"}}},
		{name: "tailscale on", in: "tailscale:\n  enabled: true\n", want: Config{ForwardAddress: "127.0.0.1", UI: UI{Listen: "127.0.0.1:8460"}, Tailscale: Tailscale{Enabled: &yes}}},
		{name: "tailscale forced off", in: "tailscale:\n  enabled: false\n", want: Config{ForwardAddress: "127.0.0.1", UI: UI{Listen: "127.0.0.1:8460"}, Tailscale: Tailscale{Enabled: &no}}},
		{name: "tailscale unmanaged service", in: "tailscale:\n  manage_service: false\n", want: Config{ForwardAddress: "127.0.0.1", UI: UI{Listen: "127.0.0.1:8460"}, Tailscale: Tailscale{ManageService: &no}}},
		{name: "tailscale key file", in: "tailscale:\n  authkey_file: /root/key\n", want: Config{ForwardAddress: "127.0.0.1", UI: UI{Listen: "127.0.0.1:8460"}, Tailscale: Tailscale{AuthKeyFile: "/root/key"}}},
		{name: "tailscale unknown key", in: "tailscale:\n  enable: true\n", wantErr: "enable"},
		{name: "tailscale control url belongs to the program", in: "tailscale:\n  control_url: http://x\n", wantErr: "control_url"},
		{name: "tailscale relative key file", in: "tailscale:\n  authkey_file: key\n", wantErr: "tailscale.authkey_file"},
		{name: "unknown top-level key", in: "bootstrapp: true\n", wantErr: "bootstrapp"},
		{name: "unknown nested key", in: "ui:\n  port: 1\n", wantErr: "port"},
		{name: "wrong type", in: "bootstrap: maybe\n", wantErr: "into bool"},
		{name: "two documents", in: "bootstrap: true\n---\nbootstrap: false\n", wantErr: "more than one"},
		{name: "not yaml", in: "a: [\n", wantErr: "invalid config"},
		{name: "non-loopback listen", in: "ui:\n  listen: 0.0.0.0:8460\n", wantErr: "ui.listen"},
		{name: "lan listen", in: "ui:\n  listen: 192.168.1.5:8460\n", wantErr: "loopback"},
		{name: "hostname listen", in: "ui:\n  listen: localhost:8460\n", wantErr: "not an IP"},
		{name: "missing port", in: "ui:\n  listen: 127.0.0.1\n", wantErr: "IP:port"},
		{name: "bad port", in: "ui:\n  listen: 127.0.0.1:70000\n", wantErr: "port"},
		{name: "bad forward address", in: "forward_address: nope\n", wantErr: "forward_address"},
		{name: "bootstrap needs a path", in: "bootstrap: true\n", wantErr: "storage.path"},
		{name: "relative path", in: "storage:\n  path: pool\n", wantErr: "absolute"},
		{name: "bad pool", in: "storage:\n  pool: \"../x\"\n", wantErr: "storage.pool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse([]byte(tt.in))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	c := Config{ForwardAddress: "x", UI: UI{Listen: "8.8.8.8:1"}, Storage: Storage{Pool: "a/b"}}
	err := c.Validate()
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"storage.pool", "forward_address", "ui.listen"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	got, err := Load(filepath.Join(dir, "missing.yaml"))
	if err != nil || !reflect.DeepEqual(got, Default()) {
		t.Fatalf("missing file: %+v, %v", got, err)
	}
	p := filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(p, []byte("bootstrap: true\nstorage:\n  path: /srv/pool\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = Load(p)
	if err != nil || !got.Bootstrap || got.UI.Listen != "127.0.0.1:8460" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if err := os.WriteFile(p, []byte("nope: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("error should name the file: %v", err)
	}
}

func TestTerminalLimits(t *testing.T) {
	c, err := Parse([]byte("ui:\n  terminals:\n    detach_minutes: 30\n    max: 12\n    max_per_machine: 6\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.UI.Terminals; got != (Terminals{DetachMinutes: 30, Max: 12, MaxPerMachine: 6}) || c.UI.Listen == "" {
		t.Fatalf("%+v", c.UI)
	}
	for in, want := range map[string]string{
		"ui:\n  terminals:\n    detach_minutes: -1\n":  "ui.terminals.detach_minutes",
		"ui:\n  terminals:\n    max: 1000\n":           "ui.terminals.max",
		"ui:\n  terminals:\n    max_per_machine: 99\n": "ui.terminals.max_per_machine",
		"ui:\n  terminals:\n    detach: 5\n":           "field detach not found",
	} {
		if _, err := Parse([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestMetricsSettings(t *testing.T) {
	c, err := Parse([]byte("metrics:\n  disabled: true\n  interval_seconds: 30\n"))
	if err != nil || !c.Metrics.Disabled || c.Metrics.IntervalSeconds != 30 {
		t.Fatalf("%+v %v", c.Metrics, err)
	}
	if c, err := Parse(nil); err != nil || c.Metrics.Disabled || c.Metrics.IntervalSeconds != 0 {
		t.Fatalf("the default: %+v %v", c.Metrics, err)
	}
	for _, bad := range []string{"4", "301", "-1"} {
		if _, err := Parse([]byte("metrics:\n  interval_seconds: " + bad + "\n")); err == nil || !strings.Contains(err.Error(), "metrics.interval_seconds") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestLogsSettings(t *testing.T) {
	c, err := Parse([]byte("logs:\n  store: memory\n  retention_hours: 24\n  max_mib: 64\n"))
	if err != nil || c.Logs.Store != "memory" || c.Logs.RetentionHours != 24 || c.Logs.MaxMiB != 64 {
		t.Fatalf("%+v %v", c.Logs, err)
	}
	if c, err := Parse(nil); err != nil || c.Logs.Kind() != "auto" {
		t.Fatalf("the default is auto: %+v %v", c.Logs, err)
	}
	for _, kind := range []string{"auto", "remote", "off", "memory", `""`} {
		c, err := Parse([]byte("logs:\n  store: " + kind + "\n"))
		want := strings.Trim(kind, `"`)
		if want == "" {
			want = "auto"
		}
		if err != nil || c.Logs.Kind() != want {
			t.Errorf("store %s: %q %v", kind, c.Logs.Kind(), err)
		}
	}
	for _, bad := range []string{"store: sqlite", "store: Auto", "store: on", "store: auto\n  memory_scan_budget: 5", "retention_hours: -1", "retention_hours: 9000", "max_mib: 4", "max_mib: 9999999"} {
		_, err := Parse([]byte("logs:\n  " + bad + "\n"))
		if err == nil || !strings.Contains(err.Error(), "logs.") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestLogsSocketAndTheRemoteStore(t *testing.T) {
	c, err := Parse([]byte("logs:\n  store: remote\n  socket: /run/x/logd.sock\n"))
	if err != nil || c.Logs.Store != "remote" || c.Logs.Socket != "/run/x/logd.sock" {
		t.Fatalf("%+v %v", c.Logs, err)
	}
	if _, err := Parse([]byte("logs:\n  store: remote\n  socket: logd.sock\n")); err == nil || !strings.Contains(err.Error(), "logs.socket") {
		t.Errorf("a relative socket: %v", err)
	}
}

func TestTailscaleLock(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		in   Tailscale
		lock string
		mgmt bool
	}{{Tailscale{}, "", true}, {Tailscale{Enabled: &yes}, "on", true}, {Tailscale{Enabled: &no}, "off", true}, {Tailscale{ManageService: &no}, "", false}} {
		if c.in.Lock() != c.lock || c.in.Manages() != c.mgmt {
			t.Errorf("%+v: lock %q manages %v", c.in, c.in.Lock(), c.in.Manages())
		}
	}
}

func TestAgentAutoUpdateSetting(t *testing.T) {
	if c, err := Parse(nil); err != nil || !c.Agent.AutoUpdates() {
		t.Fatalf("the default is on: %+v %v", c.Agent, err)
	}
	if c, err := Parse([]byte("agent:\n  auto_update: false\n")); err != nil || c.Agent.AutoUpdates() {
		t.Fatalf("%+v %v", c.Agent, err)
	}
	if c, err := Parse([]byte("agent:\n  auto_update: true\n")); err != nil || !c.Agent.AutoUpdates() {
		t.Fatalf("%+v %v", c.Agent, err)
	}
	// An unknown key under agent is refused, naming it.
	if _, err := Parse([]byte("agent:\n  auto_updates: false\n")); err == nil || !strings.Contains(err.Error(), "auto_updates") {
		t.Fatalf("%v", err)
	}
	if _, err := Parse([]byte("agent:\n  auto_update: sometimes\n")); err == nil {
		t.Fatal("a value that is not a boolean was taken")
	}
}

func TestAgentUpdateOverNetworkIsOnByDefault(t *testing.T) {
	if c, err := Parse(nil); err != nil || !c.Agent.UpdatesOverNetwork() {
		t.Fatalf("%+v %v", c.Agent, err)
	}
	if c, err := Parse([]byte("agent:\n  update_over_network: false\n")); err != nil || c.Agent.UpdatesOverNetwork() {
		t.Fatalf("%+v %v", c.Agent, err)
	}
}
