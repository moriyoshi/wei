//go:build !windows

package guest

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// RunJob is the detached runner: the process that owns one job. It runs the
// command, records its output and exit status in the job directory itself, and
// so lets the agent restart or be upgraded without disturbing the job.
func RunJob(dir string) error {
	// Detached from the agent's terminal and signals; SIGHUP must not kill a
	// job when whoever started the agent goes away.
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
	sigc := make(chan os.Signal, 4)
	signal.Notify(sigc, syscall.SIGUSR1, syscall.SIGTERM, syscall.SIGINT)
	_ = os.Chdir("/")

	var meta jobMeta
	if err := readJSONFile(filepath.Join(dir, fileJobMeta), &meta); err != nil {
		return fmt.Errorf("read job metadata: %w", err)
	}
	var spec api.JobSpec
	if err := readJSONFile(filepath.Join(dir, fileSpec), &spec); err != nil {
		return fmt.Errorf("read job spec: %w", err)
	}
	r := &runner{dir: dir, meta: meta, spec: spec}
	r.st = jobStatus{
		Format:    jobFormat,
		RunnerPID: os.Getpid(),
		BootID:    bootID(),
	}
	if ps, err := readProcStat(os.Getpid()); err == nil {
		r.st.RunnerStart = ps.StartTime
	}
	r.st.ID = meta.ID
	r.st.User = spec.User
	r.st.Created = meta.Created
	r.st.State = api.JobRunning
	r.st.Started = time.Now().UTC()
	return r.run(sigc)
}

