//go:build linux

package guest

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func init() { startPlatformTerminal = startPty }

// ptyTerminal is a login shell of a user on a pseudo terminal. It has the
// environment a plain login has (no desktop variables: the host's own exec path
// adds those; this one is for the session and the tests that run the suite over
// it).
type ptyTerminal struct {
	master *os.File
	cmd    *exec.Cmd
	once   sync.Once
	wait   sync.Once
	code   int
	werr   error
}

func startPty(spec api.ShellOpen) (Terminal, error) {
	u, err := user.Lookup(spec.User)
	if err != nil {
		return nil, fmt.Errorf("no user %q on the machine", spec.User)
	}
	cred, err := credentialFor(u)
	if err != nil {
		return nil, err
	}
	shell := loginShellOf(u)
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("pty: %w", err)
	}
	fail := func(err error) (Terminal, error) { master.Close(); return nil, fmt.Errorf("pty: %w", err) }
	// Never master.Fd(): it puts the file in blocking mode, and a Read that
	// blocks then ignores Close.
	rc, err := master.SyscallConn()
	if err != nil {
		return fail(err)
	}
	var n int
	var ierr error
	if err := rc.Control(func(fd uintptr) { n, ierr = unix.IoctlGetInt(int(fd), unix.TIOCGPTN) }); err != nil || ierr != nil {
		return fail(errors.Join(err, ierr))
	}
	// The slave is the user's alone before it can be opened by anyone else:
	// it is owned and moded while the pty is still locked.
	slave, err := openSlave(rc, n, cred)
	if err != nil {
		return fail(err)
	}
	defer slave.Close()
	if err := rc.Control(func(fd uintptr) {
		ierr = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0)
		if ierr == nil {
			ierr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(spec.Cols), Row: uint16(spec.Rows)})
		}
	}); err != nil || ierr != nil {
		return fail(errors.Join(err, ierr))
	}
	// What this program was started with (a descriptor without close-on-exec,
	// as an exec of the Incus agent may pass down) is not for the shell.
	closeInheritableFiles()
	cmd := exec.Command(shell, "-l")
	cmd.Dir = u.HomeDir
	cmd.Env = []string{"HOME=" + u.HomeDir, "USER=" + u.Username, "LOGNAME=" + u.Username, "SHELL=" + shell, "TERM=xterm-256color",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0, Credential: cred}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	return &ptyTerminal{master: master, cmd: cmd}, nil
}

// loginShellOf reads the user's shell from the passwd file (os/user without cgo
// doesn't give it).
func loginShellOf(u *user.User) string {
	if b, err := os.ReadFile("/etc/passwd"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Split(l, ":")
			if len(f) >= 7 && f[0] == u.Username && f[6] != "" {
				return f[6]
			}
		}
	}
	return "/bin/sh"
}

func (p *ptyTerminal) Read(b []byte) (int, error) {
	n, err := p.master.Read(b)
	if err != nil && (errors.Is(err, syscall.EIO) || errors.Is(err, os.ErrClosed)) {
		err = io.EOF // the shell closed its side
	}
	return n, err
}

func (p *ptyTerminal) Write(b []byte) (int, error) { return p.master.Write(b) }

func (p *ptyTerminal) Resize(cols, rows int) error {
	rc, err := p.master.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	if err := rc.Control(func(fd uintptr) {
		ierr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)})
	}); err != nil {
		return err
	}
	return ierr
}

func (p *ptyTerminal) Wait() (int, error) {
	p.wait.Do(func() {
		err := p.cmd.Wait()
		var ee *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &ee):
			p.code = ee.ExitCode()
			if p.code < 0 { // killed by a signal: the shell's way of saying 128+n
				if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
					p.code = 128 + int(ws.Signal())
				}
			}
		default:
			p.werr = err
		}
	})
	return p.code, p.werr
}

// closeGrace is how long a shell has to end after the hangup before it is
// killed.
const closeGrace = 2 * time.Second

// Close hangs the shell up (SIGHUP to its session, as a closed terminal does),
// releases the pty, and kills what is left of the shell's session (its jobs
// in the background included) when it ignored the hangup. A program that
// started a session of its own (setsid, a daemon) is not reached, as with any
// login.
func (p *ptyTerminal) Close() error {
	p.once.Do(func() {
		pid := 0
		if p.cmd.Process != nil {
			pid = p.cmd.Process.Pid
			_ = syscall.Kill(-pid, syscall.SIGHUP)
			_ = syscall.Kill(pid, syscall.SIGHUP)
			// A job the shell put in the background has a group of its own,
			// and a shell that does not hang its jobs up leaves them: the
			// session is what holds them all.
			signalSession(pid, syscall.SIGHUP)
		}
		p.master.Close()
		go func() {
			done := make(chan struct{})
			go func() { _, _ = p.Wait(); close(done) }() // reaps
			select {
			case <-done:
			case <-time.After(closeGrace):
			}
			if pid > 0 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				signalSession(pid, syscall.SIGKILL)
				select {
				case <-done: // reaped: the pid may be another process's by now
				default:
					_ = p.cmd.Process.Kill()
				}
			}
		}()
	})
	return nil
}

// openSlave opens the slave side of the pty (master's number n) and makes it
// the user's: with TIOCGPTPEER where the kernel has it (no path, no other
// devpts), else by its path. It is done before the pty is unlocked.
func openSlave(rc syscall.RawConn, n int, cred *syscall.Credential) (*os.File, error) {
	uid := -1
	if cred != nil {
		uid = int(cred.Uid)
	}
	var f *os.File
	var perr error
	if err := rc.Control(func(fd uintptr) {
		r, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, unix.TIOCGPTPEER, uintptr(os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC))
		if e != 0 {
			perr = e
			return
		}
		f = os.NewFile(r, "pty-slave")
	}); err != nil {
		return nil, err
	}
	if f != nil {
		if err := f.Chmod(0o600); err != nil {
			f.Close()
			return nil, err
		}
		if uid >= 0 {
			if err := f.Chown(uid, -1); err != nil {
				f.Close()
				return nil, err
			}
		}
		return f, nil
	}
	_ = perr // an older kernel: by path, while the pty is locked
	path := fmt.Sprintf("/dev/pts/%d", n)
	if uid >= 0 {
		if err := os.Chown(path, uid, -1); err != nil {
			return nil, err
		}
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	// A locked pty can't be opened: unlock it for the open, right after the
	// owner and mode are set.
	var ierr error
	if err := rc.Control(func(fd uintptr) { ierr = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0) }); err != nil || ierr != nil {
		return nil, errors.Join(err, ierr)
	}
	return os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
}

// closeInheritableFiles marks every descriptor above 2 close-on-exec.
func closeInheritableFiles() {
	if err := unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC); err == nil {
		return
	}
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return
	}
	for _, e := range ents {
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd > 2 {
			unix.CloseOnExec(fd)
		}
	}
}

// signalSession sends sig to every process of the session sid (the shell's
// pid: it made the session), read from /proc.
func signalSession(sid int, sig syscall.Signal) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 || pid == sid {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// pid (comm) state ppid pgrp session ...; comm may hold spaces and
		// parentheses, so count from the last ")".
		st := string(b)
		i := strings.LastIndex(st, ")")
		if i < 0 {
			continue
		}
		f := strings.Fields(st[i+1:])
		if len(f) > 3 && f[3] == strconv.Itoa(sid) {
			_ = syscall.Kill(pid, sig)
		}
	}
}
