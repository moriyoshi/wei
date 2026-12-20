package manifest

import (
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

// withSink is the good manifest of the tests, a sink for logs and traces.
func withSink() Manifest {
	m := good()
	m.Endpoints = append(m.Endpoints,
		Endpoint{Name: "ingest-logs", Kind: api.PluginEndpointHTTP, Callers: []string{"daemon"}, Methods: []string{"POST"}, Path: SinkPathLogs, Listener: Listener{Kind: ListenSocket}, MaxRequest: 8 << 20, Rate: 6000},
		Endpoint{Name: "ingest-traces", Kind: api.PluginEndpointHTTP, Callers: []string{"daemon"}, Methods: []string{"POST"}, Path: SinkPathTraces, Listener: Listener{Kind: ListenSocket}},
	)
	m.OTLPSink = &OTLPSink{Logs: "ingest-logs", Traces: "ingest-traces", Headers: map[string]string{"Authorization": "Bearer fixed"}}
	m.Permissions = append(m.Permissions, "otlp-sink:logs+traces")
	return m
}

func TestASinkManifestValidates(t *testing.T) {
	m := withSink()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := m.RequiredPermissions(); !slices.Contains(got, "otlp-sink:logs+traces") {
		t.Fatalf("%v", got)
	}
	if !m.IsSinkEndpoint("ingest-logs") || m.IsSinkEndpoint("status") || m.IsSinkEndpoint("") {
		t.Fatal("IsSinkEndpoint")
	}
	if !m.ServesMachines() {
		t.Fatal("a sink serves machines: the person says whose telemetry it receives")
	}
	v := m.View("d", "")
	if v.OTLPSink == nil || v.OTLPSink.Logs != "ingest-logs" || v.OTLPSink.Headers["Authorization"] == "" {
		t.Fatalf("%+v", v.OTLPSink)
	}
}

// A permission that is not listed is refused, and the one that is listed is read in words, with the class by the image's kind.
func TestASinkPermissionIsReadInWordsAndElevatedForAThirdParty(t *testing.T) {
	m := withSink()
	var found bool
	for _, p := range m.PermissionViews() {
		if p.ID != "otlp-sink:logs+traces" {
			continue
		}
		found = true
		if p.Kind != api.PermissionOTLPSink || p.Class != api.PermissionStandard || !strings.Contains(p.Summary, "logs, traces") || !strings.Contains(p.Summary, "without reading it") {
			t.Fatalf("%+v", p)
		}
	}
	if !found {
		t.Fatal("the permission is not shown")
	}
	m.Image = Image{Kind: api.PluginImagePackage}
	for _, p := range m.PermissionViews() {
		if p.ID == "otlp-sink:logs+traces" && p.Class != api.PermissionElevated {
			t.Fatalf("a third party's sink is elevated: %+v", p)
		}
	}
	m = withSink()
	m.Permissions = slices.DeleteFunc(m.Permissions, func(s string) bool { return strings.HasPrefix(s, "otlp-sink") })
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "otlp-sink:logs+traces") {
		t.Fatalf("a sink that does not list its permission: %v", err)
	}
}

func TestASinkThatIsWrongNamesTheField(t *testing.T) {
	for _, c := range []struct {
		field string
		edit  func(*Manifest)
	}{
		{"otlp_sink: names no endpoint", func(m *Manifest) {
			m.OTLPSink = &OTLPSink{}
			m.Permissions = slices.DeleteFunc(m.Permissions, func(s string) bool { return strings.HasPrefix(s, "otlp-sink") })
		}},
		{"otlp_sink/logs", func(m *Manifest) { m.OTLPSink.Logs = "nothing" }},
		{"otlp_sink/logs", func(m *Manifest) { m.OTLPSink.Logs = "ingest-traces" }}, // one endpoint, one signal... and the path does not fit either
		{"otlp_sink/traces", func(m *Manifest) { m.OTLPSink.Traces = "ingest-logs" }},
		{"otlp_sink/logs", func(m *Manifest) { m.Endpoints[3].Methods = []string{"POST", "PUT"} }},
		{"otlp_sink/logs", func(m *Manifest) { m.Endpoints[3].Path = "/v1/other" }},
		{"otlp_sink/logs", func(m *Manifest) {
			m.Endpoints[3].Callers = []string{"daemon", "machine"}
			m.Permissions = append(m.Permissions, "serves-machines:ingest-logs")
		}},
		{"otlp_sink/logs", func(m *Manifest) { m.Endpoints[3].Callers = []string{"person"} }},
		{"otlp_sink/logs", func(m *Manifest) { m.OTLPSink.Logs = "pipe" }},
		{"otlp_sink/headers", func(m *Manifest) {
			m.OTLPSink.Headers = map[string]string{"A": "1", "B": "1", "C": "1", "D": "1", "E": "1"}
		}},
		{"otlp_sink/headers/Wei-Machine", func(m *Manifest) { m.OTLPSink.Headers = map[string]string{"Wei-Machine": "other"} }},
		{"otlp_sink/headers/Content-Type", func(m *Manifest) { m.OTLPSink.Headers = map[string]string{"Content-Type": "text/plain"} }},
		{"otlp_sink/headers/Host", func(m *Manifest) { m.OTLPSink.Headers = map[string]string{"Host": "x"} }},
		{"otlp_sink/headers/X-A", func(m *Manifest) { m.OTLPSink.Headers = map[string]string{"X-A": "a\r\nWei-Machine: b"} }},
		{"otlp_sink/headers/X A", func(m *Manifest) { m.OTLPSink.Headers = map[string]string{"X A": "a"} }},
		{"otlp_sink/headers/X-A", func(m *Manifest) { m.OTLPSink.Headers = map[string]string{"X-A": ""} }},
	} {
		m := withSink()
		c.edit(&m)
		err := m.Validate()
		if err == nil || !strings.Contains(err.Error(), c.field) {
			t.Errorf("want an error naming %q, got %v", c.field, err)
		}
	}
}
