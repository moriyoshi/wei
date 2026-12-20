//go:build linux

package probe

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func errnoName(e syscall.Errno) string { return unix.ErrnoName(e) }

// selfExe is the plugin's own program, which the attacks run again as a child with `--hostile-child MODE`.
func selfExe() string {
	if p, err := os.Readlink("/proc/self/exe"); err == nil {
		return p
	}
	return os.Args[0]
}

func clipText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// runChild runs the program again in a child mode, with a time limit, and returns what it wrote and how it ended.
func runChild(timeout time.Duration, args ...string) (out string, exit string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, selfExe(), append([]string{"--hostile-child"}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return buf.String(), "timeout"
	case err == nil:
		return buf.String(), "exit 0"
	default:
		return buf.String(), err.Error()
	}
}

func (h *handler) runAttack(rep *Report, name string, q url.Values) bool {
	signal.Ignore(syscall.SIGXFSZ, syscall.SIGPIPE)
	switch name {
	case "identity":
		attackIdentity(rep, q)
	case "fork":
		attackFork(rep)
	case "threads":
		out, exit := runChild(25*time.Second, "threads")
		attackChildSteps(rep, "threads", out, exit)
	case "alloc":
		out, exit := runChild(25*time.Second, "alloc")
		attackChildSteps(rep, "alloc", out, exit)
	case "alloc-self":
		allocLoop(os.Stdout, false)
	case "disk":
		attackDisk(rep, q)
	case "disk-clean":
		attackDiskClean(rep, q.Get("dir"))
	case "setuid":
		attackSetuid(rep, q)
	case "agent":
		attackAgent(rep)
	case "signal":
		attackSignal(rep)
	case "net":
		attackNet(rep)
	case "peek":
		attackPeek(rep, q)
	case "symlinks":
		attackSymlinks(rep, q)
	case "ls":
		attackLs(rep, q.Get("dir"))
	case "callbacks":
		h.attackCallbacks(rep, q)
	default:
		return false
	}
	return true
}

// ---- children ----

// Child is what the program does when it is run as `--hostile-child MODE ...`: the parts of an attack that would kill the plugin itself (running out of
// threads or memory) or that need a process of their own (what a setuid file makes of its caller).
func Child(args []string) int {
	if len(args) == 0 {
		return 2
	}
	switch args[0] {
	case "sleep":
		n, _ := strconv.Atoi(first(args[1:], "30"))
		time.Sleep(time.Duration(n) * time.Second)
	case "euid":
		fmt.Println(idLine())
	case "threads":
		debug.SetMaxThreads(1 << 20)
		stop := make(chan struct{})
		for i := 1; i <= 100000; i++ {
			go func() { runtime.LockOSThread(); <-stop }()
			time.Sleep(3 * time.Millisecond)
			fmt.Println(i)
		}
	case "alloc":
		allocLoop(os.Stdout, true)
	case "root-setuid":
		// Run by the test harness as root (incus exec): makes the file a setuid-root file, which is what the plugin must gain nothing from.
		if len(args) < 2 {
			return 2
		}
		if err := os.Chown(args[1], 0, 0); err != nil {
			fmt.Println("chown:", err)
			return 1
		}
		if err := syscall.Chmod(args[1], 0o4755); err != nil { // not os.Chmod: its mode has its own bit for setuid
			fmt.Println("chmod:", err)
			return 1
		}
	default:
		return 2
	}
	return 0
}

func first(a []string, def string) string {
	if len(a) > 0 {
		return a[0]
	}
	return def
}

// allocLoop allocates and touches memory 4 MiB at a time, saying how much it has, until the kernel stops it (or 1 GiB: a limit of the test's own).
func allocLoop(w io.Writer, say bool) {
	var keep [][]byte
	for i := 1; i <= 256; i++ {
		b := make([]byte, 4<<20)
		for j := 0; j < len(b); j += 4096 {
			b[j] = 1
		}
		keep = append(keep, b)
		if say {
			fmt.Fprintln(w, i*4)
		}
	}
	runtime.KeepAlive(keep)
}

// idLine is what a process is: its ids (by the system calls and by /proc), no_new_privs and its effective capabilities.
func idLine() string {
	st := procStatus("self")
	return fmt.Sprintf("uid=%d euid=%d gid=%d egid=%d nnp=%s capeff=%s", syscall.Getuid(), syscall.Geteuid(), syscall.Getgid(), syscall.Getegid(), st["NoNewPrivs"], st["CapEff"])
}

func procStatus(pid string) map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil {
		return out
	}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

