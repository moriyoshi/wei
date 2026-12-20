//go:build !windows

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

// keepOwner gives a replacement file the owner of the file it replaces.
func keepOwner(tmp *os.File, old os.FileInfo) {
	if sys, ok := old.Sys().(*syscall.Stat_t); ok {
		_ = tmp.Chown(int(sys.Uid), int(sys.Gid))
	}
}

// renameInPlace reports whether a failed rename means the file can only be
// rewritten in place (bind mounts, other file systems).
func renameInPlace(err error) bool {
	return errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.EXDEV)
}

// runCmd runs a helper program with a timeout and returns its combined
// output. Helpers are located through PATH plus the sbin directories, which a
// minimal exec environment often lacks.
func runCmd(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	path, err := lookTool(name)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = toolEnv()
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	s := strings.TrimSpace(out.String())
	if len(s) > 4096 {
		s = s[:4096]
	}
	if err != nil {
		return s, fmt.Errorf("%s: %w: %s", name, err, s)
	}
	return s, nil
}

const toolPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

func toolEnv() []string {
	return []string{"PATH=" + toolPath, "LC_ALL=C", "LANG=C", "HOME=/root"}
}

// lookTool finds an executable in the standard directories regardless of the
// agent's own PATH.
func lookTool(name string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	for _, d := range strings.Split(toolPath, ":") {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: %w", name, exec.ErrNotFound)
}

func haveTool(name string) bool {
	_, err := lookTool(name)
	return err == nil
}

// procStat is the part of /proc/<pid>/stat the agent needs.
type procStat struct {
	State     byte
	PGRP      int
	StartTime uint64
}

func readProcStat(pid int) (procStat, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return procStat{}, err
	}
	// The command name may contain spaces and parentheses; the rest starts
	// after the last ')'.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 || i+2 >= len(b) {
		return procStat{}, errors.New("malformed stat")
	}
	f := strings.Fields(string(b[i+2:]))
	if len(f) < 20 {
		return procStat{}, errors.New("short stat")
	}
	pgrp, _ := strconv.Atoi(f[2])
	st, _ := strconv.ParseUint(f[19], 10, 64)
	return procStat{State: f[0][0], PGRP: pgrp, StartTime: st}, nil
}

func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

// startID identifies this start of the machine, as the volumes' control session tells it to the host: the kernel's boot id and when this
// machine's first process started. The boot id alone would not do for a container, which shares the host kernel's: a container that is
// stopped and started again has the same boot id and a new first process.
func startID() string {
	b := bootID()
	if st, err := readProcStat(1); err == nil && st.StartTime != 0 {
		return b + "/" + strconv.FormatUint(st.StartTime, 10)
	}
	return b
}

// groupAlive counts live (non-zombie) processes in a process group. Zombies
// are ignored because containers without a reaping init leave them behind.
func groupAlive(pgid int) int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		st, err := readProcStat(pid)
		if err != nil || st.State == 'Z' || st.State == 'X' {
			continue
		}
		if st.PGRP == pgid {
			n++
		}
	}
	return n
}

// machineID is a stable name of this machine, for the session's hello.
func machineID() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			return strings.TrimSpace(string(b))
		}
	}
	h, _ := os.Hostname()
	return h
}
