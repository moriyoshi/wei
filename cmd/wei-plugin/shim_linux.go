//go:build linux

package main

import (
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// The shim is how a third party's plugin starts (.agents/docs/design/third-party-plugins.md, "The sandbox"): the guest agent starts it as root, it gives the
// plugin's data folders to the plugin's account, takes from itself what a program of a stranger must not have, and becomes the account, then
// executes the publisher's command. Nothing here is the publisher's: the argument list is the daemon's (plugin.SandboxArgv), and what follows
// `--` is the manifest's command.
//
//	shim run --uid N --gid N --nproc N [--fsize BYTES] [--chown PATH]... [--setting NAME=VALUE]... -- COMMAND [ARG]...
//
// A setting is the plugin's own, typed and bounded by its manifest and checked by the daemon before it is given here; the shim puts it in the plugin's
// environment as WEI_SETTING_<NAME> (upper case, - as _), after what the agent's job had, so that a setting can't be shadowed.
const (
	prSetNoNewPrivs = 38 // PR_SET_NO_NEW_PRIVS
	prCapbsetDrop   = 24 // PR_CAPBSET_DROP
	maxCap          = 63
	maxFDs          = 4096
	nofileLimit     = 1024
	accountHome     = "/var/lib/wei-plugin"
)

var settingName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)

type shimArgs struct {
	uid, gid, nproc int
	fsize           int64
	chown           []string
	settings        []string // NAME=VALUE
	command         []string
}

func parseShim(args []string) (shimArgs, error) {
	a := shimArgs{uid: -1, gid: -1, nproc: -1}
	if len(args) == 0 || args[0] != "run" {
		return a, fmt.Errorf("the shim has one mode, run")
	}
	i := 1
	need := func(flag string) (string, error) {
		if i+1 >= len(args) {
			return "", fmt.Errorf("%s takes a value", flag)
		}
		i++
		return args[i], nil
	}
	for ; i < len(args); i++ {
		switch f := args[i]; f {
		case "--":
			a.command = args[i+1:]
			i = len(args)
		case "--uid", "--gid", "--nproc", "--fsize", "--chown", "--setting":
			v, err := need(f)
			if err != nil {
				return a, err
			}
			switch f {
			case "--setting":
				name, _, ok := strings.Cut(v, "=")
				if !ok || !settingName.MatchString(name) {
					return a, fmt.Errorf("--setting %q is not NAME=VALUE with a name of lower-case letters, digits and hyphens", v)
				}
				a.settings = append(a.settings, v)
			case "--chown":
				if v == "" || v[0] != '/' {
					return a, fmt.Errorf("--chown %q is not an absolute path", v)
				}
				a.chown = append(a.chown, v)
			case "--fsize":
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil || n <= 0 {
					return a, fmt.Errorf("--fsize %q is not a number of bytes", v)
				}
				a.fsize = n
			default:
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 {
					return a, fmt.Errorf("%s %q is not a number", f, v)
				}
				switch f {
				case "--uid":
					a.uid = n
				case "--gid":
					a.gid = n
				default:
					a.nproc = n
				}
			}
		default:
			return a, fmt.Errorf("%q is not a flag of the shim", f)
		}
	}
	if a.uid <= 0 || a.gid <= 0 {
		return a, fmt.Errorf("--uid and --gid are required and are not root's")
	}
	if a.nproc < 1 {
		return a, fmt.Errorf("--nproc is required")
	}
	if len(a.command) == 0 || a.command[0] == "" || a.command[0][0] != '/' {
		return a, fmt.Errorf("the command is missing or is not an absolute path")
	}
	return a, nil
}

func prctl(op, a2, a3 uintptr) error {
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, op, a2, a3, 0, 0, 0); e != 0 {
		return e
	}
	return nil
}