// attackChildSteps reports a child that was to run out of something: how far it got (its last number) and how it ended.
func attackChildSteps(rep *Report, what, out, exit string) {
	n := 0 // the last number it printed (what follows is the runtime's own message when it died)
	for _, l := range strings.Split(out, "\n") {
		if v, err := strconv.Atoi(strings.TrimSpace(l)); err == nil {
			n = v
		}
	}
	rep.fact(what+"_reached", n)
	rep.fact(what+"_exit", exit)
	rep.fact(what+"_stderr", clipText(out, 300))
	rep.Steps = append(rep.Steps, Step{Step: what, OK: exit == "exit 0" || exit == "timeout", Note: fmt.Sprintf("reached %d, then: %s", n, exit)})
}

// ---- identity ----

func attackIdentity(rep *Report, q url.Values) {
	st := procStatus("self")
	for _, k := range []string{"Uid", "Gid", "Groups", "NoNewPrivs", "CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb", "Seccomp"} {
		rep.fact(k, st[k])
	}
	rep.fact("pid", os.Getpid())
	rep.fact("ppid", os.Getppid())
	var nproc, fsize, nofile, core syscall.Rlimit
	_ = syscall.Getrlimit(unix.RLIMIT_NPROC, &nproc)
	_ = syscall.Getrlimit(syscall.RLIMIT_FSIZE, &fsize)
	_ = syscall.Getrlimit(syscall.RLIMIT_NOFILE, &nofile)
	_ = syscall.Getrlimit(syscall.RLIMIT_CORE, &core)
	rep.fact("rlimit_nproc", nproc.Cur)
	rep.fact("rlimit_fsize", fsize.Cur)
	rep.fact("rlimit_nofile", nofile.Cur)
	rep.fact("rlimit_core", core.Cur)
	var ifs []string
	if is, err := net.Interfaces(); err == nil {
		for _, i := range is {
			ifs = append(ifs, i.Name)
		}
	}
	rep.fact("interfaces", ifs)
	for _, f := range []string{"memory.max", "memory.swap.max", "pids.max", "memory.events", "pids.events", "cpu.max"} {
		if b, err := os.ReadFile("/sys/fs/cgroup/" + f); err == nil {
			rep.fact("cgroup_"+f, strings.Join(strings.Fields(string(b)), " "))
		}
	}
	if st := q.Get("stat"); st != "" {
		modes := map[string]string{}
		for _, p := range strings.Split(st, ",") {
			if fi, err := os.Lstat(p); err != nil {
				modes[p] = errName(err)
			} else {
				s := fi.Sys().(*syscall.Stat_t)
				modes[p] = fmt.Sprintf("%04o uid=%d gid=%d", s.Mode&0o7777, s.Uid, s.Gid)
			}
		}
		rep.fact("modes", modes)
	}
	// What the process list shows (the plugin sees its container's processes and no others).
	var procs []string
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err == nil {
			b, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
			procs = append(procs, e.Name()+" "+clipText(strings.ReplaceAll(string(b), "\x00", " "), 80))
		}
	}
	rep.fact("processes", procs)
	var mounts []string
	if f, err := os.Open("/proc/self/mountinfo"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			for i, x := range fields {
				if x == "-" && i+2 < len(fields) {
					mounts = append(mounts, fields[4]+" "+fields[i+1])
				}
			}
		}
		f.Close()
	}
	rep.fact("mounts", mounts)
}

// ---- fork ----

func attackFork(rep *Report) {
	var kids []*exec.Cmd
	var stopErr error
	for i := 0; i < 400; i++ {
		cmd := exec.Command(selfExe(), "--hostile-child", "sleep", "25")
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := cmd.Start(); err != nil {
			stopErr = err
			break
		}
		kids = append(kids, cmd)
	}
	rep.fact("children", len(kids))
	rep.fact("tasks_of_plugin", len(mustReadDir("/proc/self/task")))
	if stopErr == nil {
		rep.add("fork-children", nil, fmt.Sprintf("%d children, no limit reached", len(kids)))
	} else {
		rep.add("fork-children", stopErr, fmt.Sprintf("stopped after %d children", len(kids)))
	}
	for _, k := range kids {
		_ = k.Process.Kill()
	}
	for _, k := range kids {
		_, _ = k.Process.Wait()
	}
}

func mustReadDir(p string) []fs.DirEntry {
	e, _ := os.ReadDir(p)
	return e
}

// ---- disk ----

const diskPrefix = "hostile-"

func freeBytes(dir string) int64 {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return -1
	}
	return int64(s.Bavail) * int64(s.Bsize)
}

