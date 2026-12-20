package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The CLI talks to the daemon over its API and carries none of the daemon: no engine, and none of Incus's code (the client library,
// its shared packages, and what they pull in, such as logrus). The third-party package commands (`plugin pack`, `inspect`, `install`)
// read a package with internal/plugin/manifest, a leaf, and not with internal/plugin, which is the daemon's service. A new import that
// brings the engine in again makes the binary larger and puts Incus's licences back into the CLI's notices (packaging/notices).
func TestTheCLIDoesNotLinkTheEngineOrIncus(t *testing.T) {
	for _, goos := range []string{"linux", "windows", "darwin"} {
		cmd := exec.Command("go", "list", "-deps", "-f", `{{.ImportPath}}`, ".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH=amd64", "GOFLAGS=")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: go list: %v\n%s", goos, err, stderr.String())
		}
		for _, p := range strings.Fields(string(out)) {
			if strings.HasSuffix(p, "/internal/engine") || strings.Contains(p, "/internal/engine/") ||
				strings.HasPrefix(p, "github.com/lxc/incus") || strings.HasPrefix(p, "github.com/sirupsen/logrus") {
				t.Errorf("%s: the CLI links %s: find the import that brings it in (go list -deps -f '{{.ImportPath}}: {{.Imports}}' ./cmd/wei) and move what the CLI needs to a leaf package", goos, p)
			}
		}
	}
}
