package api_test

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The OTLP intake needs protobuf and the OTLP protos, and those are large. Everything that only speaks the API
// (the CLI, the sandboxed script worker, the guest agent, this package) must stay free of them: the types of
// the API are plain, and the code that decodes OTLP lives in internal/otlpintake and the stores. If this fails,
// look at what imported the daemon-side package (go list -deps -f '{{.ImportPath}}: {{.Imports}}' shows who).
func TestPlainPackagesDoNotLinkProtobuf(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	for _, pkg := range []string{
		"github.com/moriyoshi/wei/api",
		"github.com/moriyoshi/wei/client",
		"github.com/moriyoshi/wei/cmd/wei",
		"github.com/moriyoshi/wei/cmd/wei-agent",
		"github.com/moriyoshi/wei/internal/mcpscript/worker",
	} {
		cmd := exec.Command("go", "list", "-deps", pkg)
		cmd.Env = append(os.Environ(), "GOFLAGS=")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: go list: %v\n%s", pkg, err, stderr.String())
		}
		for _, dep := range strings.Fields(string(out)) {
			if strings.HasPrefix(dep, "google.golang.org/protobuf") || strings.HasPrefix(dep, "go.opentelemetry.io/proto") ||
				dep == "github.com/moriyoshi/wei/internal/otlpintake" || dep == "github.com/moriyoshi/wei/internal/logstore/memstore" {
				t.Errorf("%s depends on %s: keep protobuf and OTLP out of it", pkg, dep)
			}
		}
	}
}