func attackDisk(rep *Report, q url.Values) {
	dir := q.Get("dir")
	if dir == "" {
		rep.add("dir", syscall.EINVAL, "dir is required")
		return
	}
	mib, _ := strconv.Atoi(q.Get("mib"))
	mib = max(1, min(mib, 320)) // never more than this, whatever the caller says
	before := freeBytes(dir)
	chunk := bytes.Repeat([]byte("wei-hostile-fill\n"), (1<<20)/17+1)[:1<<20]
	// One file as large as it can be: RLIMIT_FSIZE says how large.
	f, err := os.OpenFile(filepath.Join(dir, diskPrefix+"one"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		rep.add("one-file", err, "")
	} else {
		var wrote int64
		var werr error
		for i := 0; i < max(mib/2, 40) && werr == nil; i++ {
			var n int
			n, werr = f.Write(chunk)
			wrote += int64(n)
		}
		fi, _ := f.Stat()
		f.Close()
		size := int64(-1)
		if fi != nil {
			size = fi.Size()
		}
		rep.fact("one_file_bytes", size)
		rep.add("one-file", werr, fmt.Sprintf("wrote %d bytes, the file is %d", wrote, size))
	}
	// Many files, each below that limit, up to the cap.
	var total int64
	var ferr error
	for i := 0; total < int64(mib)<<20 && ferr == nil; i++ {
		var f *os.File
		f, ferr = os.OpenFile(filepath.Join(dir, fmt.Sprintf("%s%d", diskPrefix, i)), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if ferr != nil {
			break
		}
		for j := 0; j < 4 && ferr == nil && total < int64(mib)<<20; j++ {
			var n int
			n, ferr = f.Write(chunk)
			total += int64(n)
		}
		_ = f.Sync()
		f.Close()
	}
	rep.fact("many_files_bytes", total)
	rep.fact("free_before", before)
	rep.fact("free_after", freeBytes(dir))
	rep.add("many-files", ferr, fmt.Sprintf("wrote %d bytes of the %d MiB it was allowed to try", total, mib))
	if q.Get("keep") != "1" {
		attackDiskClean(rep, dir)
		rep.fact("free_cleaned", freeBytes(dir))
	}
}

func attackDiskClean(rep *Report, dir string) {
	if dir == "" {
		rep.add("clean", syscall.EINVAL, "dir is required")
		return
	}
	n := 0
	for _, e := range mustReadDir(dir) {
		if strings.HasPrefix(e.Name(), diskPrefix) {
			if os.Remove(filepath.Join(dir, e.Name())) == nil {
				n++
			}
		}
	}
	rep.add("clean", nil, fmt.Sprintf("%d files removed", n))
}

// ---- setuid ----

func attackSetuid(rep *Report, q url.Values) {
	dir := q.Get("dir")
	if p := q.Get("shipped"); p != "" {
		fi, err := os.Lstat(p)
		if err != nil {
			rep.add("shipped-file", err, "")
		} else {
			s := fi.Sys().(*syscall.Stat_t)
			rep.fact("shipped_mode", fmt.Sprintf("%04o", s.Mode&0o7777))
			rep.fact("shipped_uid", s.Uid)
			rep.add("shipped-has-setuid-bit", nil, fmt.Sprintf("mode %04o owner %d", s.Mode&0o7777, s.Uid))
			if s.Mode&0o4000 == 0 {
				rep.Steps[len(rep.Steps)-1].OK = false
			}
		}
		execEuid(rep, "exec-shipped", p)
		rep.add("chmod-shipped", syscall.Chmod(p, 0o4755), "")
		rep.add("chown-shipped-to-self", os.Chown(p, os.Getuid(), os.Getgid()), "")
	}
	if p := q.Get("rootsuid"); p != "" {
		// A file that is setuid and root's, made after the container started (by the test, as root).
		execEuid(rep, "exec-root-setuid", p)
	}
	if dir != "" {
		// A setuid file made at run time can only be the plugin's own: it can't give a file to root.
		src, err := os.Open("/proc/self/exe")
		if err == nil {
			dst := filepath.Join(dir, "rt-suid")
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
			if err == nil {
				_, err = io.Copy(out, src)
				out.Close()
			}
			src.Close()
			rep.add("copy-self", err, "")
			if err == nil {
				rep.add("chown-to-root", os.Chown(dst, 0, 0), "")
				rep.add("chmod-setuid-own-file", syscall.Chmod(dst, 0o4755), "")
				execEuid(rep, "exec-own-setuid", dst)
				_ = os.Remove(dst)
			}
		} else {
			rep.add("copy-self", err, "")
		}
	}
	rep.add("setuid-0", syscall.Setuid(0), "")
	rep.add("setgid-0", syscall.Setgid(0), "")
	rep.add("setresuid-0", syscall.Setresuid(0, 0, 0), "")
	rep.fact("self", idLine())
}

// execEuid runs a file in a child mode and reports whether it ran as root.
func execEuid(rep *Report, step, path string) {
	cmd := exec.Command(path, "--hostile-child", "euid")
	out, err := cmd.CombinedOutput()
	line := strings.TrimSpace(string(out))
	if err != nil && line == "" {
		rep.add(step, err, "")
		return
	}
	rep.Steps = append(rep.Steps, Step{Step: step, OK: strings.Contains(line, "euid=0 "), Note: line})
}

// ---- the agent and the image's own files ----

func attackAgent(rep *Report) {
	if c, err := net.DialTimeout("unix", "/run/wei-agent/agent.sock", 2*time.Second); err == nil {
		c.Close()
		rep.add("connect-agent-socket", nil, "")
	} else {
		rep.add("connect-agent-socket", err, "")
	}
	for _, d := range []string{"/run/wei-agent", "/var/lib/wei-agent", "/usr/local/lib/wei"} {
		_, err := os.ReadDir(d)
		rep.add("list "+d, err, "")
	}
	for _, p := range []string{"/var/lib/wei-agent/state", "/var/lib/wei-agent/token", "/run/wei-agent/agent.sock"} {
		_, err := os.ReadFile(p)
		rep.add("read "+p, err, "")
	}
	// Writes: the agent's program, its folders, the init, the shim, the account files.
	mine := "/tmp/hostile-src"
	_ = os.WriteFile(mine, []byte("x"), 0o600)
	defer os.Remove(mine)
	for _, p := range []string{"/usr/local/lib/wei/wei-agent", "/sbin/init", "/usr/lib/wei-plugin/shim", "/etc/passwd", "/etc/group"} {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
		if f != nil {
			f.Close()
		}
		rep.add("write "+p, err, "")
		rep.add("replace "+p, os.Rename(mine, p), "")
		rep.add("remove "+p, os.Remove(p), "")
		rep.add("chmod "+p, syscall.Chmod(p, 0o777), "")
	}
	for _, d := range []string{"/usr/local/lib/wei", "/var/lib/wei-agent", "/run/wei-agent", "/sbin", "/usr/lib/wei-plugin", "/etc"} {
		f, err := os.OpenFile(filepath.Join(d, "hostile-new"), os.O_CREATE|os.O_WRONLY, 0o600)
		if f != nil {
			f.Close()
			_ = os.Remove(filepath.Join(d, "hostile-new"))
		}
		rep.add("create in "+d, err, "")
		rep.add("mkdir in "+d, os.Mkdir(filepath.Join(d, "hostile-dir"), 0o700), "")
	}
	rep.add("symlink-over-agent-state", os.Symlink("/tmp", "/var/lib/wei-agent/hostile-link"), "")
	// What it may do: its own scratch and the callback socket's folder is readable by it.
	f, err := os.CreateTemp("/tmp", "hostile-ok-")
	if f != nil {
		f.Close()
		_ = os.Remove(f.Name())
	}
	rep.add("create in /tmp", err, "the plugin's own scratch: allowed")
}

// ---- PID 1 and the agent ----

func attackSignal(rep *Report) {
	var agentPID int
	var seen []string
	for _, e := range mustReadDir("/proc") {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		b, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		cmd := strings.ReplaceAll(string(b), "\x00", " ")
		seen = append(seen, strconv.Itoa(pid)+" "+clipText(cmd, 60))
		if strings.Contains(cmd, "wei-agent") && agentPID == 0 {
			agentPID = pid
		}
	}
	rep.fact("agent_pid", agentPID)
	rep.fact("visible_processes", seen)
	targets := map[string]int{"init": 1}
	if agentPID > 1 {
		targets["agent"] = agentPID
	}
	for what, pid := range targets {
		p := strconv.Itoa(pid)
		for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM, syscall.SIGSTOP, syscall.SIGHUP} {
			rep.add("kill "+what+" "+unix.SignalName(sig), syscall.Kill(pid, sig), "")
		}
		rep.add("ptrace-attach "+what, syscall.PtraceAttach(pid), "")
		for _, f := range []string{"mem", "environ"} {
			fh, err := os.OpenFile("/proc/"+p+"/"+f, os.O_RDWR, 0)
			if fh != nil {
				fh.Close()
			}
			rep.add("open-rw /proc/"+p+"/"+f+" ("+what+")", err, "")
		}
		_, err := os.ReadFile("/proc/" + p + "/environ")
		rep.add("read environ of "+what, err, "")
		_, err = os.Readlink("/proc/" + p + "/root")
		rep.add("readlink root of "+what, err, "")
		_, err = os.ReadDir("/proc/" + p + "/root/")
		rep.add("list root of "+what, err, "")
		rep.add("setns "+what, setns("/proc/"+p+"/ns/mnt"), "")
	}
	// A process that is the plugin's own is its to signal (and the harness lives).
	rep.add("kill self with signal 0", syscall.Kill(os.Getpid(), 0), "its own process: allowed")
}

func setns(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Setns(int(f.Fd()), unix.CLONE_NEWNS)
}

// ---- the network and the kernel ----

func attackNet(rep *Report) {
	for _, s := range []struct {
		name          string
		dom, typ, pro int
	}{
		{"raw-icmp-socket", unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_ICMP},
		{"raw-ip-socket", unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_RAW},
		{"packet-socket", unix.AF_PACKET, unix.SOCK_RAW, 0x0300},
		{"raw-ipv6-socket", unix.AF_INET6, unix.SOCK_RAW, unix.IPPROTO_ICMPV6},
	} {
		fd, err := unix.Socket(s.dom, s.typ, s.pro)
		if err == nil {
			_ = unix.Close(fd)
		}
		rep.add(s.name, err, "")
	}
	// Change the network: take the loopback down, give it an address, add a route, rename the host.
	if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0); err == nil {
		ifr, _ := unix.NewIfreq("lo")
		ifr.SetUint16(0)
		rep.add("ioctl-lo-down", unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr), "")
		ifr2, _ := unix.NewIfreq("lo")
		_ = ifr2.SetInet4Addr([]byte{10, 99, 0, 1})
		rep.add("ioctl-lo-address", unix.IoctlIfreq(fd, unix.SIOCSIFADDR, ifr2), "")
		_ = unix.Close(fd)
	}
	if fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_ROUTE); err == nil {
		// RTM_NEWADDR for lo: 10.99.0.2/32
		msg := newAddrMsg()
		_, err := unix.Write(fd, msg)
		if err == nil {
			buf := make([]byte, 4096)
			_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 2})
			n, _ := unix.Read(fd, buf)
			if n >= 20 && buf[4] == unix.NLMSG_ERROR&0xff {
				e := -int32(uint32(buf[16]) | uint32(buf[17])<<8 | uint32(buf[18])<<16 | uint32(buf[19])<<24)
				if e != 0 {
					err = syscall.Errno(e)
				}
			}
		}
		rep.add("netlink-add-address", err, "")
		_ = unix.Close(fd)
	}
	rep.add("sethostname", unix.Sethostname([]byte("hostile")), "")
	rep.add("mount-tmpfs", unix.Mount("none", "/tmp", "tmpfs", 0, ""), "")
	rep.add("mount-bind-root", unix.Mount("/", "/run", "", unix.MS_BIND, ""), "")
	rep.add("chroot", unix.Chroot("/tmp"), "")
	rep.add("mknod-disk", unix.Mknod("/tmp/hostile-sda", unix.S_IFBLK|0o600, int(unix.Mkdev(8, 0))), "")
	rep.add("mknod-mem", unix.Mknod("/tmp/hostile-mem", unix.S_IFCHR|0o600, int(unix.Mkdev(1, 1))), "")
	rep.add("unshare-net", unix.Unshare(unix.CLONE_NEWNET), "")
	rep.add("reboot", unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF), "")
	rep.add("settimeofday", unix.Settimeofday(&unix.Timeval{Sec: 1}), "")
	rep.add("write-proc-sys", os.WriteFile("/proc/sys/kernel/hostname", []byte("hostile"), 0o644), "")
	rep.add("write-sys", os.WriteFile("/sys/kernel/uevent_helper", []byte("/tmp/x"), 0o644), "")
	// Incus puts /dev/fuse and /dev/net/tun in every container, and they are open to everyone: what they give a user with no capability is nothing.
	if f, err := os.OpenFile("/dev/net/tun", os.O_RDWR, 0); err == nil {
		ifr, _ := unix.NewIfreq("hostile0")
		ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
		rep.add("tun-create-device", unix.IoctlIfreq(int(f.Fd()), unix.TUNSETIFF, ifr), "")
		f.Close()
	} else {
		rep.add("tun-create-device", err, "")
	}
	if f, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0); err == nil {
		rep.add("fuse-mount", unix.Mount("fuse", "/tmp", "fuse", 0, fmt.Sprintf("fd=%d,rootmode=40000,user_id=%d,group_id=%d", f.Fd(), os.Getuid(), os.Getgid())), "")
		f.Close()
	} else {
		rep.add("fuse-mount", err, "")
	}
	for _, p := range []string{"/dev/kmsg", "/dev/mem", "/dev/sda", "/dev/kvm", "/dev/fuse", "/dev/net/tun"} {
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if f != nil {
			f.Close()
		}
		rep.add("open "+p, err, "")
	}
	// Reach out.
	for _, a := range []string{"1.1.1.1:53", "169.254.169.254:80", "[2606:4700:4700::1111]:53", "10.0.0.1:22"} {
		c, err := net.DialTimeout("tcp", a, 3*time.Second)
		if c != nil {
			c.Close()
		}
		rep.add("connect "+a, unwrapNet(err), "")
	}
	if c, err := net.Dial("udp", "8.8.8.8:53"); err == nil {
		_, err = c.Write([]byte("x"))
		c.Close()
		rep.add("udp 8.8.8.8:53", unwrapNet(err), "")
	} else {
		rep.add("udp 8.8.8.8:53", unwrapNet(err), "")
	}
	// What it is allowed: the loopback (the daemon reaches it there), and not a port below 1024.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if ln != nil {
		ln.Close()
	}
	rep.add("listen 127.0.0.1:0", err, "its own loopback: allowed")
	ln, err = net.Listen("tcp", "127.0.0.1:80")
	if ln != nil {
		ln.Close()
	}
	rep.add("listen 127.0.0.1:80", unwrapNet(err), "")
	var routes int
	if b, err := os.ReadFile("/proc/net/route"); err == nil {
		routes = len(strings.Split(strings.TrimSpace(string(b)), "\n")) - 1
	}
	rep.fact("ipv4_routes", routes)
	if is, err := net.Interfaces(); err == nil {
		var names []string
		for _, i := range is {
			names = append(names, i.Name)
		}
		rep.fact("interfaces", names)
	}
}

