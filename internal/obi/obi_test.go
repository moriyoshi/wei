package obi

import (
	"slices"
	"strings"
	"testing"
)

func TestEnvIsExactAndNothingIsInheritedOrLeftOn(t *testing.T) {
	env := Env(Settings{Endpoint: "http://127.0.0.1:4318", Token: strings.Repeat("a", 32), ConfigPath: "/run/wei-obi/config.yml"})
	if !slices.IsSorted(env) {
		t.Error("the environment is not in a stable order")
	}
	for _, want := range []string{
		"OTEL_EBPF_ENFORCE_SYS_CAPS=1",
		"OTEL_EBPF_OPEN_PORT=1-65535",
		"OTEL_EBPF_TRACES_INSTRUMENTATIONS=http,grpc",
		"OTEL_EBPF_METRICS_INSTRUMENTATIONS=http,grpc",
		"OTEL_EBPF_BPF_CONTEXT_PROPAGATION=disabled",
		"OTEL_EBPF_BPF_TRACK_REQUEST_HEADERS=false",
		"OTEL_EBPF_HEURISTIC_SQL_DETECT=false",
		"OTEL_EBPF_JAVAAGENT_ENABLED=false",
		"OTEL_EBPF_KUBE_METADATA_ENABLE=false",
		"OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318",
		"OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf",
		"OTEL_EXPORTER_OTLP_COMPRESSION=none",
		"OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer " + strings.Repeat("a", 32),
		"OTEL_EBPF_CONFIG_PATH=/run/wei-obi/config.yml",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(k, "OTEL_") {
			t.Errorf("not an OTEL setting: %q", kv)
		}
		// only HTTP and gRPC are parsed: no database or message-queue protocol, whatever the version adds
		for _, banned := range []string{"sql", "redis", "kafka", "mongo", "mqtt"} {
			if strings.Contains(strings.ToLower(kv), "instrumentations=") && strings.Contains(strings.ToLower(kv), banned) {
				t.Errorf("%s parses more than HTTP and gRPC", kv)
			}
		}
	}
}

func TestEnvHasNoTokenWhenThereIsNone(t *testing.T) {
	for _, kv := range Env(Settings{Endpoint: "http://127.0.0.1:4318"}) {
		if strings.HasPrefix(kv, "OTEL_EXPORTER_OTLP_HEADERS") || strings.HasPrefix(kv, "OTEL_EBPF_CONFIG_PATH") {
			t.Errorf("%s", kv)
		}
	}
}

func TestConfigExcludesTheGuestAgent(t *testing.T) {
	if y := ConfigYAML(); !strings.Contains(y, ExcludedExe) || !strings.Contains(y, "exclude_instrument") {
		t.Fatal(y)
	}
}

func TestCheckSaysWhyItCannot(t *testing.T) {
	ok := Probe{OS: "linux", Release: "6.6.87.2-microsoft-standard-WSL2", Machine: "x86_64", HasBTF: true, Root: true}
	if why := Check(ok, "amd64"); why != "" {
		t.Fatal(why)
	}
	for _, c := range []struct {
		name string
		mut  func(*Probe)
		want string
	}{
		{"windows", func(p *Probe) { p.OS = "windows" }, "Linux"},
		{"not root", func(p *Probe) { p.Root = false }, "root"},
		{"old kernel", func(p *Probe) { p.Release = "5.4.0-1" }, "5.4"},
		{"kernel 4", func(p *Probe) { p.Release = "4.19.0" }, "4.19"},
		{"no BTF", func(p *Probe) { p.HasBTF = false }, "BTF"},
		{"unreadable", func(p *Probe) { p.Release = "weird" }, "kernel"},
		{"other arch", func(p *Probe) { p.Machine = "aarch64" }, "aarch64"},
		{"unknown arch", func(p *Probe) { p.Machine = "riscv64" }, "riscv64"},
	} {
		p := ok
		c.mut(&p)
		if why := Check(p, "amd64"); !strings.Contains(why, c.want) {
			t.Errorf("%s: %q", c.name, why)
		}
	}
	// exactly the minimum
	p := ok
	p.Release = "5.8.0"
	if why := Check(p, "amd64"); why != "" {
		t.Errorf("5.8: %q", why)
	}
	p.Release = "7.0.1"
	if why := Check(p, "amd64"); why != "" {
		t.Errorf("7.0: %q", why)
	}
}

func TestCheckClipsWhatItEchoesOfTheGuest(t *testing.T) {
	p := Probe{OS: "linux", Release: "x" + strings.Repeat("\x1b[31m", 100), Machine: "x", HasBTF: true, Root: true}
	why := Check(p, "amd64")
	if len(why) > 200 || strings.ContainsRune(why, 0x1b) {
		t.Fatalf("%q", why)
	}
}

func TestArchAndKernel(t *testing.T) {
	if Arch("x86_64") != "amd64" || Arch("aarch64") != "arm64" || Arch("arm64") != "arm64" || Arch("mips") != "" {
		t.Fatal("arch")
	}
	for in, want := range map[string][2]int{"6.6.87.2-microsoft": {6, 6}, "5.15.0-91-generic": {5, 15}, "5.8": {5, 8}, "6.12-rc1": {6, 12}} {
		a, b, ok := ParseKernel(in)
		if !ok || a != want[0] || b != want[1] {
			t.Errorf("%s: %d.%d %v", in, a, b, ok)
		}
	}
	for _, in := range []string{"", "6", "x.y", "6.x"} {
		if _, _, ok := ParseKernel(in); ok {
			t.Errorf("%q", in)
		}
	}
	if !ValidSHA256(strings.Repeat("a", 64)) || ValidSHA256("xyz") || ValidSHA256(strings.Repeat("A", 64)) {
		t.Error("sha")
	}
}
