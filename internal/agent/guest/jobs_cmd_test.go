//go:build linux

package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/jobs"
)

// A jobs plugin of the real code, served on the loopback, and one socket in front of it for each machine: the daemon's part (it sets who calls) is the
// reverse proxy that adds the headers.
type jobsRig struct {
	t    *testing.T
	tcp  string
	dir  string
	stop context.CancelFunc
}

func startJobs(t *testing.T, env plugin.ServeEnv) *jobsRig {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	env.DataDir = t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- jobs.Serve(ctx, ln, env) }()
	t.Cleanup(func() { cancel(); <-done })
	return &jobsRig{t: t, tcp: ln.Addr().String(), dir: t.TempDir(), stop: cancel}
}

// socketFor is the socket of a machine: what its agent finds in /run/wei-agent-jobs.
func (r *jobsRig) socketFor(machine string) string {
	r.t.Helper()
	target, _ := url.Parse("http://" + r.tcp)
	proxy := httputil.NewSingleHostReverseProxy(target)
	orig := proxy.Director
	proxy.Director = func(req *http.Request) {
		orig(req)
		for k := range req.Header {
			if strings.HasPrefix(k, "Wei-") {
				req.Header.Del(k) // a machine can't say who it is
			}
		}
		req.Header.Set("Wei-Caller", api.PluginCallerMachine)
		req.Header.Set("Wei-Machine", machine)
	}
	sock := filepath.Join(r.dir, machine+".sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		r.t.Fatal(err)
	}
	srv := &http.Server{Handler: proxy}
	go srv.Serve(ln)
	r.t.Cleanup(func() { srv.Close() })
	return sock
}

func (r *jobsRig) person(method, path string, body any) (int, []byte) {
	r.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://"+r.tcp+path, rd)
	req.Header.Set("Wei-Caller", api.PluginCallerPerson)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (r *jobsRig) list() api.JobsStatus {
	r.t.Helper()
	_, b := r.person("GET", "/v1/jobs", nil)
	var st api.JobsStatus
	if err := json.Unmarshal(b, &st); err != nil {
		r.t.Fatal(err, string(b))
	}
	return st
}

// hold takes a slot for a machine through its socket the way a long-running job would, and returns the job's id.
func (r *jobsRig) hold(sock string, req api.JobAcquireRequest) string {
	r.t.Helper()
	tk, ref, err := (JobOptions{Socket: sock}).ticket(context.Background(), "/v1/acquire", req)
	if err != nil || ref != nil || tk.ID == "" {
		r.t.Fatalf("%v %v", err, ref)
	}
	return tk.ID
}

func (r *jobsRig) waitForJobs(n int) {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(r.list().Jobs) == n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("the queue holds %d jobs, not %d: %+v", len(r.list().Jobs), n, r.list().Jobs)
}

func run(t *testing.T, o JobOptions, args ...string) (int, string, string) {
	t.Helper()
	var so, se bytes.Buffer
	if o.CmdOut == nil {
		o.CmdOut = &so
	}
	if o.CmdErr == nil {
		o.CmdErr = &se
	}
	var stdout, stderr bytes.Buffer
	o.Euid = 1
	code := JobMain(append([]string{"run"}, args...), &stdout, &stderr, o)
	return code, so.String() + stdout.String(), stderr.String()
}

func TestTheCommandsExitCodeIsPassedOnAndTheSlotIsGivenBack(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{})
	o := JobOptions{Socket: r.socketFor("web"), Poll: 20 * time.Millisecond}
	for _, c := range []struct {
		argv []string
		code int
	}{
		{[]string{"--", "sh", "-c", "exit 7"}, 7},
		{[]string{"--", "true"}, 0},
		{[]string{"--", "sh", "-c", "kill -9 $$"}, 137},
		{[]string{"--", "/no/such/program"}, 127},
	} {
		code, _, errs := run(t, o, c.argv...)
		if code != c.code {
			t.Errorf("%v: exit %d, want %d: %s", c.argv, code, c.code, errs)
		}
		if n := len(r.list().Jobs); n != 0 {
			t.Errorf("%v: the queue holds %d jobs after the command ended", c.argv, n)
		}
	}
	code, out, errs := run(t, o, "--name", "hello", "--", "sh", "-c", "echo out; echo err >&2")
	if code != 0 || out != "out\n" || !strings.Contains(errs, "err") || !strings.Contains(errs, "has a heavy slot") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}