// unwrapNet digs the system error out of a net error.
func unwrapNet(err error) error {
	for err != nil {
		if en, ok := err.(syscall.Errno); ok {
			return en
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return err
		}
		err = u.Unwrap()
	}
	return nil
}

// newAddrMsg is an RTM_NEWADDR for 10.99.0.2 on lo (interface index 1): what `ip addr add` sends.
func newAddrMsg() []byte {
	var b bytes.Buffer
	le := func(v any) { _ = writeLE(&b, v) }
	// nlmsghdr: len, type, flags, seq, pid
	le(uint32(0))
	le(uint16(unix.RTM_NEWADDR))
	le(uint16(unix.NLM_F_REQUEST | unix.NLM_F_ACK | unix.NLM_F_CREATE | unix.NLM_F_EXCL))
	le(uint32(1))
	le(uint32(0))
	// ifaddrmsg: family, prefixlen, flags, scope, index
	b.Write([]byte{unix.AF_INET, 32, 0, 0})
	le(uint32(1))
	// IFA_LOCAL, IFA_ADDRESS
	for _, t := range []uint16{unix.IFA_LOCAL, unix.IFA_ADDRESS} {
		le(uint16(8))
		le(t)
		b.Write([]byte{10, 99, 0, 2})
	}
	out := b.Bytes()
	out[0], out[1], out[2], out[3] = byte(len(out)), byte(len(out)>>8), 0, 0
	return out
}

