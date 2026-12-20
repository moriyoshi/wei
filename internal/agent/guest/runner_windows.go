//go:build windows

package guest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// cancelPoll is how often the runner looks for the cancel file; Windows has no
// signal to send it.
const cancelPoll = 200 * time.Millisecond

// RunJob is the detached runner: the process that owns one job. It runs the
// command in a job object, so that the whole tree can be ended together,
// records its output and exit status in the job directory itself, and so lets
// the agent restart or be upgraded without disturbing the job.
func RunJob(dir string) error {
	_ = os.Chdir(`C:\`)
	var meta jobMeta
	if err := readJSONFile(filepath.Join(dir, fileJobMeta), &meta); err != nil {
		return fmt.Errorf("read job metadata: %w", err)
	}
	var spec api.JobSpec
	if err := readJSONFile(filepath.Join(dir, fileSpec), &spec); err != nil {
		return fmt.Errorf("read job spec: %w", err)
	}
	r := &runner{dir: dir, meta: meta, spec: spec}
	r.st = jobStatus{Format: jobFormat, RunnerPID: os.Getpid(), BootID: bootID()}
	if start, _, err := processStart(os.Getpid()); err == nil {
		r.st.RunnerStart = start
	}
	r.st.ID = meta.ID
	r.st.User = spec.User
	r.st.Created = meta.Created
	r.st.State = api.JobRunning
	r.st.Started = time.Now().UTC()
	return r.run()
}

func (r *runner) run() error {
	f, err := os.OpenFile(filepath.Join(r.dir, fileEvents), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return r.fail(err)
	}
	limit := r.spec.MaxOutputBytes
	if limit <= 0 {
		limit = api.DefaultOutputLimit
	}
	r.rec = &recorder{f: f, limit: limit}
	if err := r.flush(); err != nil {
		return r.fail(err)
	}

	cmd, id, err := r.buildCommand()
	if err != nil {
		return r.fail(err)
	}
	if id != nil {
		defer id.Close()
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

	job, err := newJobObject()
	if err != nil {
		return r.fail(err)
	}
	defer job.close()
	// The process starts suspended and joins the job before it runs, so that
	// nothing it starts can be outside it.
	if err := cmd.Start(); err != nil {
		outW.Close()
		errW.Close()
		return r.fail(fmt.Errorf("start: %w", err))
	}
	outW.Close()
	errW.Close()
	pid := cmd.Process.Pid
	r.st.ChildPID = pid
	if err := job.add(pid); err != nil {
		cmd.Process.Kill()
		return r.fail(fmt.Errorf("put the process in a job object: %w", err))
	}
	if h, err := windows.OpenProcess(windows.PROCESS_SUSPEND_RESUME, false, uint32(pid)); err == nil {
		err = resumeProcess(h)
		windows.CloseHandle(h)
		if err != nil {
			job.terminate()
			return r.fail(fmt.Errorf("start the process: %w", err))
		}
	} else {
		job.terminate()
		return r.fail(fmt.Errorf("start the process: %w", err))
	}
	_ = r.flush()

	// Programs write to a pipe in the OEM code page unless told otherwise; our
	// scripts tell PowerShell and cmd to write UTF-8, but a program inside a
	// script prints in the OEM code page anyway. Either way the output has to
	// reach the host as UTF-8.
	cp := oemCodePage()
	var readers sync.WaitGroup
	for _, p := range []struct {
		f      *os.File
		stream string
	}{{outR, api.StreamStdout}, {errR, api.StreamStderr}} {
		readers.Add(1)
		go func() {
			defer readers.Done()
			defer p.f.Close()
			src := utf8OrCodePage(p.f, cp)
			buf := make([]byte, api.MaxEventData)
			for {
				n, err := src.Read(buf)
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

	// Cancel: the agent writes the cancel file. The whole tree is ended at
	// once: Windows has no polite signal for a process without a window, so
	// the grace of a cancel request has no meaning here.
	cancelRequested := false
	cancelFile := filepath.Join(r.dir, fileCancel)
	tick := time.NewTicker(cancelPoll)
	defer tick.Stop()
	var res waitResult
wait:
	for {
		select {
		case <-tick.C:
			if !cancelRequested {
				if _, err := os.Stat(cancelFile); err == nil {
					cancelRequested = true
					_ = job.terminate()
				}
			}
		case res = <-exited:
			break wait
		}
	}
	if cancelRequested {
		// A caller that sees "canceled" must be able to trust that nothing is
		// still running.
		for i := 0; i < 200 && job.active() > 0; i++ {
			time.Sleep(25 * time.Millisecond)
		}
	}

	drained := make(chan struct{})
	go func() { readers.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(drainGrace):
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
		switch {
		case cancelRequested:
			r.st.State = api.JobCanceled
		case code == 0:
			r.st.State = api.JobSucceeded
		default:
			r.st.State = api.JobFailed
		}
		r.st.ExitCode = &code
	}
	r.cleanup()
	if err := r.flush(); err != nil {
		return err
	}
	// A program the job started may still hold the pipes; keep reading so that
	// it doesn't fail on its next write. The output is dropped.
	<-drained
	return nil
}

// buildCommand prepares the process of the job, suspended, and the identity it
// runs as (nil for LocalSystem, the agent's own).
func (r *runner) buildCommand() (*exec.Cmd, *winIdentity, error) {
	spec := &r.spec
	var id *winIdentity
	env := os.Environ()
	home := ""
	if spec.User != "" {
		var err error
		if id, err = openIdentity(spec.User); err != nil {
			return nil, nil, err
		}
		env, home = id.Env, id.Profile
	}
	ok := false
	defer func() {
		if !ok && id != nil {
			id.Close()
		}
	}()
	env = mergeEnv(env, spec.Env)

	dir := filepath.Clean(spec.Dir)
	if spec.Dir == "" {
		dir = home
		if st, err := os.Stat(dir); dir == "" || err != nil || !st.IsDir() {
			dir = `C:\`
		}
	} else if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		// Say which directory it is, not the program that failed to start in it.
		if err == nil {
			return nil, nil, fmt.Errorf("the working directory %s is a file, not a directory", dir)
		}
		return nil, nil, fmt.Errorf("the working directory %s can't be used: %v", dir, err)
	}
	sys32, _ := windows.GetSystemDirectory()
	if sys32 == "" {
		sys32 = `C:\Windows\System32`
	}
	cmd := &exec.Cmd{Dir: dir, Env: sortEnv(env)}
	attr := &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
		HideWindow:    true,
	}
	if id != nil {
		attr.Token = syscall.Token(id.Token)
	}
	cmd.SysProcAttr = attr

	if len(spec.Argv) > 0 {
		argv := append(append([]string{}, spec.Argv...), spec.Args...)
		bin, err := winLookPath(argv[0], envValue(env, "PATH"), envValue(env, "PATHEXT"), fileExists)
		if err != nil {
			return nil, nil, err
		}
		cmd.Path, cmd.Args = bin, argv
		ok = true
		return cmd, id, nil
	}

	// A script: its files go in a folder of their own that the job's user can
	// read, not in the agent's state folder, which is closed to everybody else.
	files, err := winScriptFiles(spec)
	if err != nil {
		return nil, nil, err
	}
	// A job of the machine's user can't use the agent's state folder, which is
	// closed to everybody else; its files go to the system's temporary folder,
	// as on Linux, and the folder is closed to all but the user and the
	// administrators.
	base := filepath.Join(filepath.Dir(filepath.Dir(r.dir)), "scripts")
	if id != nil {
		base = filepath.Join(os.Getenv("SystemRoot"), "Temp")
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, nil, err
	}
	sd, err := os.MkdirTemp(base, "wei-job-")
	if err != nil {
		return nil, nil, err
	}
	r.st.ScriptDir = sd
	if id != nil {
		if err := restrictTo(sd, spec.User); err != nil {
			return nil, nil, fmt.Errorf("let %s read the script: %w", spec.User, err)
		}
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(sd, name), b, 0o600); err != nil {
			return nil, nil, err
		}
	}
	line, err := winScriptCmdLine(spec, sys32, sd)
	if err != nil {
		return nil, nil, err
	}
	exe := sys32 + `\WindowsPowerShell\v1.0\powershell.exe`
	if winInterpreter(spec) == api.InterpreterCmd {
		exe = sys32 + `\cmd.exe`
	}
	cmd.Path = exe
	attr.CmdLine = line
	ok = true
	return cmd, id, nil
}

// restrictTo makes a folder readable by the user, SYSTEM and the
// administrators only, through access control entries by SID (the group names
// differ between languages).
func restrictTo(dir, user string) error {
	sid, err := lookupUserSID(user)
	if err != nil {
		return err
	}
	out, err := exec.Command(`C:\Windows\System32\icacls.exe`, dir, "/inheritance:r",
		"/grant", "*S-1-5-18:(OI)(CI)F", "/grant", "*S-1-5-32-544:(OI)(CI)F",
		"/grant", "*"+sid.String()+":(OI)(CI)RX").CombinedOutput()
	if err != nil {
		return fmt.Errorf("icacls: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
