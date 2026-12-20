package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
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
		{name: "tailscale funnel forbidden", in: "tailscale:\n  funnel: forbid\n", want: Config{ForwardAddress: "127.0.0.1", UI: UI{Listen: "127.0.0.1:8460"}, Tailscale: Tailscale{Funnel: "forbid"}}},
		{name: "tailscale funnel allowed", in: "tailscale:\n  funnel: allow\n", want: Config{ForwardAddress: "127.0.0.1", UI: UI{Listen: "127.0.0.1:8460"}, Tailscale: Tailscale{Funnel: "allow"}}},
		{name: "tailscale funnel is not a switch word", in: "tailscale:\n  funnel: off\n", wantErr: "tailscale.funnel"},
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
	if c, err := Parse(nil); err != nil || c.Logs.Kind() != "plugin" {
		t.Fatalf("the default is plugin: %+v %v", c.Logs, err)
	}
	for _, kind := range []string{"plugin", "off", "memory", `""`} {
		c, err := Parse([]byte("logs:\n  store: " + kind + "\n"))
		want := strings.Trim(kind, `"`)
		if want == "" {
			want = "plugin"
		}
		if err != nil || c.Logs.Kind() != want {
			t.Errorf("store %s: %q %v", kind, c.Logs.Kind(), err)
		}
	}
	for _, bad := range []string{"store: sqlite", "store: Auto", "store: auto", "store: remote", "store: on", "store: plugin\n  memory_scan_budget: 5", "retention_hours: -1", "retention_hours: 9000", "max_mib: 4", "max_mib: 9999999"} {
		_, err := Parse([]byte("logs:\n  " + bad + "\n"))
		if err == nil || !strings.Contains(err.Error(), "logs.") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestChangeLogSettings(t *testing.T) {
	c, err := Parse([]byte("changes:\n  file_mib: 2\n  files: 7\n"))
	if err != nil || c.Changes.FileMiB != 2 || c.Changes.Files != 7 {
		t.Fatalf("%+v %v", c.Changes, err)
	}
	for _, bad := range []string{"file_mib: -1", "file_mib: 2000", "files: -1", "files: 65", "size: 5"} {
		_, err := Parse([]byte("changes:\n  " + bad + "\n"))
		if err == nil || !strings.Contains(err.Error(), "changes.") && !strings.Contains(err.Error(), "size") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestLogsStoreKinds(t *testing.T) {
	if c, err := Parse([]byte("logs:\n  store: plugin\n")); err != nil || c.Logs.Kind() != "plugin" {
		t.Fatalf("plugin: %+v %v", c.Logs, err)
	}
	if c, err := Parse(nil); err != nil || c.Logs.Kind() != "plugin" {
		t.Fatalf("the default is %q %v", c.Logs.Kind(), err)
	}
	// What the wei-logs package had is gone: the setting names what is refused.
	for _, bad := range []string{"store: auto", "store: remote", "socket: /run/x/logd.sock"} {
		if _, err := Parse([]byte("logs:\n  " + bad + "\n")); err == nil || !strings.Contains(err.Error(), "logs") && !strings.Contains(err.Error(), "socket") {
			t.Errorf("%s: %v", bad, err)
		}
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

func TestEgressSettings(t *testing.T) {
	c, err := Parse([]byte("egress:\n  force_isolation: peers\n  isolate_socket: /run/x/iso.sock\n"))
	if err != nil || c.Egress.Level() != "peers" || c.Egress.Socket() != "/run/x/iso.sock" {
		t.Fatalf("%+v %v", c.Egress, err)
	}
	c, err = Parse([]byte(""))
	if err != nil || c.Egress.Level() != "none" || c.Egress.Socket() != DefaultIsolateSocket {
		t.Fatalf("defaults: %+v %v", c.Egress, err)
	}
	// open peers are allowed unless the file says no (a bool: a word is refused by the decoder)
	for in, want := range map[string]bool{"": true, "egress:\n  allow_open_peers: true\n": true, "egress:\n  allow_open_peers: false\n": false} {
		if c, err := Parse([]byte(in)); err != nil || c.Egress.OpenPeersAllowed() != want {
			t.Errorf("%q: %v %v", in, c.Egress.OpenPeersAllowed(), err)
		}
	}
	if _, err := Parse([]byte("egress:\n  allow_open_peers: maybe\n")); err == nil {
		t.Error("allow_open_peers: maybe was taken")
	}
	for in, want := range map[string]string{
		"egress:\n  force_isolation: tight\n":                                       "egress.force_isolation",
		"egress:\n  isolate_socket: x.sock\n":                                       "egress.isolate_socket",
		"egress:\n  force: peers\n":                                                 "force",
		"egress:\n  enable: true\n":                                                 "enable",
		"egress:\n  allow_via: [teleport]\n":                                        "egress.allow_via",
		"egress:\n  transparent_port: 80\n":                                         "egress.transparent_port",
		"egress:\n  transparent_dns_port: 70000\n":                                  "egress.transparent_dns_port",
		"egress:\n  transparent_port: 4000\n  transparent_dns_port: 4000\n":         "egress.transparent_port",
		"egress:\n  spec_rules: trust\n":                                            "egress.spec_rules",
		"egress:\n  hold_seconds: 1\n":                                              "egress.hold_seconds",
		"egress:\n  once_seconds: 5\n":                                              "egress.once_seconds",
		"egress:\n  inspect_wait_seconds: -1\n":                                     "egress.inspect_wait_seconds",
		"egress:\n  inspect_wait_seconds: 301\n":                                    "egress.inspect_wait_seconds",
		"egress:\n  cap:\n    allow: [\"not a name\"]\n":                            "egress.cap.allow",
		"egress:\n  cap:\n    ports: [70000]\n":                                     "egress.cap.ports",
		"egress:\n  cap:\n    allow: [\"a*.example.com\"]\n":                        "egress.cap.allow",
		"egress:\n  cap:\n    allow: [\"**\"]\n":                                    "egress.cap.allow",
		"egress:\n  cap:\n    deny: [\"x.*.example.com\"]\n":                        "egress.cap.deny",
		"egress:\n  cap:\n    deny: [\"***.example.com\"]\n":                        "egress.cap.deny",
		"egress:\n  cap:\n    deny: [\"**.\"]\n":                                    "egress.cap.deny",
		"egress:\n  limits:\n    connections_total: -1\n":                           "egress.limits.connections_total",
		"egress:\n  limits:\n    bytes_per_second: 100\n":                           "egress.limits.bytes_per_second",
		"egress:\n  limits:\n    bytes_per_second: -1\n":                            "egress.limits.bytes_per_second",
		"egress:\n  dns:\n    gate: open\n":                                         "egress.dns.gate",
		"egress:\n  dns:\n    gates: strict\n":                                      "gates",
		"egress:\n  dns:\n    limits:\n      unmatched_names_per_minute: -2\n":      "egress.dns.limits.unmatched_names_per_minute",
		"egress:\n  dns:\n    limits:\n      long_label_names_per_minute: 100001\n": "egress.dns.limits.long_label_names_per_minute",
		"egress:\n  dns:\n    limits:\n      names: 5\n":                            "names",
	} {
		if _, err := Parse([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}

func TestEgressTransparentSettings(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := c.Egress.TransparentPorts(); a != DefaultTransparentPort || b != DefaultTransparentDNSPort {
		t.Errorf("%d %d", a, b)
	}
	if v := c.Egress.Via(); len(v) != 2 || v[0] != "proxy" || v[1] != "transparent" {
		t.Errorf("by default both ways out are allowed: %v", v)
	}
	c, err = Parse([]byte("egress:\n  allow_via: [transparent]\n  transparent_port: 4000\n  transparent_dns_port: 4001\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := c.Egress.TransparentPorts(); a != 4000 || b != 4001 || len(c.Egress.Via()) != 1 {
		t.Errorf("%d %d %v", a, b, c.Egress.Via())
	}
}

func TestEgressWaysOutSettings(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil || !c.Egress.On() || !c.Egress.AsksPerson() {
		t.Fatalf("defaults: %+v %v", c.Egress, err)
	}
	c, err = Parse([]byte("egress:\n  enabled: false\n  ask: false\n  hold_seconds: 30\n  once_seconds: 60\n  spec_rules: propose\n  allow_via: [proxy]\n  cap:\n    allow: [\"*.example.org\", 8.8.8.0/24]\n    deny: [bad.example.org]\n    ports: [80, 443]\n    max_rules_per_env: 10\n  limits:\n    connections_per_machine: 5\n"))
	if err != nil || c.Egress.On() || c.Egress.AsksPerson() || c.Egress.HoldSeconds != 30 || c.Egress.Cap.MaxRulesPerEnv != 10 || len(c.Egress.Cap.Allow) != 2 {
		t.Fatalf("%+v %v", c.Egress, err)
	}
}

func TestEgressByteRateAndDNSGate(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil || c.Egress.Limits.BytesPerSecond != 0 || c.Egress.DNSGateOrDefault() != DNSGateStrict {
		t.Fatalf("defaults: %+v %v", c.Egress, err)
	}
	c, err = Parse([]byte("egress:\n  limits:\n    bytes_per_second: 10000000\n  dns:\n    gate: connect\n"))
	if err != nil || c.Egress.Limits.BytesPerSecond != 10000000 || c.Egress.DNSGateOrDefault() != DNSGateConnect {
		t.Fatalf("%+v %v", c.Egress, err)
	}
}

func TestEgressDNSLimits(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil || c.Egress.DNS.Limits != (EgressDNSLimits{}) {
		t.Fatalf("defaults are zero, and the service fills them in: %+v %v", c.Egress.DNS, err)
	}
	c, err = Parse([]byte("egress:\n  dns:\n    gate: connect\n    limits:\n      unmatched_names_per_minute: 300\n      long_label_names_per_minute: -1\n"))
	if err != nil || c.Egress.DNS.Limits.UnmatchedNamesPerMinute != 300 || c.Egress.DNS.Limits.LongLabelNamesPerMinute != -1 {
		t.Fatalf("%+v %v", c.Egress.DNS, err)
	}
}

func TestSSHAgentSettings(t *testing.T) {
	if !(SSHAgent{}).On() {
		t.Error("the feature is on unless the file says otherwise")
	}
	off := false
	if (SSHAgent{Enabled: &off}).On() {
		t.Error("enabled: false is off")
	}
	good := []SSHAgent{{}, {Socket: "/run/user/1000/agent.sock"}, {Command: []string{"/usr/bin/relay", "-x"}}, {ConfirmSeconds: 5, MaxGrantMinutes: 1440}}
	for _, a := range good {
		if err := (Config{ForwardAddress: "127.0.0.1", SSHAgent: a}).Validate(); err != nil {
			t.Errorf("%+v: %v", a, err)
		}
	}
	bad := map[string]SSHAgent{
		"ssh_agent.socket and ssh_agent.command": {Socket: "/a", Command: []string{"/b"}},
		"ssh_agent.socket":                       {Socket: "relative.sock"},
		"ssh_agent.command":                      {Command: []string{"relay"}},
		"ssh_agent.known_hosts":                  {KnownHosts: []string{"known_hosts"}},
		"ssh_agent.confirm_seconds":              {ConfirmSeconds: 4},
		"ssh_agent.max_grant_minutes":            {MaxGrantMinutes: 1441},
	}
	for want, a := range bad {
		err := (Config{ForwardAddress: "127.0.0.1", SSHAgent: a}).Validate()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: got %v, want a complaint naming %s", a, err, want)
		}
	}
}

func TestIntrospectionSettings(t *testing.T) {
	if !(Introspection{}).On() {
		t.Error("the default is on")
	}
	off := false
	if (Introspection{Enabled: &off}).On() {
		t.Error("enabled: false is off")
	}
	good := []Introspection{{}, {Spec: "honor"}, {Spec: "ignore", MaxScope: "self"}, {AllowTools: []string{"observe", "screen_screenshot"}, MaxScope: "machines"}, {LogEntries: 10, CallsPerMinute: 1, Concurrent: 1, CallSeconds: 1}}
	for _, i := range good {
		if err := (Config{ForwardAddress: "127.0.0.1", Introspection: i}).Validate(); err != nil {
			t.Errorf("%+v: %v", i, err)
		}
	}
	bad := map[string]Introspection{
		"introspection.spec":             {Spec: "trust"},
		"introspection.max_scope":        {MaxScope: "galaxy"},
		"introspection.allow_tools":      {AllowTools: []string{"frobnicate"}},
		"can never be granted":           {AllowTools: []string{"token_create"}},
		"introspection.log_entries":      {LogEntries: 3},
		"introspection.calls_per_minute": {CallsPerMinute: -1},
		"introspection.concurrent":       {Concurrent: 1000},
		"introspection.call_seconds":     {CallSeconds: 100000},
	}
	for want, i := range bad {
		err := (Config{ForwardAddress: "127.0.0.1", Introspection: i}).Validate()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v (want %q)", i, err, want)
		}
	}
}

func TestVolumesSettings(t *testing.T) {
	c, err := Parse([]byte("volumes:\n  ask_nonmembers: true\n  max_total_bytes: 107374182400\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Volumes.AskNonMembers || c.Volumes.MaxTotalBytes != 100<<30 {
		t.Fatalf("%+v", c.Volumes)
	}
	if err := (Config{ForwardAddress: "127.0.0.1"}).Validate(); err != nil {
		t.Fatalf("no setting is valid, and means no limit and no cards: %v", err)
	}
	for _, n := range []int64{1 << 20, 1 << 50} {
		if err := (Config{ForwardAddress: "127.0.0.1", Volumes: Volumes{MaxTotalBytes: n}}).Validate(); err != nil {
			t.Errorf("%d: %v", n, err)
		}
	}
	for _, n := range []int64{-1, 1, 1<<20 - 1, 1<<50 + 1} {
		err := (Config{ForwardAddress: "127.0.0.1", Volumes: Volumes{MaxTotalBytes: n}}).Validate()
		if err == nil || !strings.Contains(err.Error(), "volumes.max_total_bytes") {
			t.Errorf("%d: got %v, want a complaint naming volumes.max_total_bytes", n, err)
		}
	}
	// A key that does not exist is refused by name, as everywhere in the file.
	if _, err := Parse([]byte("volumes:\n  max_total:  5\n")); err == nil || !strings.Contains(err.Error(), "max_total") {
		t.Errorf("an unknown key: %v", err)
	}
}

func TestPluginsRestartSettings(t *testing.T) {
	c, err := Parse([]byte("plugins:\n  restart:\n    initial_seconds: 2\n    max_seconds: 60\n    max_fast_failures: 8\n    fast_seconds: 10\n"))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Plugins.Restart
	if r.Initial() != 2*time.Second || r.Max() != time.Minute || r.Trip() != 8 || r.Fast() != 10*time.Second {
		t.Fatalf("%+v", r)
	}
	// Nothing set: the values the daemon always had.
	d := (Config{ForwardAddress: "127.0.0.1"}).Plugins.Restart
	if d.Initial() != time.Second || d.Max() != 30*time.Second || d.Trip() != 5 || d.Fast() != 30*time.Second {
		t.Fatalf("defaults: %+v", d)
	}
	for _, bad := range []struct {
		want string
		r    PluginRestart
	}{
		{"plugins.restart.initial_seconds", PluginRestart{InitialSeconds: -1}},
		{"plugins.restart.max_seconds", PluginRestart{MaxSeconds: 3601}},
		{"plugins.restart.max_fast_failures", PluginRestart{MaxFastFailures: -3}},
		{"plugins.restart.fast_seconds", PluginRestart{FastSeconds: 86401}},
		// A first wait above the default longest wait, with no longest wait given, and one above an explicit longest wait.
		{"plugins.restart.max_seconds: 30 is less", PluginRestart{InitialSeconds: 60}},
		{"plugins.restart.max_seconds: 5 is less", PluginRestart{InitialSeconds: 10, MaxSeconds: 5}},
	} {
		err := (Config{ForwardAddress: "127.0.0.1", Plugins: Plugins{Restart: bad.r}}).Validate()
		if err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%+v: got %v, want a complaint naming %q", bad.r, err, bad.want)
		}
	}
	if _, err := Parse([]byte("plugins:\n  restart:\n    max_fast_failure: 5\n")); err == nil || !strings.Contains(err.Error(), "max_fast_failure") {
		t.Errorf("an unknown key: %v", err)
	}
}

func TestEgressInspectWaitIsASettingWith30SecondsAsTheDefaultAndZeroMeansNoWait(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil || c.Egress.InspectWait() != DefaultInspectWaitSeconds || DefaultInspectWaitSeconds != 30 {
		t.Fatalf("default: %d %v", c.Egress.InspectWait(), err)
	}
	for in, want := range map[string]int{"0": 0, "1": 1, "45": 45, "300": 300} {
		c, err := Parse([]byte("egress:\n  inspect_wait_seconds: " + in + "\n"))
		if err != nil || c.Egress.InspectWait() != want {
			t.Errorf("%s: %d %v", in, c.Egress.InspectWait(), err)
		}
	}
	// A value out of range is refused naming the key and the bounds.
	_, err = Parse([]byte("egress:\n  inspect_wait_seconds: 301\n"))
	if err == nil || !strings.Contains(err.Error(), "egress.inspect_wait_seconds") || !strings.Contains(err.Error(), "between 0 and 300") {
		t.Fatalf("%v", err)
	}
}

func TestPluginsThirdPartySourcesAndSignatures(t *testing.T) {
	ok := "plugins:\n  third_party:\n    mode: allowlist\n    sources: [file, url]\n    url_allow: [\"https://plugins.example.com/**\"]\n    require_signature: true\n    allow:\n      - key:SHA256:" +
		strings.Repeat("A", 43) + "\n"
	c, err := Parse([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if tp := c.Plugins.ThirdParty; tp.Mode != "allowlist" || !tp.RequireSignature || len(tp.URLAllow) != 1 || len(tp.Allow) != 1 {
		t.Fatalf("%+v", tp)
	}
	for _, bad := range []struct{ yaml, want string }{
		{"mode: sometimes", "plugins.third_party.mode"},
		{"sources: [ftp]", "plugins.third_party.sources/0"},
		{"sources: [file]\n    url_allow: [\"https://x.example/**\"]", "plugins.third_party.url_allow"},
		{"url_allow: [\"http://x.example/**\"]", "plugins.third_party.url_allow/0"},
		{"url_allow: [\"https://*/**\"]", "plugins.third_party.url_allow/0"},
		{"allow: [\"abc\"]", "plugins.third_party.allow/0"},
		{"allow: [\"sha256:ABC\"]", "plugins.third_party.allow/0"},
		{"allow: [\"key:SHA256:short\"]", "plugins.third_party.allow/0"},
		{"mode: allowlist\n    require_signature: true\n    allow: [\"sha256:" + strings.Repeat("a", 64) + "\"]", "plugins.third_party.allow/0"},
	} {
		_, err := Parse([]byte("plugins:\n  third_party:\n    " + bad.yaml + "\n"))
		if err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s: got %v, want a complaint naming %q", bad.yaml, err, bad.want)
		}
	}
	if _, err := Parse([]byte("plugins:\n  third_party:\n    url_allows: []\n")); err == nil {
		t.Error("an unknown key was accepted")
	}
	// The default: both routes, no address, no signature required.
	if err := (Config{ForwardAddress: "127.0.0.1"}).Validate(); err != nil {
		t.Fatal(err)
	}
}
