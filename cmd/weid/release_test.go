//go:build !fakeengine

package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The shipped daemon must not carry the in-memory engine or the headless
// screen that the fakes use: they model Incus, they are not Incus, and a
// production daemon that could be started with --fake-engine would manage
// nothing while looking healthy. Only -tags fakeengine (make daemon-fake)
// links them. The same check runs on the built binary in make release.
func TestShippedDaemonHasNoFakes(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		goBin = filepath.Join(runtime.GOROOT(), "bin", "go") //nolint:staticcheck // SA1019: the fallback when go is not on PATH; the test runs where it was built
	}
	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", ".")
	// The test binary itself imports the fake engine (fake_test.go); go list
	// without -test looks at the program only.
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("go list is not available: %v\n%s", err, out)
	}
	for _, pkg := range strings.Fields(string(out)) {
		for _, bad := range []string{"/internal/engine/enginetest", "/internal/screen/screentest", "/internal/incus/incustest", "/internal/daemon/fakeengine"} {
			if strings.HasSuffix(pkg, bad) {
				t.Errorf("the daemon links %s", pkg)
			}
		}
	}
}
