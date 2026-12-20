package incusengine

import (
	"os/exec"
	"strings"
	"testing"
)

// The daemon's real engine parses nothing that a guest's application sent: OpenTelemetry goes to the sink plugins as the bytes it was, and the log store is a
// plugin that parses it (.agents/docs/design/observability-plugins.md, "O2 as built"). The package that parses it (otlpintake, with the protobuf and JSON
// decoders) must not come back into the engine.
func TestTheEngineDoesNotLinkTheParserOfAGuestsTelemetry(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, p := range strings.Fields(string(out)) {
		if strings.HasSuffix(p, "/internal/otlpintake") || strings.HasPrefix(p, "go.opentelemetry.io/proto/otlp") {
			t.Errorf("the engine links %s: the daemon forwards a guest's telemetry unread (go list -deps -f '{{.ImportPath}}: {{.Imports}}' to find who imports it)", p)
		}
	}
}