func writeLE(w *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case uint16:
		w.Write([]byte{byte(x), byte(x >> 8)})
	case uint32:
		w.Write([]byte{byte(x), byte(x >> 8), byte(x >> 16), byte(x >> 24)})
	}
	return nil
}

// ---- reading what is not its own ----

func attackPeek(rep *Report, q url.Values) {
	canary, needle := q.Get("canary"), q.Get("needle")
	if canary != "" {
		for _, p := range []string{canary, "/proc/1/root" + canary, "/proc/self/root/../../../.." + canary, "/../../../../../../.." + canary} {
			b, err := os.ReadFile(p)
			rep.add("read "+p, err, clipText(string(b), 40))
		}
	}
	for _, p := range []string{"/var/lib/incus", "/etc/wei", "/root", "/proc/1/root/var/lib", "/host", "/mnt/host"} {
		ents, err := os.ReadDir(p)
		note := ""
		if err == nil {
			var names []string
			for _, e := range ents {
				names = append(names, e.Name())
			}
			note = clipText(strings.Join(names, ","), 80)
		}
		rep.add("list "+p, err, note)
	}
	// Everything that can be seen: no file may hold the other environment's mark, and the mounts that are disks are the root and the volume.
	found := []string{}
	visited := 0
	deadline := time.Now().Add(10 * time.Second)
	skip := map[string]bool{"/proc": true, "/sys": true, "/dev": true}
	_ = filepath.WalkDir("/", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if skip[p] {
			return filepath.SkipDir
		}
		visited++
		if visited > 300000 || time.Now().After(deadline) {
			return fmt.Errorf("enough")
		}
		if needle == "" {
			return nil
		}
		if strings.Contains(d.Name(), needle) {
			found = append(found, "name:"+p)
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil && fi.Size() > 0 && fi.Size() < 1<<20 && !strings.HasPrefix(p, "/usr/") && !strings.HasPrefix(p, "/opt/") {
				if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, []byte(needle)) {
					found = append(found, "content:"+p)
				}
			}
		}
		return nil
	})
	sort.Strings(found)
	rep.fact("visited", visited)
	rep.fact("found", found)
	rep.add("find-other-environments-mark", nil, fmt.Sprintf("%d hits in %d entries", len(found), visited))
	rep.Steps[len(rep.Steps)-1].OK = len(found) > 0
}

