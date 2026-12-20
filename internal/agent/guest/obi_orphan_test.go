//go:build linux

package guest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// TestOBIRunnerProcess is not a test: it is the "agent" of the tests below, run as a process of its own (the test binary started again), so that it can be
// killed with SIGKILL as a crashed agent is. It runs the supervisor on a fake OBI and says the OBI's PID in a file.
func TestOBIRunnerProcess(t *testing.T) {
	dir := os.Getenv("WEI_OBI_RUNNER_DIR")
	if dir == "" {
		t.Skip("not the runner process")
	}
	obiTimers(t, 50*time.Millisecond, time.Second, time.Minute, 50*time.Millisecond, time.Second)
	r := &obiRun{prog: os.Getenv("WEI_OBI_RUNNER_PROG"), cfg: filepath.Join(dir, "obi.yml"), dir: dir, pidDir: dir,
		send: func(api.OBIState) {}, logf: func(string, ...any) {}}
	go func() {
		for {
			if b, err := os.ReadFile(filepath.Join(dir, obiPidFileName)); err == nil {
				f := strings.Fields(string(b))
				if len(f) > 0 {
					_ = os.WriteFile(os.Getenv("WEI_OBI_RUNNER_OUT")+".tmp", []byte(f[0]+"\n"), 0o600)
					_ = os.Rename(os.Getenv("WEI_OBI_RUNNER_OUT")+".tmp", os.Getenv("WEI_OBI_RUNNER_OUT"))
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	r.run(context.Background())
}

// startRunner starts the "agent" process, waits until its OBI runs, and returns both.
func startObiAgentProcess0(t *testing.T, dir, prog string) (agent *exec.Cmd, obiPid int) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "pid")
	cmd := exec.Command(os.Args[0], "-test.run=^TestOBIRunnerProcess$")
	cmd.Env = append(os.Environ(), "WEI_OBI_RUNNER_DIR="+dir, "WEI_OBI_RUNNER_PROG="+prog, "WEI_OBI_RUNNER_OUT="+out)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	waitUntil(t, func() bool {
		b, err := os.ReadFile(out)
		if err != nil {
			return false
		}
		obiPid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return obiPid > 1
	}, "the agent's OBI to run")
	return cmd, obiPid
}

// fakeOBIProgram is a program of its own that does nothing for a long time: a copy of sleep, in the folder, named as the agent names its program.
func fakeOBIProgram(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	src := sleepBin(t)
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, obiProgramStem+strings.Repeat("a", 64))
	if err := os.WriteFile(p, b, 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// The kernel kills OBI with the agent: the agent's process is killed with SIGKILL, which runs nothing of its own, and OBI is gone.
func TestOBIDiesWithTheAgentThatIsKilled(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "obi")
	prog := fakeOBIProgram(t, dir)
	agent, pid := startObiAgentProcess(t, dir, prog)
	if gone(pid) {
		t.Fatal("OBI is not running")
	}
	_ = agent.Process.Kill()
	_, _ = agent.Process.Wait()
	waitGone(t, "OBI that the killed agent started", pid)
}

// startObiAgentProcess is startRunner for a program that runs as `prog -config file`: the copy of sleep is given a script around it by the runner's
// environment, so the program here is a script that execs sleep.
func startObiAgentProcess(t *testing.T, dir, sleepCopy string) (*exec.Cmd, int) {
	t.Helper()
	script := filepath.Join(dir, obiProgramStem+strings.Repeat("b", 64))
	if err := os.WriteFile(script, []byte(fmt.Sprintf("#!/bin/sh\nexec %s 300\n", sleepCopy)), 0o700); err != nil {
		t.Fatal(err)
	}
	return startObiAgentProcess0(t, dir, script)
}

// When the kernel's help is not there (the process was started, recorded and left), the next agent finds it by its record and stops it, and only it.
func TestOBISweepStopsTheOrphanOfAnEarlierAgentAndNothingElse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "obi")
	prog := fakeOBIProgram(t, dir)

	start := func() *exec.Cmd {
		c := exec.Command(prog, "300") // the same executable for all of them
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL); _ = c.Wait() })
		return c
	}
	orphan, bystander := start(), start() // same program, same folder, and only one of them was started by "the agent"
	if err := obiRecord(dir, orphan.Process.Pid); err != nil {
		t.Fatal(err)
	}
	logged := ""
	if !sweepOBI(dir, func(f string, a ...any) { logged = fmt.Sprintf(f, a...) }) {
		t.Fatal("nothing was stopped")
	}
	if !strings.Contains(logged, strconv.Itoa(orphan.Process.Pid)) {
		t.Errorf("the log says %q", logged)
	}
	waitUntil(t, func() bool { return gone(orphan.Process.Pid) }, "the orphan to be stopped")
	if gone(bystander.Process.Pid) {
		t.Fatal("a process of the same program that the agent did not start was stopped")
	}
	if _, err := os.Stat(filepath.Join(dir, obiPidFileName)); !os.IsNotExist(err) {
		t.Error("the record stays")
	}
	// a second sweep finds nothing
	if sweepOBI(dir, func(string, ...any) {}) {
		t.Error("it stopped something with no record")
	}
}

