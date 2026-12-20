//go:build linux

package guest

import (
	"bytes"
	"os/user"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func ptyForTest(t *testing.T) (*ptyTerminal, chan []byte) {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	term, err := startPty(api.ShellOpen{User: u.Username, Cols: 80, Rows: 24})
	if err != nil {
		t.Skip(err)
	}
	p := term.(*ptyTerminal)
	t.Cleanup(func() {
		syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		syscall.Kill(p.cmd.Process.Pid, syscall.SIGKILL)
	})
	out := make(chan []byte, 1)
	go func() {
		var all []byte
		b := make([]byte, 4096)
		for {
			n, err := p.Read(b)
			all = append(all, b[:n]...)
			if err != nil {
				out <- all
				return
			}
		}
	}()
	return p, out
}

// Close must release a Read blocked on the terminal even when the shell (or
// what it runs) ignores SIGHUP: serveShell waits for Read to end, and a
// terminal that never ends keeps a stream slot of the session for good. The
// shell itself must not outlive Close either.
func TestPtyCloseEndsAShellThatIgnoresHangup(t *testing.T) {
	p, out := ptyForTest(t)
	p.Write([]byte("trap '' HUP; exec sleep 100\n"))
	time.Sleep(700 * time.Millisecond)
	p.Close()
	select {
	case <-out:
	case <-time.After(5 * time.Second):
		t.Fatal("Read is still blocked 5 s after Close")
	}
	if err := syscall.Kill(p.cmd.Process.Pid, 0); err == nil {
		// still there, or a zombie nobody reaped: Wait must have returned
		done := make(chan struct{})
		go func() { p.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("the shell outlived Close")
		}
	}
}

// What the program that serves the session was started with (a descriptor
// without close-on-exec, such as one an exec of the Incus agent passes down)
// must not reach the shell.
func TestPtyShellInheritsOnlyItsTerminal(t *testing.T) {
	fd, err := syscall.Open("/dev/null", syscall.O_RDONLY, 0) // no O_CLOEXEC
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	const high = 41
	if err := unix.Dup2(fd, high); err != nil { // dup2 clears close-on-exec
		t.Fatal(err)
	}
	defer syscall.Close(high)
	p, out := ptyForTest(t)
	p.Write([]byte("ls /proc/$$/fd | tr '\\n' ' '; echo; exit\n"))
	var got []byte
	select {
	case got = <-out:
	case <-time.After(10 * time.Second):
		t.Fatal("no output")
	}
	for _, l := range bytes.Split(got, []byte("\r\n")) {
		l = bytes.TrimSpace(l)
		if len(l) > 0 && len(bytes.Trim(l, "0123456789 ")) == 0 {
			for _, f := range strings.Fields(string(l)) {
				if f == "41" {
					t.Fatalf("the shell has descriptor 41 of its parent (all: %s)", l)
				}
			}
		}
	}
}
