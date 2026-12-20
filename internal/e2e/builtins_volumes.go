package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"go.starlark.net/starlark"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

// The volumes scenarios (docs/volumes.md) look at a machine from outside the daemon: what the guest agent wrote into its file system,
// and what a program in it gets from `wei-agent volume`. On a real target that is `incus exec`; on the fake target the guest agent is
// the real one in the daemon's process, writing under a folder of the target, and the scenario reads and runs here.

// volumePaths is implemented by a target whose machines' file systems are folders of the runner's computer (the fake target).
type volumePaths interface {
	// VolumesDir holds "<env>.<machine>/fs" (the machine's paths) and "<env>.<machine>/volumes/volumes.sock" (the agent's socket).
	VolumesDir() string
}

func (s *Session) fakeVolumes(env, machine string) (root, sock string, ok bool) {
	vp, ok := s.target.(volumePaths)
	if !ok {
		return "", "", false
	}
	d := filepath.Join(vp.VolumesDir(), env+"."+machine)
	return filepath.Join(d, "fs"), filepath.Join(d, "volumes", agentapi.VolumesSocketName), true
}

func noFile(kind, link string) starlark.Value {
	return dictOf("exists", false, "kind", kind, "mode", "", "owner", "", "link", link, "fstype", "", "content", "")
}

// guestFile says what is at a path of the machine: whether it is there, what kind it is, its permissions, its owner, where a link
// points, which file system it is on, and (of a regular file, through links) its contents.
func (s *Session) guestFile(env, machine, path string) (starlark.Value, error) {
	if !strings.HasPrefix(path, "/") {
		return nil, errors.New("the path must be absolute")
	}
	if root, _, ok := s.fakeVolumes(env, machine); ok {
		full := filepath.Join(root, path)
		li, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			return noFile("", ""), nil
		}
		if err != nil {
			return nil, err
		}
		link := ""
		if li.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(full)
		}
		st, serr := os.Stat(full)
		if serr != nil {
			return noFile("dangling", link), nil // a link that leads nowhere
		}
		kind, content := "file", ""
		if st.IsDir() {
			kind = "dir"
		} else {
			b, err := os.ReadFile(full)
			if err != nil {
				return nil, err
			}
			content = string(b)
		}
		owner := ""
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			owner = fmt.Sprint(sys.Uid)
		}
		return dictOf("exists", true, "kind", kind, "mode", fmt.Sprintf("%o", st.Mode().Perm()), "owner", owner, "link", link, "fstype", "", "content", content), nil
	}
	inst, err := s.instanceOf(env, machine)
	if err != nil {
		return nil, err
	}
	script := `p=` + shQuote(path) + `
if [ ! -e "$p" ] && [ ! -L "$p" ]; then echo MISSING; exit 0; fi
if [ ! -e "$p" ]; then echo DANGLING; echo "LINK $(readlink "$p")"; exit 0; fi
echo "STAT $(stat -L -c '%F|%a|%U' "$p")"
echo "LINK $(readlink "$p")"
echo "FS $(stat -f -L -c %T "$p")"
echo DATA
if [ -f "$p" ]; then cat "$p"; fi`
	v, err := s.hostCmd("incus exec "+shQuote(inst)+" -- sh -c "+shQuote(script)+" </dev/null", true, 60*time.Second)
	if err != nil {
		return nil, err
	}
	out := dictString(v.(*starlark.Dict), "output")
	if strings.HasPrefix(out, "MISSING") {
		return noFile("", ""), nil
	}
	if strings.HasPrefix(out, "DANGLING") {
		link := ""
		if l := strings.SplitN(out, "\n", 3); len(l) > 1 {
			link = strings.TrimPrefix(l[1], "LINK ")
		}
		return noFile("dangling", link), nil
	}
	head, content, _ := strings.Cut(out, "\nDATA\n")
	var kind, mode, owner, link, fstype string
	for _, l := range strings.Split(head, "\n") {
		switch {
		case strings.HasPrefix(l, "STAT "):
			f := strings.SplitN(strings.TrimPrefix(l, "STAT "), "|", 3)
			if len(f) == 3 {
				kind, mode, owner = "file", f[1], f[2]
				if strings.Contains(f[0], "directory") {
					kind = "dir"
				}
			}
		case strings.HasPrefix(l, "LINK "):
			link = strings.TrimPrefix(l, "LINK ")
		case strings.HasPrefix(l, "FS "):
			fstype = strings.TrimPrefix(l, "FS ")
		}
	}
	return dictOf("exists", true, "kind", kind, "mode", mode, "owner", owner, "link", link, "fstype", fstype, "content", content), nil
}

// guestVolumeCLI runs `wei-agent volume ...` in the machine, as root (the agent's socket is for root), and returns {code, output}.
func (s *Session) guestVolumeCLI(env, machine string, argv []string, check bool) (starlark.Value, error) {
	if _, sock, ok := s.fakeVolumes(env, machine); ok {
		var so, se bytes.Buffer
		code := guest.VolumeMain(append([]string{"--socket", sock}, argv...), &so, &se, func(string) string { return "" })
		res := dictOf("code", code, "output", so.String()+se.String())
		if check && code != 0 {
			return nil, &failure{Msg: fmt.Sprintf("wei-agent volume %s exited with %d: %s", strings.Join(argv, " "), code, strings.TrimSpace(se.String())), Value: res}
		}
		return res, nil
	}
	inst, err := s.instanceOf(env, machine)
	if err != nil {
		return nil, err
	}
	return s.hostCmd("incus exec "+shQuote(inst)+" -- "+shQuote(agentapi.InstallPath)+" volume "+shJoin(argv)+" 2>&1 </dev/null", check, 3*time.Minute)
}

