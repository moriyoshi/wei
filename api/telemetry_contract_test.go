package api

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// What the daemon sends for a machine's telemetry status is what api/openapi.yaml says, the counters of the OTLP sinks and the refusals of the
// daemon's own limits included.
func TestTelemetryStatusJSONMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string                  `yaml:"required"`
				Properties map[string]map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(0, 0)
	dropped := TelemetryDropped{Rate: 1, Queue: 1, Size: 1, Format: 1, Busy: 1, Invalid: 1, Attributes: 1, Items: 1, Series: 1, Store: 1, Limited: 1, Skewed: 1}
	sink := TelemetrySinkCounters{Plugin: "imbh", Machine: "web", Signal: TelemetrySignalTraces, Sent: 1, Retries: 1, Failed: 1, Dropped: 1, Expired: 1, Bytes: 1, Queued: 1, LastError: "e", LastAt: &when}
	ebpf := TelemetryEbpf{Enabled: true, Source: LogSourcePerson, State: TelemetryEbpfFailing, Reason: "r", Mode: TelemetryEbpfContainer, Version: "1.0.1", Restarts: 1, Since: &when}
	st := TelemetryStatus{Machine: "web", Enabled: true, Source: LogSourcePerson, State: TelemetryNoDestination, Reason: "r", Listen: []string{"127.0.0.1:4318"}, LastAt: &when,
		Taken: TelemetryTotals{Requests: 1, Bytes: 1, Logs: 1, Spans: 1, Points: 1}, Dropped: &dropped, StoreBytes: 1, Sinks: []TelemetrySinkCounters{sink}, Ebpf: &ebpf}
	keys := func(v any) []string {
		b, _ := json.Marshal(v)
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		var ks []string
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return ks
	}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"TelemetryStatus", st, TelemetryStatus{}},
		{"TelemetryEbpf", ebpf, TelemetryEbpf{}},
		{"TelemetryDropped", dropped, TelemetryDropped{}},
		{"TelemetrySinkCounters", sink, TelemetrySinkCounters{}},
	} {
		sch, ok := doc.Components.Schemas[c.schema]
		if !ok {
			t.Fatalf("the contract has no schema %s", c.schema)
		}
		zero, full := keys(c.zero), keys(c.full)
		for _, r := range sch.Required {
			if !slices.Contains(zero, r) {
				t.Errorf("%s: the contract requires %q but a zero value does not send it (omitempty?): sent %v", c.schema, r, zero)
			}
		}
		for _, k := range full {
			if _, ok := sch.Properties[k]; !ok {
				t.Errorf("%s: %q is sent but the contract does not describe it", c.schema, k)
			}
		}
		for p := range sch.Properties {
			if !slices.Contains(full, p) {
				t.Errorf("%s: the contract describes %q but a full value never sends it", c.schema, p)
			}
		}
	}
}
