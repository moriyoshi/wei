package vagrantcli

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ptyShell is a real bash on a real pseudo-terminal, as the daemon's terminal
// endpoint gives it: a login shell whose input is a terminal with echo on.
type ptyShell struct {
	master *os.File
	cmd    *exec.Cmd
}

func startPty(t *testing.T, home string) *ptyShell {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no /dev/ptmx: %v", err)
	}
	var unlock int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), unix.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); e != 0 {
		t.Skipf("can't unlock the pty: %v", e)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skipf("no pty number: %v", err)
	}
	slave, err := os.OpenFile("/dev/pts/"+itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("can't open the pty: %v", err)
	}
	defer slave.Close()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	cmd := exec.Command(bash, "-l")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TERM=xterm"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Skipf("can't start bash: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait(); master.Close() })
	return &ptyShell{master: master, cmd: cmd}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func (p *ptyShell) Read(b []byte) (int, error) {
	n, err := p.master.Read(b)
	if err != nil && n == 0 {
		return 0, io.EOF // EIO when the shell has gone
	}
	return n, err
}
func (p *ptyShell) Write(b []byte) (int, error) { return p.master.Write(b) }
func (p *ptyShell) Close() error                { return p.master.Close() }
func (p *ptyShell) ExitCode() (int, bool)       { return 0, false }

func runViaPty(t *testing.T, e execSpec) (string, int, error) {
	t.Helper()
	sh := startPty(t, t.TempDir())
	var out, errOut syncBuffer
	a := New("vagrant")
	a.Stdout, a.Stderr = &out, &errOut
	s := &session{a: a}
	s.ui = newUI(&out, &errOut, false, false, false, time.Now)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code, err := s.runInTerminal(ctx, sh, "web", e)
	return out.String(), code, err
}

func TestTerminalFallbackRunsACommandAndKeepsItsStatus(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		e    execSpec
		out  string
		code int
	}{
		{"output and status 0", execSpec{command: "echo hello; echo there"}, "hello\nthere\n", 0},
		{"status of the command", execSpec{command: "echo before; exit 7"}, "before\n", 7},
		{"a failing last command", execSpec{command: "echo x; false"}, "x\n", 1},
		{"no output", execSpec{command: "true"}, "", 0},
		{"no newline at the end", execSpec{command: "printf abc"}, "abc", 0},
		{"stderr comes too", execSpec{command: "echo err >&2"}, "err\n", 0},
		{"a script with arguments", execSpec{script: "#!/bin/sh\necho \"$1-$2\"\nexit 3\n", args: []string{"a b", "c'd"}}, "a b-c'd\n", 3},
		{"a script with an environment", execSpec{script: "echo \"$GREETING\"", env: map[string]string{"GREETING": "hi there"}}, "hi there\n", 0},
		{"a long script", execSpec{script: strings.Repeat("echo long-line-0123456789\n", 400)}, strings.Repeat("long-line-0123456789\n", 400), 0},
		{"a command that looks like a mark", execSpec{command: "echo INCUSPROV-END-000000000000-9"}, "INCUSPROV-END-000000000000-9\n", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, code, err := runViaPty(t, c.e)
			if err != nil {
				t.Fatal(err)
			}
			if out != c.out || code != c.code {
				t.Errorf("got %q, status %d; want %q, status %d", out, code, c.out, c.code)
			}
		})
	}
}

func TestTerminalFallbackShowsNothingOfItsOwnScript(t *testing.T) {
	t.Parallel()
	out, _, err := runViaPty(t, execSpec{command: "echo hi"})
	if err != nil {
		t.Fatal(err)
	}
	lacks(t, "output", out, "INCUSPROV", "stty", "printf", "exec bash")
}
