package obihost

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Proc reads the facts about a process that the kernel keeps. Root is /proc (tests give a folder made like it).
type Proc struct{ Root string }

// DefaultProc reads the real /proc.
var DefaultProc = Proc{Root: "/proc"}

// PayloadPrefix is what Incus (LXC) calls the cgroup of an instance's processes: `lxc.payload.<name>`.
const PayloadPrefix = "lxc.payload."

// Verify says whether pid is the init process of the container named name, by what the host knows and a guest can't change:
//
//   - its cgroup (cgroup v2) is `/lxc.payload.<name>` or inside it, as the first path element: Incus makes it, and a process in the container can't move out of it;
//   - its PID namespace is not the helper's own, so that starting OBI "inside" it can never be the whole host's.
//
// The PID comes from Incus's state of the instance, and a state can be stale (the container restarted and the number was used again): this is what keeps OBI
// off another instance, or the host.
func (p Proc) Verify(name string, pid int64) error {
	if pid < 2 {
		return fmt.Errorf("pid %d is not the init process of a container", pid)
	}
	dir := filepath.Join(p.Root, strconv.FormatInt(pid, 10))
	b, err := os.ReadFile(filepath.Join(dir, "cgroup"))
	if err != nil {
		return fmt.Errorf("the process %d of the instance is gone", pid)
	}
	want := PayloadPrefix + name
	found := false
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		path, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue // a cgroup v1 line: not ours to read
		}
		found = true
		first := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 2)[0]
		if first != want {
			return fmt.Errorf("the process %d is not in the cgroup of the instance %s (%q)", pid, name, truncate(path, 80))
		}
	}
	if !found {
		return fmt.Errorf("the host does not use cgroup v2 (no unified hierarchy line for process %d)", pid)
	}
	theirs, err := os.Readlink(filepath.Join(dir, "ns", "pid"))
	if err != nil {
		return fmt.Errorf("can't read the PID namespace of process %d: %v", pid, err)
	}
	ours, err := os.Readlink(filepath.Join(p.Root, "self", "ns", "pid"))
	if err != nil {
		return fmt.Errorf("can't read the helper's own PID namespace: %v", err)
	}
	if theirs == ours {
		return fmt.Errorf("the process %d is in the host's PID namespace, not a container's", pid)
	}
	return nil
}

// RSS is the resident set of a process in bytes, from /proc/<pid>/statm (pages of 4096).
func (p Proc) RSS(pid int) (int64, error) {
	b, err := os.ReadFile(filepath.Join(p.Root, strconv.Itoa(pid), "statm"))
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0, fmt.Errorf("statm of %d is not what it should be", pid)
	}
	n, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		return 0, err
	}
	return n * int64(os.Getpagesize()), nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}
