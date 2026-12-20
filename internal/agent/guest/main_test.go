//go:build !windows

package guest

import (
	"github.com/moriyoshi/wei/internal/agent/desktop"
	"os"
	"os/exec"
	"testing"
)

// The server starts runners and unpack helpers by re-executing "the agent
// binary". In tests that binary is the test binary, which must behave like the
// agent when asked to.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "run-job":
			if err := RunJob(os.Args[2]); err != nil {
				os.Stderr.WriteString("run-job: " + err.Error() + "\n")
				os.Exit(1)
			}
			os.Exit(0)
		case "desktop":
			switch os.Args[2] {
			case "run":
				os.Exit(desktop.Main(os.Args[3:], os.Stderr))
			case "apps":
				os.Exit(desktop.AppsMain(os.Args[3:], os.Stdout, os.Stderr))
			}
		case "unpack-files":
			os.Exit(UnpackMain(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
		}
	}
	os.Exit(m.Run())
}

func selfCmd(args ...string) *exec.Cmd { return exec.Command("/proc/self/exe", args...) }

func newTestServer(t *testing.T) *Server {
	t.Helper()
	s, err := NewServer(Options{StateDir: t.TempDir(), SocketPath: t.TempDir() + "/run/agent.sock", SelfCmd: selfCmd})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