func TestASecondJobWaitsForTheFirstAndThenRuns(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{})
	first := r.hold(r.socketFor("web"), api.JobAcquireRequest{Name: "the first"})
	o := JobOptions{Socket: r.socketFor("db"), Poll: 20 * time.Millisecond}
	type res struct {
		code      int
		out, errs string
	}
	done := make(chan res, 1)
	start := time.Now()
	go func() {
		c, so, se := run(t, o, "--name", "second", "--", "echo", "ran")
		done <- res{c, so, se}
	}()
	r.waitForJobs(2)
	st := r.list()
	if st.Jobs[1].State != api.JobQueued || st.Jobs[1].Machine != "db" || st.Jobs[1].Name != "second" {
		t.Fatalf("%+v", st.Jobs)
	}
	select {
	case <-done:
		t.Fatal("the second job ran while the first held the slot")
	case <-time.After(300 * time.Millisecond):
	}
	if code, _ := r.person("POST", "/v1/cancel", api.JobIDRequest{ID: first}); code != 200 {
		t.Fatal(code)
	}
	got := <-done
	if got.code != 0 || got.out != "ran\n" || !strings.Contains(got.errs, "queued for a heavy slot: position 1") {
		t.Fatalf("%+v", got)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Fatal("it did not wait")
	}
	r.waitForJobs(0)
}

func TestGivingUpAfterTheWaitExitsWith75AndLeavesTheQueue(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{})
	r.hold(r.socketFor("web"), api.JobAcquireRequest{})
	o := JobOptions{Socket: r.socketFor("db"), Poll: 20 * time.Millisecond}
	code, out, errs := run(t, o, "--wait", "200ms", "--", "echo", "must not run")
	if code != api.JobExitWaitExceeded || out != "" || !strings.Contains(errs, "gave up waiting") || !strings.Contains(errs, "nothing was run") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	if n := len(r.list().Jobs); n != 1 {
		t.Fatalf("the abandoned job is still queued: %d jobs", n)
	}
	// --wait 0 does not wait at all.
	start := time.Now()
	if code, _, _ := run(t, o, "--wait", "0", "--", "true"); code != 75 || time.Since(start) > time.Second {
		t.Fatalf("%d after %v", code, time.Since(start))
	}
}

func TestASignalStopsTheCommandAndGivesTheSlotBack(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{})
	sigs := make(chan os.Signal, 1)
	o := JobOptions{Socket: r.socketFor("web"), Poll: 20 * time.Millisecond, Signals: sigs}
	done := make(chan int, 1)
	var errs string
	go func() {
		var c int
		c, _, errs = run(t, o, "--", "sleep", "30")
		done <- c
	}()
	r.waitForJobs(1)
	time.Sleep(200 * time.Millisecond) // the command is started
	sigs <- syscall.SIGTERM
	select {
	case code := <-done:
		if code != 143 {
			t.Fatalf("exit %d: %s", code, errs)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the command was not stopped")
	}
	if n := len(r.list().Jobs); n != 0 {
		t.Fatalf("the slot was not given back: %d jobs", n)
	}
	// And while it waits for its turn.
	r.hold(r.socketFor("cache"), api.JobAcquireRequest{})
	sigs2 := make(chan os.Signal, 1)
	o2 := JobOptions{Socket: r.socketFor("db"), Poll: 20 * time.Millisecond, Signals: sigs2}
	go func() {
		c, _, _ := run(t, o2, "--", "echo", "never")
		done <- c
	}()
	r.waitForJobs(2)
	sigs2 <- syscall.SIGINT
	if code := <-done; code != 130 {
		t.Fatalf("exit %d", code)
	}
	r.waitForJobs(1)
}

