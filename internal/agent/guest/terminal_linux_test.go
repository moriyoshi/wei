//go:build linux

package guest

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	done := make(chan string, 1)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	select {
	case s := <-done:
		return s
	case <-time.After(15 * time.Second):
		t.Fatal("the shell did not end")
		return ""
	}
}

func TestPtyTerminalRunsTheUsersShell(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	term, err := startPty(api.ShellOpen{User: u.Username, Cols: 100, Rows: 30})
	if err != nil {
		t.Skip("no pty here: ", err)
	}
	defer term.Close()
	if err := term.Resize(120, 40); err != nil {
		t.Fatal(err)
	}
	term.Write([]byte("stty size; echo hi-$LOGNAME; exit 3\n"))
	out := readAll(t, term)
	if !strings.Contains(out, "40 120") || !strings.Contains(out, "hi-"+u.Username) {
		t.Fatalf("output %q", out)
	}
	if code, err := term.Wait(); code != 3 || err != nil {
		t.Fatalf("status %d, %v", code, err)
	}
}

func TestPtyTerminalCloseEndsTheShell(t *testing.T) {
	u, _ := user.Current()
	term, err := startPty(api.ShellOpen{User: u.Username, Cols: 80, Rows: 24})
	if err != nil {
		t.Skip("no pty here: ", err)
	}
	ended := make(chan struct{})
	go func() { // a reader that keeps reading until the end
		io.Copy(io.Discard, term)
		close(ended)
	}()
	time.Sleep(200 * time.Millisecond)
	term.Close()
	term.Close()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("Read still blocked after Close")
	}
	done := make(chan struct{})
	go func() { term.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Wait blocks after Close: the shell was not hung up")
	}
}

func TestPtyTerminalUnknownUser(t *testing.T) {
	if _, err := startPty(api.ShellOpen{User: "no-such-user-here"}); err == nil || !strings.Contains(err.Error(), "no user") {
		t.Fatalf("%v", err)
	}
}

func pidRuns(pid int) bool {
	// A zombie that nobody waits for is not a process that runs.
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	s := string(b)
	if i := strings.LastIndex(s, ") "); i >= 0 && i+2 < len(s) {
		return s[i+2] != 'Z'
	}
	return true
}

// Closing the terminal leaves nothing it started behind: the shell, a job in
// the background and a program in the foreground all end.
func TestPtyTerminalCloseLeavesNoChildBehind(t *testing.T) {
	u, _ := user.Current()
	term, err := startPty(api.ShellOpen{User: u.Username, Cols: 80, Rows: 24})
	if err != nil {
		t.Skip("no pty here: ", err)
	}
	defer term.Close()
	term.Write([]byte("exec /bin/sh\n"))
	time.Sleep(500 * time.Millisecond)
	term.Write([]byte("sleep 300 &\necho bg-$!-done fg-$$-done\nsleep 301\n"))
	var out strings.Builder
	buf := make([]byte, 4096)
	var bg, sh int
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		term.(*ptyTerminal).master.SetReadDeadline(time.Now().Add(time.Second))
		n, err := term.Read(buf)
		out.Write(buf[:n])
		fmt.Sscanf(between(out.String(), "bg-", "-done"), "%d", &bg)
		fmt.Sscanf(between(out.String(), "fg-", "-done"), "%d", &sh)
		if bg > 0 && sh > 0 {
			break
		}
		if err != nil && !os.IsTimeout(err) {
			break
		}
	}
	if bg == 0 || sh == 0 {
		t.Fatalf("no pids in %q", out.String())
	}
	if !pidRuns(bg) || !pidRuns(sh) {
		t.Fatalf("the programs were not running (bg %v, shell %v)", pidRuns(bg), pidRuns(sh))
	}
	term.Close()
	for _, pid := range []int{bg, sh} {
		end := time.Now().Add(10 * time.Second)
		for pidRuns(pid) && time.Now().Before(end) {
			time.Sleep(50 * time.Millisecond)
		}
		if pidRuns(pid) {
			b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			t.Errorf("process %d (bg %d, shell %d) is still running after Close: %s", pid, bg, sh, b)
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func between(s, a, b string) string {
	i := strings.LastIndex(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	j := strings.Index(s, b)
	if j < 0 {
		return ""
	}
	return s[:j]
}

// Many terminals at once, each with its own output.
func TestPtyTerminalsAtOnce(t *testing.T) {
	u, _ := user.Current()
	const n = 12
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			term, err := startPty(api.ShellOpen{User: u.Username, Cols: 80, Rows: 24})
			if err != nil {
				errs <- err
				return
			}
			defer term.Close()
			tok := fmt.Sprintf("tok%d", i)
			term.Write([]byte("echo " + tok + "-$((6*7)); exit 0\n"))
			if out := readAll(t, term); !strings.Contains(out, tok+"-42") {
				errs <- fmt.Errorf("terminal %d: %q", i, out)
				return
			}
			errs <- nil
		}()
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// A user the agent can't become is refused, not run as someone else.
func TestPtyTerminalRefusesWhatItCannotBecome(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can become anyone")
	}
	_, err := startPty(api.ShellOpen{User: "root"})
	if err == nil || !strings.Contains(err.Error(), "not root") {
		t.Fatalf("%v", err)
	}
}
