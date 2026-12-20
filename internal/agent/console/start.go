//go:build linux

package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// Spec says what to start.
type Spec struct {
	Name string // for the unit's description and the log
	Argv []string
	Dir  string // "" for the user's home directory
}

// Status is how a started program is doing.
type Status struct {
	PID      int
	Running  bool
	Exited   bool
	ExitCode int    // -1 when it was killed by a signal
	Signal   string // its name
	Output   string // the start of what it printed
	// Where says how it was started: "user-manager" (a transient unit of the
	// user's own systemd) or "session" (a process of ours put into the
	// session's cgroup).
	Where string
}

// Proc is a program started in a session.
type Proc interface {
	// Status is how it is doing now.
	Status(ctx context.Context) Status
	// Close lets go of what was held for watching it. The program goes on.
	Close()
}

// outputMax is how much of a program's output is kept.
const outputMax = 4096

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// lookPath finds an executable file the way a shell does, in the user's PATH.
func lookPath(file, pathEnv, dir string) (string, error) {
	ok := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
	}
	if strings.Contains(file, "/") {
		p := file
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if ok(p) {
			return filepath.Clean(p), nil
		}
		return "", fmt.Errorf("%s: no such executable file", file)
	}
	for _, d := range strings.Split(pathEnv, ":") {
		if d == "" || !filepath.IsAbs(d) {
			continue
		}
		if p := filepath.Join(d, file); ok(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: not found in the user's PATH", file)
}

const defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/games:/usr/games"

// environ builds the environment of a started program.
func (t *Target) environ() []string {
	env := map[string]string{
		"HOME": t.Home, "USER": t.User.Username, "LOGNAME": t.User.Username, "SHELL": t.Shell,
	}
	for k, v := range t.Env {
		env[k] = v
	}
	if env["PATH"] == "" {
		env["PATH"] = defaultPath
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// Start starts a program in the session of t, as its user: in a transient
// unit of the user's own systemd where there is one (the way desktops start
// their menu's applications: the right cgroup, limits and security context
// come with it), otherwise as a process of ours that is put into the
// session's cgroup (which keeps it out of the agent's, so that a restart of
// the agent leaves it running; it has the agent's security context, and an
// SELinux that tells the two apart may not like that).
func (m *Manager) Start(ctx context.Context, t *Target, sp Spec) (Proc, error) {
	if len(sp.Argv) == 0 || sp.Argv[0] == "" {
		return nil, errors.New("empty command")
	}
	dir := sp.Dir
	if dir == "" || !filepath.IsAbs(dir) {
		dir = t.Home
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir = t.Home
	}
	env := t.environ()
	path, err := lookPath(sp.Argv[0], t.Env["PATH"]+":"+defaultPath, dir)
	if err != nil {
		return nil, err
	}
	out, err := m.openOutput(t)
	if err != nil {
		// no runtime directory for a file the user's systemd could open: a
		// process of ours still has one (unnamed); a unit's output then goes
		// to the journal
		out = anonOutput()
	}
	p, err := m.startUnit(ctx, t, sp, path, dir, env, out)
	if err == nil {
		return p, nil
	}
	m.logf("console: no transient unit for %s (%v); starting it as a process in the session's cgroup", sp.Name, err)
	p, err = m.startProcess(t, sp, path, dir, env, out)
	if err != nil {
		out.discard()
		return nil, err
	}
	return p, nil
}

// output is a file a program's output goes to, in the user's runtime
// directory. It is made and kept open here, so that what is read is what
// this process made, whatever the user does to the name.
type output struct {
	f    *os.File
	path string
	mu   sync.Mutex
}

func (m *Manager) openOutput(t *Target) (*output, error) {
	uid, _ := strconv.Atoi(t.User.Uid)
	dir := filepath.Join(m.userDir(), t.User.Uid)
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || !ownedBy(st, uid) {
		return nil, errors.New("the user has no runtime directory")
	}
	path := filepath.Join(dir, "wei-launch-"+randHex(6)+".log")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	gid, _ := strconv.Atoi(t.User.Gid)
	if err := f.Chown(uid, gid); err != nil {
		f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return &output{f: f, path: path}, nil
}

// anonOutput is a file without a name, for the output of a process of ours.
func anonOutput() *output {
	f, err := os.CreateTemp("", "wei-launch-")
	if err != nil {
		return nil
	}
	_ = os.Remove(f.Name())
	return &output{f: f}
}

// text is the start of what was written (the file is only appended to).
func (o *output) text() string {
	if o == nil {
		return ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	b := make([]byte, outputMax)
	n, _ := o.f.ReadAt(b, 0)
	return string(b[:n])
}

// release forgets the name; the open file stays for whoever has it open.
func (o *output) release() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.path != "" {
		_ = os.Remove(o.path)
		o.path = ""
	}
}

// discard removes the name and closes the file.
func (o *output) discard() {
	if o == nil {
		return
	}
	o.release()
	o.mu.Lock()
	_ = o.f.Close()
	o.mu.Unlock()
}

// ---- as a process in the session's cgroup ----

type processProc struct {
	cmd  *exec.Cmd
	out  *output
	done chan struct{}
	err  error
}

func (m *Manager) startProcess(t *Target, sp Spec, path, dir string, env []string, out *output) (Proc, error) {
	uid, _ := strconv.Atoi(t.User.Uid)
	gid, _ := strconv.Atoi(t.User.Gid)
	cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	if ids, err := t.User.GroupIds(); err == nil {
		for _, s := range ids {
			if g, err := strconv.Atoi(s); err == nil {
				cred.Groups = append(cred.Groups, uint32(g))
			}
		}
	}
	if len(cred.Groups) == 0 {
		cred.Groups = []uint32{uint32(gid)}
	}
	if uid == 0 {
		return nil, errors.New("never as root")
	}
	var toClose []*os.File
	defer func() {
		for _, f := range toClose {
			f.Close()
		}
	}()
	attr := &syscall.SysProcAttr{Setsid: true}
	if os.Geteuid() == 0 || uid != os.Geteuid() {
		attr.Credential = cred // a start as ourselves (a test, not the agent) needs none
	}
	if cg, _, err := m.Sys.SessionCgroup(t.Session); err == nil {
		if fd, err := syscall.Open(cg, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0); err == nil {
			defer syscall.Close(fd)
			attr.CgroupFD, attr.UseCgroupFD = fd, true
		}
	}
	mk := func(attr *syscall.SysProcAttr) *exec.Cmd {
		cmd := &exec.Cmd{Path: path, Args: sp.Argv, Dir: dir, Env: env, SysProcAttr: attr}
		if devnull, err := os.Open(os.DevNull); err == nil {
			cmd.Stdin = devnull
			cmd.Stdout, cmd.Stderr = devnull, devnull
			toClose = append(toClose, devnull)
		}
		if out != nil {
			cmd.Stdout, cmd.Stderr = out.f, out.f
		}
		return cmd
	}
	cmd := mk(attr)
	if err := cmd.Start(); err != nil && attr.UseCgroupFD {
		// the cgroup could not be joined (a kernel without clone3's cgroup
		// argument, a cgroup that is not writable): out of the agent's own
		// cgroup is better, but a program that does not start is worse
		m.logf("console: starting %s in the session's cgroup failed (%v); starting it without", sp.Name, err)
		plain := *attr
		plain.CgroupFD, plain.UseCgroupFD = 0, false
		cmd = mk(&plain)
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("%s: %w", sp.Argv[0], err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("%s: %w", sp.Argv[0], err)
	}
	p := &processProc{cmd: cmd, out: out, done: make(chan struct{})}
	go func() { p.err = cmd.Wait(); close(p.done) }()
	return p, nil
}

func (p *processProc) Status(ctx context.Context) Status {
	s := Status{PID: p.cmd.Process.Pid, Where: "session"}
	select {
	case <-p.done:
		s.Exited = true
		var ee *exec.ExitError
		switch {
		case p.err == nil:
		case errors.As(p.err, &ee):
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				s.ExitCode, s.Signal = -1, ws.Signal().String()
			} else {
				s.ExitCode = ee.ExitCode()
			}
		default:
			s.ExitCode = -1
		}
		s.Output = p.out.text()
	default:
		s.Running = true
	}
	return s
}

func (p *processProc) Close() { p.out.release() }