func TestAPersonCancellingARunningJobStopsItsCommand(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{})
	o := JobOptions{Socket: r.socketFor("web"), Poll: 20 * time.Millisecond, Beat: 50 * time.Millisecond, Grace: 2 * time.Second}
	done := make(chan int, 1)
	var errs string
	go func() {
		var c int
		c, _, errs = run(t, o, "--", "sleep", "30")
		done <- c
	}()
	r.waitForJobs(1)
	id := r.list().Jobs[0].ID
	time.Sleep(100 * time.Millisecond)
	if code, _ := r.person("POST", "/v1/cancel", api.JobIDRequest{ID: id}); code != 200 {
		t.Fatal(code)
	}
	select {
	case code := <-done:
		if code != api.JobExitCancelled || !strings.Contains(errs, "cancelled by a person") {
			t.Fatalf("exit %d: %s", code, errs)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the command was not stopped after the cancel")
	}
	r.waitForJobs(0)
}

func TestAJobThatIsCancelledWhileItWaitsExitsWith76(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{})
	r.hold(r.socketFor("web"), api.JobAcquireRequest{})
	o := JobOptions{Socket: r.socketFor("db"), Poll: 20 * time.Millisecond}
	done := make(chan int, 1)
	go func() {
		c, out, _ := run(t, o, "--", "echo", "never")
		if out != "" {
			t.Errorf("it ran: %q", out)
		}
		done <- c
	}()
	r.waitForJobs(2)
	var id string
	for _, j := range r.list().Jobs {
		if j.Machine == "db" {
			id = j.ID
		}
	}
	r.person("POST", "/v1/cancel", api.JobIDRequest{ID: id})
	if code := <-done; code != 76 {
		t.Fatalf("exit %d", code)
	}
}

// A fake systemd-run: it writes the words it was given to a file, drops its own options up to `--`, and runs the rest.
func fakeSystemdRun(t *testing.T) (path, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "args")
	path = filepath.Join(dir, "systemd-run")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + log + "\nwhile [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, log
}

func TestTheCapIsAppliedInASystemdScope(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{})
	sr, log := fakeSystemdRun(t)
	o := JobOptions{Socket: r.socketFor("web"), SystemdRun: sr, NoVerify: true}
	code, out, errs := run(t, o, "--memory", "8G", "--cpus", "2", "--", "echo", "inside")
	if code != 0 || out != "inside\n" {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	b, _ := os.ReadFile(log)
	args := strings.Split(strings.TrimSpace(string(b)), "\n")
	want := []string{"--scope", "-q", "--user", "MemoryMax=8589934592", "MemorySwapMax=0", "CPUQuota=200%", "--"}
	for _, w := range want {
		found := false
		for _, a := range args {
			found = found || a == w
		}
		if !found {
			t.Errorf("systemd-run was not given %q: %v", w, args)
		}
	}
	if !strings.Contains(errs, "systemd user scope capped at 8192 MiB of memory (swap 0), 2 processor(s)") {
		t.Fatalf("the cap is not said: %q", errs)
	}
	// The queue was told what the job holds, so that the budget counts it.
	r2 := startJobs(t, plugin.ServeEnv{})
	o2 := JobOptions{Socket: r2.socketFor("web"), SystemdRun: sr, NoVerify: true}
	done := make(chan int, 1)
	go func() { c, _, _ := run(t, o2, "--memory", "512M", "--", "sleep", "0.5"); done <- c }()
	r2.waitForJobs(1)
	if j := r2.list().Jobs[0]; j.MemoryMiB != 512 || j.Slot != "heavy" {
		t.Fatalf("%+v", j)
	}
	<-done
	// No limit asked for: no scope at all.
	_ = os.Remove(log)
	if code, _, _ := run(t, o, "--", "true"); code != 0 {
		t.Fatal(code)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("a scope was made for a command with no cap")
	}
}

