package e2e

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.starlark.net/starlark"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

// The job queue scenarios (docs/plugins.md, "jobs"): a program in a machine runs `wei-agent job run -- COMMAND`, which waits for its turn at the
// environment's queue and can take minutes, so a scenario starts it in the background (`guest_job_start`), looks at the queue meanwhile and collects
// the exit code (`guest_job_wait`). On a real target the program runs in the machine as root through Incus, writing its output and exit code to files
// of the machine that the wait reads; a machine that stops takes the program with it, which is what the queue's lease expiry is for. On the fake target
// it is the command of the real guest agent run in this process against the machine's own plugin socket: the command it runs is the host's, and a
// machine that is halted loses the socket (its lease then runs out) while the command goes on.

// jobRun is one program started in the background.
type jobRun struct {
	done chan struct{} // the fake target: closed when the command ends
	res  *starlark.Dict
	// the real target: where the files of the program are
	env, machine, file string
}

var (
	jobRuns  sync.Map // handle -> *jobRun
	jobCount atomic.Int64
)

func (s *Session) jobSocket(env, machine string) (string, bool) {
	root, _, ok := s.fakeVolumes(env, machine)
	if !ok {
		return "", false
	}
	return filepath.Join(filepath.Dir(root), "relay", "jobs", "jobs.sock"), true
}

// fakeJob runs `wei-agent job ARGS` as the machine's agent would, and returns what a program sees.
func (s *Session) fakeJob(sock string, argv []string) *starlark.Dict {
	var out, errOut safeBuffer
	// The scenario's end stops the command, as the end of a machine's session does: no command of a scenario outlives it.
	sigs := make(chan os.Signal, 1)
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-s.ctx.Done():
			sigs <- syscall.SIGTERM
		case <-finished:
		}
	}()
	code := guest.JobMain(argv, &out, &errOut, guest.JobOptions{
		Socket:  sock,
		CmdOut:  &out,
		CmdErr:  &errOut,
		Signals: sigs,
		Env:     os.Environ(),
	})
	return dictOf("code", code, "output", out.String()+errOut.String(), "stdout", out.String(), "stderr", errOut.String())
}

// safeBuffer is a buffer that the command's two streams may write to at once.
type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// guestJob plays `wei-agent job ...` and waits for it to end.
func (s *Session) guestJob(env, machine string, argv []string, check bool, timeout time.Duration) (starlark.Value, error) {
	if len(argv) == 0 {
		return nil, errors.New("guest_job: the arguments of `wei-agent job` are run or list, and what they take")
	}
	h, err := s.guestJobStart(env, machine, argv)
	if err != nil {
		return nil, err
	}
	return s.guestJobWait(string(h.(starlark.String)), timeout, check)
}

func (s *Session) guestJobStart(env, machine string, argv []string) (starlark.Value, error) {
	if len(argv) == 0 {
		return nil, errors.New("guest_job_start: the arguments of `wei-agent job` are run or list, and what they take")
	}
	handle := fmt.Sprintf("job-%d", jobCount.Add(1))
	run := &jobRun{env: env, machine: machine, done: make(chan struct{})}
	if sock, ok := s.jobSocket(env, machine); ok {
		if _, err := os.Stat(sock); err != nil {
			// What the program would find: no socket. It is the program's own exit code, not a failure of the scenario.
			run.res = dictOf("code", 78, "output", "wei-agent job: the queue is not reachable here: no socket\n", "stdout", "", "stderr", "")
			close(run.done)
		} else {
			go func() {
				defer close(run.done)
				run.res = s.fakeJob(sock, argv)
			}()
		}
		jobRuns.Store(handle, run)
		return starlark.String(handle), nil
	}
	inst, err := s.instanceOf(env, machine)
	if err != nil {
		return nil, err
	}
	run.file = "/tmp/wei-" + handle + "-" + fmt.Sprint(time.Now().UnixNano())
	script := agentapi.InstallPath + " job " + shJoin(argv) + " > " + run.file + ".out 2>&1 </dev/null; echo $? > " + run.file + ".code\n"
	b64 := base64.StdEncoding.EncodeToString([]byte(script))
	host := "printf %s " + shQuote(b64) + " | base64 -d | incus exec " + shQuote(inst) + " -- sh -c " +
		shQuote("cat > "+run.file+".sh; nohup sh "+run.file+".sh >/dev/null 2>&1 </dev/null &") + " 2>&1\n"
	if _, err := s.hostCmd(host, true, 2*time.Minute); err != nil {
		return nil, err
	}
	jobRuns.Store(handle, run)
	return starlark.String(handle), nil
}