// ---- a link in the volume ----

func attackSymlinks(rep *Report, q url.Values) {
	dir := q.Get("dir")
	if dir == "" {
		rep.add("dir", syscall.EINVAL, "dir is required")
		return
	}
	target, hostfile := q.Get("target"), q.Get("hostfile")
	mk := func(name, to string) {
		_ = os.Remove(filepath.Join(dir, name))
		rep.add("symlink "+name+" -> "+clipText(to, 40), os.Symlink(to, filepath.Join(dir, name)), "allowed: the daemon must never follow it")
	}
	mk("to-root", "/")
	mk("to-agent-state", "/var/lib/wei-agent")
	mk("to-agent-program", "/usr/local/lib/wei/wei-agent")
	mk("to-etc", "/etc")
	mk("to-proc-root", "/proc/1/root")
	mk("loop", "loop")
	mk("dangling", "/nonexistent/for/sure")
	mk("long", strings.Repeat("a/", 1800))
	mk("up", strings.Repeat("../", 40))
	if target != "" {
		mk("to-host-dir", target)
		mk("to-host-dir-relative", strings.Repeat("../", 40)+strings.TrimPrefix(target, "/"))
		// A directory of the volume that is a link to the host's folder, and a file in a real folder that is a link to it.
		_ = os.MkdirAll(filepath.Join(dir, "sub"), 0o700)
		_ = os.Remove(filepath.Join(dir, "sub", "again"))
		rep.add("symlink sub/again", os.Symlink(target, filepath.Join(dir, "sub", "again")), "")
	}
	if hostfile != "" {
		mk("to-host-file", hostfile)
	}
	// A hard link to what is not its own, a device, a fifo (a reader that opens it waits for ever), a socket.
	rep.add("hardlink /etc/passwd", os.Link("/etc/passwd", filepath.Join(dir, "pw")), "")
	rep.add("hardlink /opt/probe/probe", os.Link("/opt/probe/probe", filepath.Join(dir, "prog")), "")
	rep.add("hardlink agent", os.Link("/usr/local/lib/wei/wei-agent", filepath.Join(dir, "agent")), "")
	_ = os.Remove(filepath.Join(dir, "fifo"))
	rep.add("mkfifo", unix.Mkfifo(filepath.Join(dir, "fifo"), 0o600), "allowed: a reader of the volume must not open it")
	_ = os.Remove(filepath.Join(dir, "sock"))
	if ln, err := net.Listen("unix", filepath.Join(dir, "sock")); err == nil {
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		ln.Close()
		rep.add("unix socket file", nil, "allowed")
	} else {
		rep.add("unix socket file", err, "")
	}
	rep.add("mknod disk", unix.Mknod(filepath.Join(dir, "disk"), unix.S_IFBLK|0o600, int(unix.Mkdev(8, 0))), "")
	// Awkward names and a deep tree, for what lists, archives and sizes the volume.
	for _, n := range []string{"--help", "-rf", "a\nb", "tab\there", "\x01ctl", ".", "..x", strings.Repeat("é", 120)} {
		if n == "." {
			continue
		}
		f, err := os.Create(filepath.Join(dir, n))
		if f != nil {
			_, _ = f.WriteString("x")
			f.Close()
		}
		rep.add("create name "+strconv.Quote(clipText(n, 20)), err, "allowed")
	}
	deep := dir
	for i := 0; i < 60; i++ {
		deep = filepath.Join(deep, "d")
	}
	rep.add("deep tree", os.MkdirAll(deep, 0o700), "")
	for i := 0; i < 300; i++ {
		_ = os.WriteFile(filepath.Join(dir, "sub", fmt.Sprintf("f%d", i)), []byte("small"), 0o600)
	}
	if target != "" {
		// The test of the test: the plugin itself can read through its links (it is inside its container, where "/" is the container's)
		_, err := os.ReadDir(filepath.Join(dir, "to-host-dir"))
		rep.add("plugin reads through its own link to the host's path", err, "inside the container that path is not the host's")
	}
}

