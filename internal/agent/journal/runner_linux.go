//go:build linux

package journal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// outputFields is what journalctl is asked to give besides the fields that it
// always gives: the ones a person looks for. Nothing else is read, so a process
// that writes a thousand fields costs nothing here.
const outputFields = "MESSAGE,PRIORITY,SYSLOG_IDENTIFIER,_PID,_SYSTEMD_UNIT,_SYSTEMD_USER_UNIT,_COMM,_EXE,_CMDLINE,_TRANSPORT,_UID,_GID,SYSLOG_FACILITY,CODE_FILE,CODE_LINE,CODE_FUNC,ERRNO,TID"

// ExecRunner runs the journalctl of the machine.
//
// The program is found in fixed places (not through PATH) and run with a fixed
// environment and no terminal, never through a pager and never with what the
// agent's own environment has: it is run as root, and its files and its
// behaviour are the guest's. It is killed when the agent goes (also when the
// agent is killed: the system sends it the signal), so none survives an
// upgrade that replaces the agent.
type ExecRunner struct {
	// Journalctl is the program; empty looks in the usual places.
	Journalctl string
	// Dirs say where a journal may be; empty is the usual places.
	Dirs []string
}

var journalctlPaths = []string{"/usr/bin/journalctl", "/bin/journalctl", "/usr/sbin/journalctl", "/sbin/journalctl"}
var journalDirs = []string{"/run/systemd/journal", "/run/log/journal", "/var/log/journal"}

func (r *ExecRunner) program() string {
	if r.Journalctl != "" {
		return r.Journalctl
	}
	for _, p := range journalctlPaths {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// Unavailable says why the machine has no journal to follow.
func (r *ExecRunner) Unavailable() string {
	if r.program() == "" {
		return "this machine has no journalctl: it does not run systemd's journal (an image such as Alpine writes its logs to files that are not read yet)"
	}
	dirs := r.Dirs
	if dirs == nil {
		dirs = journalDirs
	}
	for _, d := range dirs {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return ""
		}
	}
	return "this machine has journalctl but no journal: systemd's journald is not running in it (none of " + strings.Join(dirs, ", ") + " exists)"
}

// BootID is the machine's boot id.
func (r *ExecRunner) BootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.ReplaceAll(strings.TrimSpace(string(b)), "-", "")
}

func (r *ExecRunner) argv(a Args, follow bool) []string {
	args := []string{"--no-pager", "-q", "--output=export", "--output-fields=" + outputFields}
	if follow {
		args = append(args, "--follow")
	}
	if a.Lines != "" {
		args = append(args, "--lines="+a.Lines)
	}
	if a.After != "" {
		args = append(args, "--after-cursor="+a.After)
	}
	if a.CurrentBoot {
		args = append(args, "--boot=0")
	}
	return args
}

var childEnv = []string{
	"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C", "LANG=C", "TERM=dumb", "HOME=/",
	"SYSTEMD_PAGER=cat", "SYSTEMD_COLORS=0", "SYSTEMD_URLIFY=0",
}

// Follow starts journalctl following.
func (r *ExecRunner) Follow(ctx context.Context, a Args) (Proc, error) {
	return r.start(ctx, r.argv(a, true))
}

// Tail reads the last entry.
func (r *ExecRunner) Tail(ctx context.Context) (*Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	p, err := r.start(ctx, r.argv(Args{Lines: "1"}, false))
	if err != nil {
		return nil, err
	}
	defer p.Close()
	e, err := NewReader(p, DefaultLimits()).Next()
	if err == io.EOF {
		return nil, nil
	}
	if err != nil {
		_, werr := p.Wait()
		if werr != nil {
			return nil, werr
		}
		return nil, err
	}
	return e, nil
}

type execProc struct {
	pr   *os.File
	cmd  *exec.Cmd
	done chan struct{}
	err  error
	errb *capBuf
	once sync.Once
}

func (r *ExecRunner) start(ctx context.Context, args []string) (Proc, error) {
	prog := r.program()
	if prog == "" {
		return nil, errors.New("no journalctl")
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(prog, args...)
	cmd.Env = childEnv
	cmd.Dir = "/"
	cmd.Stdout = pw
	eb := &capBuf{max: 4096}
	cmd.Stderr = eb
	// Setpgid: the whole group can be killed. Pdeathsig: the system kills it when
	// the thread that started it ends, which is when the agent does, however it
	// ended; the goroutine below keeps that thread to itself.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	p := &execProc{pr: pr, cmd: cmd, done: make(chan struct{}), errb: eb}
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread() // never unlocked: the thread ends with this goroutine
		err := cmd.Start()
		_ = pw.Close()
		started <- err
		if err != nil {
			p.err = err
			close(p.done)
			return
		}
		p.err = cmd.Wait()
		close(p.done)
	}()
	if err := <-started; err != nil {
		_ = pr.Close()
		return nil, fmt.Errorf("start journalctl: %w", err)
	}
	go func() {
		select {
		case <-ctx.Done():
			p.Close()
		case <-p.done:
		}
	}()
	return p, nil
}

func (p *execProc) Read(b []byte) (int, error) { return p.pr.Read(b) }

func (p *execProc) Wait() (string, error) {
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		p.Close()
		<-p.done
	}
	return p.errb.String(), p.err
}

func (p *execProc) Close() {
	p.once.Do(func() {
		if p.cmd.Process != nil {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			_ = p.cmd.Process.Kill()
		}
		<-p.done
		_ = p.pr.Close()
	})
}

// capBuf keeps the start of what is written to it.
type capBuf struct {
	mu  sync.Mutex
	b   []byte
	max int
}

func (c *capBuf) Write(p []byte) (int, error) {
	c.mu.Lock()
	if room := c.max - len(c.b); room > 0 {
		c.b = append(c.b, p[:min(room, len(p))]...)
	}
	c.mu.Unlock()
	return len(p), nil
}

func (c *capBuf) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.TrimSpace(strings.ToValidUTF8(string(c.b), "?"))
}