func TestASystemdScopeThatDoesNotHoldTheLimitIsNotTrusted(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{})
	sr, _ := fakeSystemdRun(t)
	// The fake makes no scope, so the check (the command reads its own cgroup's limit) finds none: the cap falls back, and the message says so.
	o := JobOptions{Socket: r.socketFor("web"), SystemdRun: sr, CgroupRoot: t.TempDir()}
	code, out, errs := run(t, o, "--memory", "1G", "--", "echo", "still runs")
	if code != 0 || out != "still runs\n" || !strings.Contains(errs, "systemd-run could not apply the cap") || !strings.Contains(errs, "no cap is applied") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}

func TestTheCapFallsBackToACgroupOfTheAgentsOwn(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{})
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "job-test"), 0o755); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(t.TempDir(), "cgroup")
	if err := os.WriteFile(self, []byte("0::/job-test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var made string
	o := JobOptions{Socket: r.socketFor("web"), CgroupRoot: root, SelfCgroup: self, NoAttach: true,
		CgroupSetup: func(dir string) {
			made = dir
			for _, f := range []string{"memory.max", "memory.swap.max", "cpu.max"} {
				if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
					t.Error(err)
				}
			}
		}}
	o.NoSystemd = true // (this machine may have systemd; the cgroup of the agent's own is what is tried)
	var so, se bytes.Buffer
	o.CmdOut, o.CmdErr = &so, &se
	o.Euid = 1
	var out, errs bytes.Buffer
	// the command reads the limits the agent wrote, while it runs
	code := JobMain([]string{"run", "--memory", "2G", "--cpus", "3", "--", "sh", "-c", `cd ` + root + `/job-test/wei-job-* && for f in memory.max cpu.max memory.swap.max; do echo "$f=$(cat $f)"; done`}, &out, &errs, o)
	if code != 0 || !strings.Contains(errs.String(), "a cgroup of its own") {
		t.Fatalf("%d stdout %q stderr %q", code, so.String(), errs.String())
	}
	for _, want := range []string{"memory.max=2147483648\n", "cpu.max=300000 100000\n", "memory.swap.max=0\n"} {
		if !strings.Contains(so.String(), want) {
			t.Errorf("the command does not find %q in its cgroup: %q", want, so.String())
		}
	}
	if _, err := os.Stat(made); err == nil {
		_ = os.RemoveAll(made) // (the test's folder holds the files it made; a cgroup's files go with the folder)
	}
}

func TestWithNoQueueTheCommandRunsAndSaysSoUnlessItIsRequired(t *testing.T) {
	o := JobOptions{Socket: filepath.Join(t.TempDir(), "none.sock")}
	code, out, errs := run(t, o, "--", "sh", "-c", "echo ran; exit 3")
	if code != 3 || out != "ran\n" || !strings.Contains(errs, "can't be reached") || !strings.Contains(errs, "without the queue") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	code, out, errs = run(t, o, "--require", "--", "echo", "never")
	if code != api.JobExitUnavailable || out != "" || !strings.Contains(errs, "can't be reached") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}

func TestAnUnreachableQueueStillCapsWhatWasAsked(t *testing.T) {
	sr, log := fakeSystemdRun(t)
	o := JobOptions{Socket: filepath.Join(t.TempDir(), "none.sock"), SystemdRun: sr, NoVerify: true}
	code, out, _ := run(t, o, "--memory", "256M", "--", "echo", "capped")
	b, _ := os.ReadFile(log)
	if code != 0 || out != "capped\n" || !strings.Contains(string(b), "MemoryMax=268435456") {
		t.Fatalf("%d %q %q", code, out, b)
	}
}

func TestAnOptionTheQueueRefusesIsNamedByItsFlag(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{HostMiB: 4096}) // a budget of 3072 MiB
	o := JobOptions{Socket: r.socketFor("web")}
	code, out, errs := run(t, o, "--memory", "8G", "--", "echo", "never")
	if code != 2 || out != "" || !strings.Contains(errs, "--memory:") || !strings.Contains(errs, "memory-budget-mib") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}