// runShim is the shim's `run` mode. It returns only when it could not become the plugin: the exit status is 126, with the reason on the standard
// error, which the daemon reads as the plugin's failure.
func runShim(args []string) int {
	// no_new_privs and the capability bounding set belong to a thread, and the program is started by the thread that calls exec. A goroutine
	// that the Go runtime moves to another thread between become() and exec would start the plugin with neither (found on a real Incus: the
	// hostile program saw NoNewPrivs 0 once in many runs). Pinned here, and never let go: exec follows.
	runtime.LockOSThread()
	a, err := parseShim(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "shim:", err)
		return 2
	}
	if err := a.become(); err != nil {
		fmt.Fprintln(os.Stderr, "shim:", err)
		return 126
	}
	env := os.Environ()
	if len(a.chown) > 0 {
		env = append(env, "WEI_PLUGIN_DATA="+a.chown[0])
	}
	env = append(env, "HOME="+accountHome)
	for _, kv := range a.settings {
		name, value, _ := strings.Cut(kv, "=")
		env = append(env, "WEI_SETTING_"+strings.ToUpper(strings.ReplaceAll(name, "-", "_"))+"="+value)
	}
	if err := syscall.Exec(a.command[0], a.command, env); err != nil {
		fmt.Fprintf(os.Stderr, "shim: %s: %v\n", a.command[0], err)
		return 126
	}
	return 126
}

// become does what the shim is for, in the order that leaves nothing to undo: the data folders (root's work), the limits, the capabilities, then the
// account.
func (a shimArgs) become() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("the shim is started as root by the agent, and is %d", os.Geteuid())
	}
	for _, d := range a.chown {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		fi, err := os.Lstat(d)
		if err != nil || !fi.IsDir() {
			return fmt.Errorf("%s is not a folder", d)
		}
		if err := os.Lchown(d, a.uid, a.gid); err != nil {
			return fmt.Errorf("giving %s to the plugin's account: %w", d, err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	setlimit := func(res int, cur uint64) error {
		return syscall.Setrlimit(res, &syscall.Rlimit{Cur: cur, Max: cur})
	}
	for _, l := range []struct {
		res int
		v   uint64
	}{{syscall.RLIMIT_NOFILE, nofileLimit}, {syscall.RLIMIT_CORE, 0}, {unix.RLIMIT_NPROC, uint64(a.nproc)}} {
		if err := setlimit(l.res, l.v); err != nil {
			return fmt.Errorf("a limit of the plugin: %w", err)
		}
	}
	if a.fsize > 0 {
		if err := setlimit(syscall.RLIMIT_FSIZE, uint64(a.fsize)); err != nil {
			return fmt.Errorf("a limit of the plugin: %w", err)
		}
	}
	// No capability at all in the bounding set: not after a setuid back to root, not through a file that has some.
	for c := uintptr(0); c <= maxCap; c++ {
		if err := prctl(prCapbsetDrop, c, 0); err != nil {
			if err == syscall.EINVAL {
				break // past the last capability this kernel knows
			}
			return fmt.Errorf("dropping capability %d: %w", c, err)
		}
	}
	if err := prctl(prSetNoNewPrivs, 1, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	// Whatever the agent left open, the plugin does not get: the descriptors above 2 are closed on exec.
	for fd := 3; fd < maxFDs; fd++ {
		syscall.CloseOnExec(fd)
	}
	syscall.Umask(0o077)
	if err := syscall.Setgroups(nil); err != nil {
		return err
	}
	if err := syscall.Setgid(a.gid); err != nil {
		return err
	}
	if err := syscall.Setuid(a.uid); err != nil {
		return err
	}
	if syscall.Getuid() != a.uid || syscall.Geteuid() != a.uid || syscall.Getgid() != a.gid || syscall.Getegid() != a.gid {
		return fmt.Errorf("could not become uid %d", a.uid)
	}
	if err := syscall.Setuid(0); err == nil {
		return fmt.Errorf("the plugin's account can become root again")
	}
	return nil
}
