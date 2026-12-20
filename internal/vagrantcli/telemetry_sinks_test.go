package vagrantcli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestTelemetryStatusSaysWhatTheSinksDid(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	st := api.TelemetryStatus{Machine: "web", Enabled: true, Source: api.LogSourcePerson, State: api.TelemetryListening,
		Taken:   api.TelemetryTotals{Requests: 3, Bytes: 900},
		Dropped: &api.TelemetryDropped{Limited: 2},
		Sinks:   []api.TelemetrySinkCounters{{Plugin: "imbh", Machine: "web", Signal: api.TelemetrySignalLogs, Sent: 1500, Bytes: 4000, Retries: 2, Failed: 1, LastError: "the sink answered 400\x1b[31m"}}}
	got := describeTelemetryStatus(st, now)
	for _, want := range []string{"listening", "2 requests not passed to the sinks", "sink imbh, logs: 1,500 sent (4,000 bytes), 2 retried, 1 refused or failed", "last problem: the sink answered 400"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in %q", want, got)
		}
	}
	if strings.Contains(got, "\x1b") {
		t.Errorf("a control character of a plugin's reached the terminal: %q", got)
	}
	none := describeTelemetryStatus(api.TelemetryStatus{Machine: "web", Enabled: true, Source: api.LogSourcePerson, State: api.TelemetryNoDestination, Reason: "nothing would keep it"}, now)
	if !strings.HasPrefix(none, "no_destination (person): nothing would keep it") {
		t.Errorf("%q", none)
	}
}

func TestTelemetryStatusSaysWhatEbpfTracingDoes(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	st := api.TelemetryStatus{Machine: "web", Enabled: true, Source: api.LogSourcePerson, State: api.TelemetryListening,
		Ebpf: &api.TelemetryEbpf{Enabled: true, Source: api.LogSourcePerson, State: api.TelemetryEbpfFailing, Mode: api.TelemetryEbpfContainer, Version: "1.0.1", Restarts: 3,
			Reason: "exited: required capabilities are missing\x1b[31m"}}
	got := describeTelemetryStatus(st, now)
	for _, want := range []string{"eBPF tracing (OBI): failing (person), in the container, OBI 1.0.1: exited: required capabilities are missing", "started again 3 times"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in %q", want, got)
		}
	}
	if strings.Contains(got, "\x1b") {
		t.Errorf("a control character reached the terminal: %q", got)
	}
	// off and never chosen: not mentioned
	st.Ebpf = &api.TelemetryEbpf{State: api.TelemetryEbpfOff, Source: api.LogSourceDefault}
	if got := describeTelemetryStatus(st, now); strings.Contains(got, "eBPF") {
		t.Errorf("%q", got)
	}
}

// telemetry_ebpf reaches the spec when telemetry is on, and is refused naming the setting when it is not; the CLI sets and forgets the person's choice and
// refuses what the daemon refuses.
func TestTelemetryEbpfSetting(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	on, off := true, false
	web := machine("web")
	web.Telemetry, web.TelemetryEbpf = &on, &on
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	p.must("up")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if v := spec.Machines[0].TelemetryEbpf; v == nil || !*v {
		t.Errorf("telemetry_ebpf %v", v)
	}
	out := p.must("observe", "telemetry", "web").out
	contains(t, "status", out, "eBPF tracing (OBI)", "(project)")
	contains(t, "off", p.must("observe", "telemetry", "web", "--no-ebpf").out, "eBPF tracing (OBI): off (person)")
	out = p.must("observe", "telemetry", "web", "--forget-ebpf").out
	contains(t, "forgotten", out, "(project)")
	if res := p.do("observe", "telemetry", "web", "--ebpf", "--no-ebpf"); res.code == 0 {
		t.Error("two actions at once")
	}

	// without the package that holds OBI the switch is refused, and the words name the package
	r.d.Fake().(interface{ SetOBIInstalled(bool) }).SetOBIInstalled(false)
	p.must("observe", "telemetry", "web", "--forget-ebpf")
	res := p.do("observe", "telemetry", "web", "--ebpf")
	if res.code == 0 {
		t.Fatal("--ebpf without OBI installed was taken")
	}
	contains(t, "message", res.errOut+res.out, "wei-obi")
	r.d.Fake().(interface{ SetOBIInstalled(bool) }).SetOBIInstalled(true)

	bad := machine("api")
	bad.TelemetryEbpf, bad.Line = &on, 4
	bad.Telemetry = &off
	p2 := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{bad}})
	res = p2.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "config.vm.provider incus telemetry_ebpf", "telemetry")
}