func TestUsageErrorsNameTheOption(t *testing.T) {
	o := JobOptions{Socket: filepath.Join(t.TempDir(), "none.sock")}
	for _, c := range []struct {
		argv []string
		want string
	}{
		{[]string{"--memory", "8G"}, "no command"},
		{[]string{"--slot", "huge", "--", "true"}, "--slot"},
		{[]string{"--memory", "8", "--", "true"}, "--memory"},
		{[]string{"--memory", "lots", "--", "true"}, "--memory"},
		{[]string{"--cpus", "-1", "--", "true"}, "--cpus"},
		{[]string{"--wait", "-5m", "--", "true"}, "--wait"},
		{[]string{"--name", strings.Repeat("x", 81), "--", "true"}, "--name"},
		{[]string{"--nope", "--", "true"}, "nope"},
	} {
		code, _, errs := run(t, o, c.argv...)
		if code != 2 || !strings.Contains(errs, c.want) {
			t.Errorf("%v: %d %q", c.argv, code, errs)
		}
	}
	var so, se bytes.Buffer
	if code := JobMain(nil, &so, &se, o); code != 2 || !strings.Contains(se.String(), "usage") {
		t.Errorf("%d %s", code, se.String())
	}
	if code := JobMain([]string{"stop"}, &so, &se, o); code != 2 {
		t.Errorf("%d", code)
	}
}

func TestParseJobSize(t *testing.T) {
	for in, want := range map[string]int64{"8G": 8192, "8g": 8192, "512M": 512, "1.5GiB": 1536, "2048K": 2, "1T": 1 << 20, "100KB": 1, "1MiB": 1} {
		if got, err := ParseJobSize(in); err != nil || got != want {
			t.Errorf("%s: %d, %v (want %d)", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "8", "G", "-1G", "0M", "1X", "1e3G", "99999999T", "1 G G"} {
		if _, err := ParseJobSize(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestJobListShowsTheQueue(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{HostMiB: 16384})
	r.hold(r.socketFor("web"), api.JobAcquireRequest{Name: "build\u202e", MemoryMiB: 2048})
	db := r.socketFor("db")
	r.hold(db, api.JobAcquireRequest{Name: "tests"})
	var so, se bytes.Buffer
	if code := JobMain([]string{"list"}, &so, &se, JobOptions{Socket: db}); code != 0 {
		t.Fatalf("%d %s", code, se.String())
	}
	out := so.String()
	for _, want := range []string{"heavy 1/1", "memory 2048/12288 MiB (budget from the host)", "running", "queued #1", "2048 MiB", "tests", "* is this machine's own job"} {
		if !strings.Contains(out, want) {
			t.Errorf("the list does not say %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, 0x202e) {
		t.Errorf("a direction character of a machine's text reached the terminal:\n%q", out)
	}
	if !strings.Contains(out, "*") {
		t.Errorf("own job not marked:\n%s", out)
	}
	so.Reset()
	if code := JobMain([]string{"list", "--json"}, &so, &se, JobOptions{Socket: db}); code != 0 {
		t.Fatal(code)
	}
	var js api.JobsStatus
	if err := json.Unmarshal(so.Bytes(), &js); err != nil || len(js.Jobs) != 2 {
		t.Fatalf("%v %s", err, so.String())
	}
	so.Reset()
	if code := JobMain([]string{"list"}, &so, &se, JobOptions{Socket: filepath.Join(t.TempDir(), "x")}); code != 1 || !strings.Contains(se.String(), "can't be reached") {
		t.Fatalf("%d %s", code, se.String())
	}
}

// A machine that was not heard for longer than the lease (a suspended one) finds the queue has forgotten the job: it says so, asks again and goes on.
func TestALostLeaseIsSaidAndAskedForAgain(t *testing.T) {
	r := startJobs(t, plugin.ServeEnv{Tick: 100 * time.Millisecond}) // a lease is 300 ms
	o := JobOptions{Socket: r.socketFor("web"), Beat: 600 * time.Millisecond}
	code, _, errs := run(t, o, "--", "sleep", "1.5")
	if code != 0 || !strings.Contains(errs, "no longer knows the job") {
		t.Fatalf("%d %q", code, errs)
	}
	r.waitForJobs(0)
}