func (r *runner) run(sigc chan os.Signal) error {
	f, err := os.OpenFile(filepath.Join(r.dir, fileEvents), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return r.fail(err)
	}
	limit := r.spec.MaxOutputBytes
	if limit <= 0 {
		limit = api.DefaultOutputLimit
	}
	r.rec = &recorder{f: f, limit: limit}

	// Announce the runner before doing anything slow so the server can tell a
	// started runner from one that never got going.
	if err := r.flush(); err != nil {
		return r.fail(err)
	}

	cmd, err := r.buildCommand()
	if err != nil {
		return r.fail(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return r.fail(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return r.fail(err)
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	if err := cmd.Start(); err != nil {
		outW.Close()
		errW.Close()
		return r.fail(fmt.Errorf("start: %w", err))
	}
	outW.Close()
	errW.Close()
	pid := cmd.Process.Pid
	r.st.ChildPID = pid
	_ = r.flush()

	var readers sync.WaitGroup
	for _, p := range []struct {
		f      *os.File
		stream string
	}{{outR, api.StreamStdout}, {errR, api.StreamStderr}} {
		readers.Add(1)
		go func() {
			defer readers.Done()
			defer p.f.Close()
			buf := make([]byte, api.MaxEventData)
			for {
				n, err := p.f.Read(buf)
				if n > 0 {
					r.rec.add(p.stream, buf[:n])
				}
				if err != nil {
					return
				}
			}
		}()
	}

	type waitResult struct {
		state *os.ProcessState
		err   error
	}
	exited := make(chan waitResult, 1)
	go func() {
		ps, err := cmd.Process.Wait()
		exited <- waitResult{ps, err}
	}()

	// Two different reasons to stop the job's process group:
	//   cancel:    someone asked (SIGUSR1 or the cancel file). Result: canceled.
	//   terminate: SIGTERM/SIGINT from the system, typically init shutting the
	//              guest down. Result: lost, because the job did not finish on
	//              its own terms and nobody asked for that.
	// Both use one deadline for the whole group; nothing may outlive it.
	cancelRequested := false
	terminated := ""
	stopping := false
	var stopDeadline time.Time
	var killTimer *time.Timer
	beginStop := func(grace time.Duration) {
		if stopping {
			return // the first deadline stands
		}
		stopping = true
		stopDeadline = time.Now().Add(grace)
		// The process group, not just the child: provisioners spawn trees.
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		killTimer = time.AfterFunc(grace, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	}
	startCancel := func() {
		cancelRequested = true
		grace := api.DefaultCancelGrace
		if b, err := os.ReadFile(filepath.Join(r.dir, fileCancel)); err == nil {
			if s, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64); err == nil && s >= 0 {
				grace = min(time.Duration(s*float64(time.Second)), api.MaxCancelGrace)
			}
		}
		beginStop(grace)
	}
	terminate := func(sig os.Signal) {
		if _, err := os.Stat(filepath.Join(r.dir, fileCancel)); err == nil {
			startCancel() // a cancel was requested and this signal merely raced it
			return
		}
		if terminated == "" {
			terminated = sig.String()
		}
		beginStop(terminateGrace)
	}
	// A cancel that arrived before this runner existed.
	if _, err := os.Stat(filepath.Join(r.dir, fileCancel)); err == nil {
		startCancel()
	}

	var res waitResult
wait:
	for {
		select {
		case sig := <-sigc:
			if sig == syscall.SIGUSR1 {
				startCancel()
			} else {
				terminate(sig)
			}
		case res = <-exited:
			break wait
		}
	}
	if killTimer != nil {
		killTimer.Stop()
	}

	drained := make(chan struct{})
	go func() { readers.Wait(); close(drained) }()
	drainBy := time.Now().Add(drainGrace)

	// The main process is gone. If the group was told to stop, give what is
	// left of the one deadline to well-behaved members, then kill the rest and
	// confirm they are gone before the job is declared finished: a caller that
	// sees "canceled" must be able to trust that nothing is still running.
	// Without a stop request, background members are left alone on purpose.
	if stopping {
		for groupAlive(pid) > 0 && time.Now().Before(stopDeadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if groupAlive(pid) > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			for i := 0; i < 80 && groupAlive(pid) > 0; i++ {
				time.Sleep(25 * time.Millisecond)
			}
		}
	}

	// Collect what the process left in the pipes, but never wait for a
	// background process that keeps them open.
	select {
	case <-drained:
	case <-time.After(max(time.Until(drainBy), 0)):
	}

	r.rec.close()
	r.fillCounters()
	r.st.Finished = time.Now().UTC()
	switch {
	case res.err != nil:
		r.st.State = api.JobFailed
		r.st.Error = res.err.Error()
	default:
		code := res.state.ExitCode()
		ws, _ := res.state.Sys().(syscall.WaitStatus)
		switch {
		case cancelRequested:
			r.st.State = api.JobCanceled
		case code == 0:
			// Finishing cleanly on its own is success even if the system was
			// shutting down at the time.
			r.st.State = api.JobSucceeded
		case terminated != "":
			r.st.State = api.JobLost
			r.st.Error = "interrupted: the job was terminated by the system (" + terminated + "), for example because the machine is shutting down"
		default:
			r.st.State = api.JobFailed
		}
		if ws.Signaled() {
			r.st.Signal = ws.Signal().String()
		} else {
			r.st.ExitCode = &code
		}
	}
	r.cleanup()
	if err := r.flush(); err != nil {
		return err
	}
	// A daemon started by the job may still hold the pipes. Keep reading so
	// it does not die of SIGPIPE when it next writes; the output is dropped.
	<-drained
	return nil
}

func (r *runner) buildCommand() (*exec.Cmd, error) {
	spec := &r.spec
	var (
		u   *user.User
		err error
	)
	if spec.User != "" {
		if u, err = user.Lookup(spec.User); err != nil {
			return nil, fmt.Errorf("user %q: %w", spec.User, err)
		}
	} else if u, err = user.LookupId(strconv.Itoa(os.Geteuid())); err != nil {
		u = &user.User{Uid: strconv.Itoa(os.Geteuid()), Gid: strconv.Itoa(os.Getegid()), Username: "root", HomeDir: "/"}
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)

	var cred *syscall.Credential
	if spec.User != "" && (uid != os.Geteuid() || gid != os.Getegid()) {
		if os.Geteuid() != 0 {
			return nil, fmt.Errorf("cannot run as %q: agent is not root", spec.User)
		}
	}
	if os.Geteuid() == 0 && spec.User != "" {
		cred = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
		if ids, err := u.GroupIds(); err == nil {
			for _, s := range ids {
				if g, err := strconv.Atoi(s); err == nil {
					cred.Groups = append(cred.Groups, uint32(g))
				}
			}
		}
		if len(cred.Groups) == 0 {
			cred.Groups = []uint32{uint32(gid)}
		}
	}

	home := u.HomeDir
	if home == "" {
		home = "/"
	}
	shell := userShell(u.Username)
	env := map[string]string{
		"PATH":    toolPath,
		"HOME":    home,
		"USER":    u.Username,
		"LOGNAME": u.Username,
		"SHELL":   shell,
		"TERM":    "dumb",
	}
	for k, v := range spec.Env {
		env[k] = v
	}

	dir := spec.Dir
	if dir == "" {
		dir = home
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			dir = "/"
		}
	} else if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		// Starting the program in it would fail with "not a directory" or "no
		// such file" and name the program: say which directory it is.
		switch {
		case err == nil:
			return nil, fmt.Errorf("the working directory %s is a file, not a directory", dir)
		case os.IsNotExist(err):
			return nil, fmt.Errorf("the working directory %s does not exist", dir)
		}
		return nil, fmt.Errorf("the working directory %s can't be used: %v", dir, err)
	}

	var argv []string
	if len(spec.Argv) > 0 {
		argv = append(append([]string{}, spec.Argv...), spec.Args...)
	} else {
		// The script goes into a directory only the job's user can enter, not
		// the agent's state directory, which is root-only.
		sd, err := os.MkdirTemp("", "wei-job-")
		if err != nil {
			return nil, err
		}
		r.st.ScriptDir = sd
		if os.Geteuid() == 0 {
			if err := os.Chown(sd, uid, gid); err != nil {
				return nil, err
			}
		}
		path := filepath.Join(sd, "script")
		if err := os.WriteFile(path, []byte(spec.Script), 0o400); err != nil {
			return nil, err
		}
		if os.Geteuid() == 0 {
			if err := os.Chown(path, uid, gid); err != nil {
				return nil, err
			}
		}
		// Run through the interpreter rather than exec'ing the file, so a
		// noexec /tmp does not matter. This follows the kernel's #! rules.
		interp, arg := parseShebang(spec.Script)
		argv = []string{interp}
		if arg != "" {
			argv = append(argv, arg)
		}
		argv = append(argv, path)
		argv = append(argv, spec.Args...)
	}
	// Resolve argv[0] with the job's PATH, not the agent's.
	bin := argv[0]
	if !strings.Contains(bin, "/") {
		found := ""
		for _, d := range strings.Split(env["PATH"], ":") {
			p := filepath.Join(d, bin)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				found = p
				break
			}
		}
		if found == "" {
			return nil, fmt.Errorf("%s: executable file not found in PATH", bin)
		}
		bin = found
	}
	cmd := &exec.Cmd{Path: bin, Args: argv, Dir: dir}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		// A session of its own gives the job a process group (for tree-wide
		// signals) and no controlling terminal.
		Setsid:     true,
		Credential: cred,
	}
	return cmd, nil
}

// parseShebang returns the interpreter and optional single argument from a
// leading #! line, defaulting to /bin/sh. The kernel passes everything after
// the interpreter as one argument, and so do we.
func parseShebang(script string) (interp, arg string) {
	if !strings.HasPrefix(script, "#!") {
		return "/bin/sh", ""
	}
	line := script[2:]
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if line == "" {
		return "/bin/sh", ""
	}
	if i := strings.IndexAny(line, " \t"); i >= 0 {
		return line[:i], strings.TrimSpace(line[i+1:])
	}
	return line, ""
}

func userShell(name string) string {
	b, err := os.ReadFile("/etc/passwd")
	if err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Split(l, ":")
			if len(f) >= 7 && f[0] == name && f[6] != "" {
				return f[6]
			}
		}
	}
	return "/bin/sh"
}
