//go:build linux

package guest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The cap of `wei-agent job run`: the memory and the processors a command may hold, applied in the machine's own cgroup. Three ways, tried in this order,
// and the first that works is used (what was used is said on standard error):
//
//  1. A systemd scope: `systemd-run --scope -p MemoryMax=... -p MemorySwapMax=0 -p CPUQuota=...` where systemd is the machine's init (a user's own scope
//     with --user, which needs the user's bus; root's in the system manager). The scope is checked once with a command that reads its own memory.max, because a
//     user manager without the memory controller takes the property and caps nothing.
//  2. A cgroup of the agent's own: a child of this process's cgroup (cgroup v2), made when the machine delegated that folder to the user, with the limits
//     written to it and the command started into it (clone3 with a cgroup fd: no libc, no race).
//  3. Nothing: the command runs uncapped, and the message says why. The lease and the queue are unchanged.

func (o JobOptions) euid() int {
	if o.Euid != 0 {
		return o.Euid
	}
	return os.Geteuid()
}

func (r *jobRunner) command(ctx context.Context) (*exec.Cmd, func(), []string) {
	cleanup := func() {}
	var notes []string
	argv := append([]string(nil), r.opts.cmd...)
	var attr *syscall.SysProcAttr
	if r.opts.memMiB > 0 || r.opts.cpus > 0 {
		prefix, note, ok := r.systemdScope(ctx)
		if ok {
			argv = append(prefix, argv...)
			notes = append(notes, note)
		} else {
			a, clean, note2 := r.cgroupChild()
			if a != nil {
				attr, cleanup = a, clean
				notes = append(notes, note2)
			} else {
				notes = append(notes, "no cap is applied, and the command runs without one: "+strings.TrimSpace(note+"; "+note2))
			}
		}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = r.o.Env
	cmd.SysProcAttr = attr
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if r.o.Stdin != nil {
		cmd.Stdin = r.o.Stdin
	}
	if r.o.CmdOut != nil {
		cmd.Stdout = r.o.CmdOut
	}
	if r.o.CmdErr != nil {
		cmd.Stderr = r.o.CmdErr
	}
	return cmd, cleanup, notes
}

// properties are the limits as systemd names them.
func (r *jobRunner) properties() []string {
	var p []string
	if r.opts.memMiB > 0 {
		p = append(p, "-p", "MemoryMax="+strconv.FormatInt(r.opts.memMiB<<20, 10), "-p", "MemorySwapMax=0")
	}
	if r.opts.cpus > 0 {
		p = append(p, "-p", "CPUQuota="+strconv.Itoa(r.opts.cpus*100)+"%")
	}
	return p
}

func (r *jobRunner) systemdRun() string {
	if r.o.NoSystemd {
		return ""
	}
	if r.o.SystemdRun != "" {
		return r.o.SystemdRun
	}
	if st, err := os.Stat("/run/systemd/system"); err != nil || !st.IsDir() {
		return "" // systemd is not this machine's init
	}
	p, err := exec.LookPath("systemd-run")
	if err != nil {
		return ""
	}
	return p
}

// systemdScope returns the words that put a command in a capped scope, checked once.
func (r *jobRunner) systemdScope(ctx context.Context) (prefix []string, note string, ok bool) {
	sr := r.systemdRun()
	if sr == "" {
		return nil, "systemd is not this machine's init (or has no systemd-run)", false
	}
	base := []string{sr, "--scope", "-q", "--description=wei job " + r.tk().ID}
	scope := "system scope"
	if r.o.euid() != 0 {
		base = append(base, "--user")
		scope = "user scope"
	}
	prefix = append(base, r.properties()...)
	prefix = append(prefix, "--")
	if !r.o.NoVerify {
		if why := r.verifyScope(ctx, prefix); why != "" {
			return nil, "systemd-run could not apply the cap (" + why + ")", false
		}
	}
	return prefix, "the command runs in a systemd " + scope + " capped at" + r.capLimits(), true
}

func (r *jobRunner) capLimits() string {
	var s []string
	if r.opts.memMiB > 0 {
		s = append(s, fmt.Sprintf(" %d MiB of memory (swap 0)", r.opts.memMiB))
	}
	if r.opts.cpus > 0 {
		s = append(s, fmt.Sprintf(" %d processor(s)", r.opts.cpus))
	}
	return strings.Join(s, ",")
}

// verifyScope runs a command in a scope of the same limits that reads its own cgroup's limit file, and says what is wrong ("" when the limit is there).
func (r *jobRunner) verifyScope(ctx context.Context, prefix []string) string {
	file, want := "memory.max", strconv.FormatInt(r.opts.memMiB<<20, 10)
	if r.opts.memMiB == 0 {
		file, want = "cpu.max", strconv.Itoa(r.opts.cpus*100000)+" 100000"
	}
	script := `read -r l < /proc/self/cgroup; p=${l#0::}; cat "/sys/fs/cgroup$p/` + file + `"`
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, prefix[0], append(append([]string(nil), prefix[1:]...), "/bin/sh", "-c", script)...)
	cmd.Env = r.o.Env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		why := strings.TrimSpace(errb.String())
		if why == "" {
			why = err.Error()
		}
		if len(why) > 160 {
			why = why[:160]
		}
		return why
	}
	if got := strings.TrimSpace(out.String()); got != want {
		return fmt.Sprintf("the scope's %s is %q, not %q: the controller is not delegated here", file, got, want)
	}
	return ""
}