// guestVolumeJob is a `wei-agent volume` that was started and is still waiting (for a person to answer a request, say).
type guestVolumeJob struct {
	argv []string
	done chan struct{}
	res  starlark.Value
	err  error
}

func (s *Session) startGuestVolume(env, machine string, argv []string) string {
	j := &guestVolumeJob{argv: argv, done: make(chan struct{})}
	s.mu.Lock()
	if s.volumeJobs == nil {
		s.volumeJobs = map[string]*guestVolumeJob{}
	}
	h := fmt.Sprintf("guest-volume-%d", len(s.volumeJobs)+1)
	s.volumeJobs[h] = j
	s.mu.Unlock()
	go func() {
		defer close(j.done)
		j.res, j.err = s.guestVolumeCLI(env, machine, argv, false)
	}()
	return h
}

func (s *Session) waitGuestVolume(h string, timeout time.Duration, check bool) (starlark.Value, error) {
	s.mu.Lock()
	j := s.volumeJobs[h]
	s.mu.Unlock()
	if j == nil {
		return nil, fmt.Errorf("guest_volume_wait: %q is not a handle from guest_volume_start", h)
	}
	select {
	case <-j.done:
	case <-time.After(timeout):
		return nil, fmt.Errorf("wei-agent volume %s did not end within %s", strings.Join(j.argv, " "), timeout)
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
	if j.err != nil {
		return nil, j.err
	}
	if d, ok := j.res.(*starlark.Dict); ok && check {
		if c, _, _ := d.Get(starlark.String("code")); c != nil && c.String() != "0" {
			return nil, &failure{Msg: fmt.Sprintf("wei-agent volume %s failed", strings.Join(j.argv, " ")), Value: d}
		}
	}
	return j.res, nil
}

func volumeBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "guest_volume_start", Usage: "guest_volume_start(env, machine, *args)", API: true, CanFail: true,
			Doc: "Starts `wei-agent volume ...` in the machine as guest_volume does, but does not wait for it: a request for a volume waits for a person's answer, which the scenario gives through the API while it waits. Returns a handle for guest_volume_wait.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if len(kwargs) > 0 {
					return nil, errors.New("guest_volume_start takes the machine's environment and name, then the arguments of wei-agent volume")
				}
				list, err := stringArgs(args)
				if err != nil {
					return nil, err
				}
				if len(list) < 3 {
					return nil, errors.New("guest_volume_start(env, machine, *args): the arguments of wei-agent volume follow the machine")
				}
				return starlark.String(s.startGuestVolume(list[0], list[1], list[2:])), nil
			}},
		{Name: "guest_volume_wait", Usage: "guest_volume_wait(handle, timeout=150, check=True)", API: true, CanFail: true,
			Doc: "Waits for what guest_volume_start began to end and returns {code, output} as guest_volume does. A non-zero exit fails unless check=False.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var h string
				timeout := 150
				check := true
				if err := starlark.UnpackArgs("guest_volume_wait", args, kwargs, "handle", &h, "timeout?", &timeout, "check?", &check); err != nil {
					return nil, err
				}
				return s.waitGuestVolume(h, time.Duration(timeout)*time.Second, check)
			}},
		{Name: "guest_file", Usage: "guest_file(env, machine, path)", API: true, CanFail: true,
			Doc: "Looks at a path of the machine from outside (through Incus on a real target; on the fake target, in the folder where the guest agent writes the machine's files) and returns {exists, kind (file, dir, dangling, or empty), mode (octal, of what a link leads to), owner, link (where the path points, when it is a link), fstype (the file system's type, on a real target: tmpfs for a secret), content (of a regular file)}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, path string
				if err := starlark.UnpackArgs("guest_file", args, kwargs, "env", &env, "machine", &machine, "path", &path); err != nil {
					return nil, err
				}
				return s.guestFile(env, machine, path)
			}},
		{Name: "guest_volume", Usage: "guest_volume(env, machine, *args, check=True)", API: true, CanFail: true,
			Doc: "Plays a program of the machine that runs `wei-agent volume ...` (mount NAME [PATH], unmount NAME, list), as root, in the machine (through Incus on a real target; on the fake target here, against the machine's real socket). Returns {code, output}: the output is what the program printed, to the terminal and to the error stream.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				mine, rest, err := requestKw(kwargs, "check")
				if len(rest) > 0 {
					return nil, errors.New("guest_volume takes the machine's environment and name, then the arguments of wei-agent volume, then check=")
				}
				if err != nil {
					return nil, err
				}
				list, err := stringArgs(args)
				if err != nil {
					return nil, err
				}
				if len(list) < 3 {
					return nil, errors.New("guest_volume(env, machine, *args): the arguments of wei-agent volume follow the machine")
				}
				return s.guestVolumeCLI(list[0], list[1], list[2:], boolOr(mine, "check", true))
			}},
	}
}