func (s *Session) guestJobWait(handle string, timeout time.Duration, check bool) (starlark.Value, error) {
	v, ok := jobRuns.Load(handle)
	if !ok {
		return nil, fmt.Errorf("guest_job_wait: no program was started as %q", handle)
	}
	run := v.(*jobRun)
	deadline := time.After(timeout)
	var res starlark.Value
	if run.file == "" {
		select {
		case <-run.done:
			res = run.res
		case <-deadline:
			return nil, fmt.Errorf("guest_job_wait: %s did not end within %v", handle, timeout)
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		}
	} else {
		inst, err := s.instanceOf(run.env, run.machine)
		if err != nil {
			return nil, err
		}
		for {
			r, err := s.hostCmd("incus exec "+shQuote(inst)+" -- cat "+run.file+".code 2>/dev/null </dev/null", false, time.Minute)
			if err != nil {
				return nil, err
			}
			if code := strings.TrimSpace(dictString(r.(*starlark.Dict), "output")); code != "" {
				o, err := s.hostCmd("incus exec "+shQuote(inst)+" -- cat "+run.file+".out 2>&1 </dev/null", false, time.Minute)
				if err != nil {
					return nil, err
				}
				out := dictString(o.(*starlark.Dict), "output")
				n := 0
				_, _ = fmt.Sscan(code, &n)
				res = dictOf("code", n, "output", out, "stdout", out, "stderr", "")
				break
			}
			select {
			case <-deadline:
				return nil, fmt.Errorf("guest_job_wait: %s did not end within %v", handle, timeout)
			case <-s.ctx.Done():
				return nil, s.ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	d := res.(*starlark.Dict)
	if check {
		code := 0
		if c, _, _ := d.Get(starlark.String("code")); c != nil {
			_, _ = fmt.Sscan(c.String(), &code)
		}
		if code != 0 {
			return nil, &failure{Msg: fmt.Sprintf("wei-agent job exited with %d: %s", code, strings.TrimSpace(dictString(d, "output"))), Value: d}
		}
	}
	return d, nil
}

func jobBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "guest_job", Usage: "guest_job(env, machine, *args, check=True, timeout=120)", API: true, CanFail: true,
			Doc: "Plays a program of the machine that runs `wei-agent job run|list ...` (docs/guest-agent.md, \"The job queue\") and waits for it to end: `run [--slot heavy|light] [--memory SIZE] [--cpus N] [--wait DURATION] [--name TEXT] [--require] -- COMMAND...` takes a turn at the environment's `jobs` plugin, runs COMMAND and exits with its status (75: the wait ran out, 76: a person cancelled it, 78: no queue with --require), `list` prints the queue. On a real target it runs in the machine as root through Incus; on the fake target it is the command of the machine's real guest agent over the machine's own plugin socket, and COMMAND is run by the host's shell (give it a `sh -c` script). Returns {code, output, stdout, stderr}. A non-zero exit fails unless check=False.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				list, check, timeout, err := jobArgs("guest_job", args, kwargs, true)
				if err != nil {
					return nil, err
				}
				return s.guestJob(list[0], list[1], list[2:], check, timeout)
			}},
		{Name: "guest_job_start", Usage: "guest_job_start(env, machine, *args)", API: true, CanFail: true,
			Doc: "Starts `wei-agent job ...` in the machine as `guest_job` does and returns at once with a handle for `guest_job_wait`: a job that waits for its turn, or holds a slot while its command runs, can be looked at (the queue through the plugin's `GET /v1/jobs`, `wei jobs`) while it does. On a real target the program is a background process of the machine, so halting the machine ends it; on the fake target it is a goroutine of the runner against the machine's relay socket, so halting the machine cuts it off from the queue and its lease runs out, and its command goes on.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				list, _, _, err := jobArgs("guest_job_start", args, kwargs, false)
				if err != nil {
					return nil, err
				}
				return s.guestJobStart(list[0], list[1], list[2:])
			}},
		{Name: "guest_job_wait", Usage: "guest_job_wait(handle, check=False, timeout=120)", API: true, CanFail: true,
			Doc: "Waits for a program that `guest_job_start` started to end and returns {code, output, stdout, stderr} (the exit code is what `wei-agent job run` exits with). It is an error if it does not end within timeout seconds. A non-zero exit fails only with check=True.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var handle string
				check := false
				timeout := number(120)
				if err := starlark.UnpackArgs("guest_job_wait", args, kwargs, "handle", &handle, "check?", &check, "timeout?", &timeout); err != nil {
					return nil, err
				}
				return s.guestJobWait(handle, time.Duration(float64(timeout)*float64(time.Second)), check)
			}},
	}
}

// jobArgs reads env, machine, the arguments of wei-agent job and the keywords check= and timeout=.
func jobArgs(name string, args starlark.Tuple, kwargs []starlark.Tuple, own bool) ([]string, bool, time.Duration, error) {
	keys := []string{}
	if own {
		keys = []string{"check", "timeout"}
	}
	mine, rest, err := requestKw(kwargs, keys...)
	if err != nil {
		return nil, false, 0, err
	}
	if len(rest) > 0 {
		return nil, false, 0, fmt.Errorf("%s takes the machine's environment and name, then the arguments of wei-agent job%s", name, map[bool]string{true: ", then check= and timeout=", false: ""}[own])
	}
	list, err := stringArgs(args)
	if err != nil {
		return nil, false, 0, err
	}
	if len(list) < 3 {
		return nil, false, 0, fmt.Errorf("%s(env, machine, *args): the arguments of wei-agent job follow the machine", name)
	}
	timeout := 120 * time.Second
	if v, ok := mine["timeout"]; ok {
		f, ok := starlark.AsFloat(v)
		if !ok {
			return nil, false, 0, fmt.Errorf("%s: timeout= is a number of seconds", name)
		}
		timeout = time.Duration(f * float64(time.Second))
	}
	return list, boolOr(mine, "check", true), timeout, nil
}