// cgroupChild makes a child of this process's cgroup with the limits, for a machine whose init is not systemd (or whose user manager can't cap).
func (r *jobRunner) cgroupChild() (*syscall.SysProcAttr, func(), string) {
	root := r.o.CgroupRoot
	if root == "" {
		root = "/sys/fs/cgroup"
	}
	selfFile := r.o.SelfCgroup
	if selfFile == "" {
		selfFile = "/proc/self/cgroup"
	}
	if _, err := os.Stat(filepath.Join(root, "cgroup.controllers")); err != nil {
		return nil, nil, "this machine has no cgroup v2 hierarchy to make a cgroup in"
	}
	b, err := os.ReadFile(selfFile)
	if err != nil {
		return nil, nil, "this process's cgroup can't be read"
	}
	rel := ""
	for _, l := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(l, "0::"); ok {
			rel = p
		}
	}
	if rel == "" {
		return nil, nil, "this machine's cgroups are not v2"
	}
	parent := filepath.Join(root, filepath.Clean("/"+strings.TrimSuffix(rel, " (deleted)")))
	child := filepath.Join(parent, "wei-job-"+r.tk().ID)
	if r.tk().ID == "" {
		child = filepath.Join(parent, "wei-job-"+strconv.Itoa(os.Getpid()))
	}
	if err := os.Mkdir(child, 0o755); err != nil {
		return nil, nil, "this machine does not delegate a cgroup to the agent (" + trimNetError(err) + ")"
	}
	if r.o.CgroupSetup != nil {
		r.o.CgroupSetup(child)
	}
	remove := func() {
		// a cgroup that still holds a process (the command's last child) is busy for a moment
		for i := 0; i < 20; i++ {
			err := os.Remove(child)
			if err == nil || os.IsNotExist(err) || !errors.Is(err, syscall.EBUSY) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	write := func(file, v string) error {
		f, err := os.OpenFile(filepath.Join(child, file), os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString(v)
		return err
	}
	if r.opts.memMiB > 0 {
		if err := write("memory.max", strconv.FormatInt(r.opts.memMiB<<20, 10)); err != nil {
			// the memory controller may not be on for the folder's children: try to turn it on (it can't be while the folder holds processes)
			_ = os.WriteFile(filepath.Join(parent, "cgroup.subtree_control"), []byte("+memory"), 0)
			if err2 := write("memory.max", strconv.FormatInt(r.opts.memMiB<<20, 10)); err2 != nil {
				remove()
				return nil, nil, "the memory controller is not available in this machine's cgroup (" + trimNetError(err2) + ")"
			}
		}
		_ = write("memory.swap.max", "0")
	}
	if r.opts.cpus > 0 {
		if err := write("cpu.max", strconv.Itoa(r.opts.cpus*100000)+" 100000"); err != nil {
			_ = os.WriteFile(filepath.Join(parent, "cgroup.subtree_control"), []byte("+cpu"), 0)
			if err2 := write("cpu.max", strconv.Itoa(r.opts.cpus*100000)+" 100000"); err2 != nil {
				remove()
				return nil, nil, "the cpu controller is not available in this machine's cgroup (" + trimNetError(err2) + ")"
			}
		}
	}
	var attr *syscall.SysProcAttr
	var dirf *os.File
	if !r.o.NoAttach {
		dirf, err = os.Open(child)
		if err != nil {
			remove()
			return nil, nil, "the cgroup can't be opened (" + trimNetError(err) + ")"
		}
		attr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(dirf.Fd())}
	} else {
		attr = &syscall.SysProcAttr{}
	}
	clean := func() {
		if dirf != nil {
			dirf.Close()
		}
		remove()
	}
	return attr, clean, "the command runs in a cgroup of its own (" + filepath.Base(child) + ") capped at" + r.capLimits()
}