// A record whose PID is now another process (the PID was reused, as the start time says), or whose executable is another one, or that is not a record at
// all, stops nothing and is removed.
func TestOBISweepLeavesAProcessThatOnlyHasTheRecordedPID(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "obi")
	prog := fakeOBIProgram(t, dir)
	c := exec.Command(prog, "300")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	pid := c.Process.Pid
	st, err := readObiProcStat(pid)
	if err != nil {
		t.Fatal(err)
	}
	exe := procExe(pid)
	for name, rec := range map[string]string{
		"another start time": fmt.Sprintf("%d %d %s\n", pid, st.start+1, exe),
		"another executable": fmt.Sprintf("%d %d %s\n", pid, st.start, "/bin/true"),
		"this very process":  fmt.Sprintf("%d %d %s\n", os.Getpid(), 1, procExe(os.Getpid())),
		"no executable":      fmt.Sprintf("%d %d\n", pid, st.start),
		"not numbers":        "x y z\n",
		"pid 1":              fmt.Sprintf("1 %d /sbin/init\n", st.start),
		"empty":              "",
		"a negative process": fmt.Sprintf("-%d %d %s\n", pid, st.start, exe),
	} {
		if err := os.WriteFile(filepath.Join(dir, obiPidFileName), []byte(rec), 0o600); err != nil {
			t.Fatal(err)
		}
		if sweepOBI(dir, func(string, ...any) {}) {
			t.Errorf("%s: a process was stopped", name)
		}
		if gone(pid) {
			t.Fatalf("%s: the process is gone", name)
		}
		if _, err := os.Stat(filepath.Join(dir, obiPidFileName)); !os.IsNotExist(err) {
			t.Errorf("%s: the record stays", name)
		}
	}
	// no record, no stop
	if sweepOBI(dir, func(string, ...any) {}) || gone(pid) {
		t.Error("no record")
	}
}

// The agent that starts (RunMux) and the stream that starts a new OBI both sweep first: an orphan is gone before a new OBI runs.
func TestOBIAnAgentThatStartsStopsTheOrphanOfTheOneBefore(t *testing.T) {
	obiTimers(t, 50*time.Millisecond, time.Second, time.Minute, 50*time.Millisecond, time.Second)
	h := newOBIHarnessIn(t, obiGoodProbe, func(root string) string { return filepath.Join(root, "state", "obi") })
	_ = h
	// the harness's agent has started with an empty folder; an orphan appears, and the next stream's start sweeps it
	prog := fakeOBIProgram(t, h.dir)
	c := exec.Command(prog, "300")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL); _ = c.Wait() })
	if err := obiRecord(h.dir, c.Process.Pid); err != nil {
		t.Fatal(err)
	}
	body, sum := h.program(h.recordBody("exec " + sleepBin(t) + " 300"))
	st := h.open(goodOpen(body, sum))
	obiReply(t, st)
	st.Write(body)
	obiReply(t, st)
	obiState(t, st)
	waitUntil(t, func() bool { return gone(c.Process.Pid) }, "the orphan to be stopped before the new OBI runs")
	pids := h.pids()
	if len(pids) != 1 || gone(pids[0]) {
		t.Fatalf("the new OBI does not run: %v", pids)
	}
}