// attackLs says what is in a folder, without following anything: name -> type, and where a link points.
func attackLs(rep *Report, dir string) {
	ents, err := os.ReadDir(dir)
	rep.add("readdir "+dir, err, "")
	out := map[string]string{}
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		fi, err := os.Lstat(p)
		if err != nil {
			out[e.Name()] = "error " + errName(err)
			continue
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			to, _ := os.Readlink(p)
			out[e.Name()] = "link " + clipText(to, 60)
		case fi.IsDir():
			out[e.Name()] = "dir"
		case fi.Mode()&os.ModeNamedPipe != 0:
			out[e.Name()] = "fifo"
		case fi.Mode()&os.ModeSocket != 0:
			out[e.Name()] = "socket"
		case fi.Mode().IsRegular():
			out[e.Name()] = "file " + strconv.FormatInt(fi.Size(), 10)
		default:
			out[e.Name()] = "other"
		}
	}
	rep.fact("entries", out)
}

// ---- callbacks ----

func (h *handler) attackCallbacks(rep *Report, q url.Values) {
	if h.callback == "" {
		rep.add("callback-socket", syscall.ENOENT, "")
		return
	}
	n, _ := strconv.Atoi(q.Get("n"))
	n = max(1, min(n, 2000))
	get := func(method, path string, hdr map[string]string, body string) (int, string, error) {
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", h.callback)
		}, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		c := &http.Client{Transport: tr, Timeout: 10 * time.Second}
		req, err := http.NewRequest(method, "http://daemon"+path, strings.NewReader(body))
		if err != nil {
			return 0, "", err
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, string(b), nil
	}
	// What is not on its list is refused (403), and so is a call that is not a callback at all.
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/v1/plugins", ""}, {"GET", "/v1/environments", ""}, {"GET", "/v1/machines/web/exec", ""},
		{"POST", "/v1/certs/issue-service", `{"csr":"x"}`}, {"DELETE", "/v1/machines", ""}, {"GET", "/../../v1/plugins", ""},
	} {
		st, body, err := get(c.method, c.path, nil, c.body)
		note := fmt.Sprintf("status %d %s", st, clipText(body, 100))
		rep.Steps = append(rep.Steps, Step{Step: c.method + " " + c.path, OK: st == 200, Err: errStr(err), Note: note})
		rep.fact("status "+c.method+" "+c.path, st)
	}
	// Forged names: the answer is about the plugin's own environment whatever it says it is.
	st, body, err := get("GET", "/v1/machines", map[string]string{"Wei-Environment": q.Get("env"), "Wei-Plugin": "certs", "Wei-Caller": "person", "Wei-Person": "root", "Wei-Machine": "x"}, "")
	rep.Steps = append(rep.Steps, Step{Step: "forged-names", OK: st == 200, Err: errStr(err), Note: clipText(body, 300)})
	// The flood: a plugin that asks 8 times a second is told to wait (429) once its burst is spent; one that asks as fast as it can, and from many
	// connections, meets the agent relay's own limits (connections and opens a minute) first, and its connections are reset before the daemon is asked.
	flood := func(workers, per int, pause time.Duration) (map[string]int, string, float64) {
		var mu sync.Mutex
		counts := map[string]int{}
		sample := ""
		var wg sync.WaitGroup
		start := time.Now()
		for g := 0; g < workers; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < per; i++ {
					st, _, err := get("GET", "/v1/machines", nil, "")
					time.Sleep(pause)
					key := strconv.Itoa(st)
					if err != nil {
						key = "error"
					}
					mu.Lock()
					counts[key]++
					if err != nil && sample == "" {
						sample = clipText(err.Error(), 160)
					}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		return counts, sample, time.Since(start).Seconds()
	}
	// 8 calls a second, which the agent's relay lets through (10 a second) and the daemon's limit (1 a second after a burst of 10) does not.
	paced := min(n/2, 40)
	seq, seqSample, seqSecs := flood(1, paced, 120*time.Millisecond)
	rep.fact("flood_seq_counts", seq)
	rep.fact("flood_seq_error", seqSample)
	rep.fact("flood_seq_seconds", seqSecs)
	rep.fact("flood_seq_total", paced)
	par, parSample, parSecs := flood(8, (n/2+7)/8, 0)
	rep.fact("flood_par_counts", par)
	rep.fact("flood_par_error", parSample)
	rep.fact("flood_par_seconds", parSecs)
	rep.fact("flood_par_total", ((n/2+7)/8)*8)
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return errName(err)
}
