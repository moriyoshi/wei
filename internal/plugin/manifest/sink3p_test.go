package manifest_test

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

// A package may be a sink (elevated), and it is asked which machines it serves like any plugin that serves machines.
func TestAThirdPartyPackageMayBeASink(t *testing.T) {
	text := manifestWith(map[string]string{
		"callbacks: [machines.list]\npermissions: [volume:data, callback:machines.list, serves-machines:status]": `callbacks: [machines.list]
otlp_sink: {logs: ingest, headers: {Authorization: "Bearer x"}}
permissions: [volume:data, callback:machines.list, serves-machines:status, "otlp-sink:logs"]`,
		"health: health":     "health: health",
		"  - {name: health,": "  - {name: ingest, kind: http, callers: [daemon], methods: [POST], path: /v1/logs, listener: {kind: socket}, max_request: 8388608, rate: 6000}\n  - {name: health,",
	})
	p, err := parse(t, text)
	if err != nil {
		t.Fatal(err)
	}
	if p.Manifest.OTLPSink == nil || p.Manifest.OTLPSink.Logs != "ingest" {
		t.Fatalf("%+v", p.Manifest.OTLPSink)
	}
	for _, pv := range p.Manifest.PermissionViews() {
		if pv.Kind == api.PermissionOTLPSink && pv.Class != api.PermissionElevated {
			t.Fatalf("%+v", pv)
		}
	}
	// The package that does not list the permission is refused naming it.
	bad := strings.Replace(text, `, "otlp-sink:logs"]`, "]", 1)
	if _, err := parse(t, bad); err == nil || !strings.Contains(err.Error(), "otlp-sink:logs") {
		t.Fatalf("%v", err)
	}
}
