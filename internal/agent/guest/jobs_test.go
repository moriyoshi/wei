//go:build !windows

package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func waitFinal(t *testing.T, s *Server, id string, d time.Duration) *api.Job {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		j, err := s.jobs.get(id)
		if err != nil {
			t.Fatal(err)
		}
		if j.State.Final() {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s still %s after %s", id, j.State, d)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func collect(t *testing.T, s *Server, id string, from uint64) []api.JobEvent {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := s.jobs.events(context.Background(), id, from, true, rec); err != nil {
		t.Fatal(err)
	}
	var evs []api.JobEvent
	for _, l := range bytes.Split(bytes.TrimSpace(rec.Body.Bytes()), []byte("\n")) {
		var e api.JobEvent
		if err := json.Unmarshal(l, &e); err != nil {
			t.Fatalf("bad line %q: %v", l, err)
		}
		evs = append(evs, e)
	}
	return evs
}

func output(evs []api.JobEvent) (stdout, stderr string) {
	for _, e := range evs {
		switch e.Stream {
		case api.StreamStdout:
			stdout += string(e.Data)
		case api.StreamStderr:
			stderr += string(e.Data)
		}
	}
	return
}

func TestJobScriptArgsEnvAndOrder(t *testing.T) {
	s := newTestServer(t)
	spec := api.JobSpec{
		Script: "#!/bin/bash\necho out1\necho err1 >&2\necho \"arg=$1 env=$FOO home=$HOME\"\nexit 3\n",
		Args:   []string{"A"},
		Env:    map[string]string{"FOO": "bar"},
	}
	j, created, err := s.jobs.start("j1", &spec)
	if err != nil || !created {
		t.Fatal(err, created)
	}
	fin := waitFinal(t, s, "j1", 10*time.Second)
	if fin.State != api.JobFailed || fin.ExitCode == nil || *fin.ExitCode != 3 {
		t.Fatalf("%+v", fin)
	}
	_ = j
	evs := collect(t, s, "j1", 0)
	out, errOut := output(evs)
	if !strings.Contains(out, "out1\n") || !strings.Contains(out, "arg=A env=bar") || errOut != "err1\n" {
		t.Fatalf("out=%q err=%q", out, errOut)
	}
	last := evs[len(evs)-1]
	if last.Stream != api.StreamEnd || last.Job == nil || last.Job.State != api.JobFailed {
		t.Fatalf("no end event: %+v", last)
	}
	for i := 1; i < len(evs); i++ {
		if evs[i].ID != evs[i-1].ID+1 {
			t.Fatalf("event IDs not consecutive: %d then %d", evs[i-1].ID, evs[i].ID)
		}
	}
	// replay from the middle
	again := collect(t, s, "j1", evs[0].ID)
	if len(again) != len(evs)-1 || again[0].ID != evs[1].ID {
		t.Fatalf("resume from %d gave %d events", evs[0].ID, len(again))
	}
	// the spec (with env and script) must not stay on disk
	if _, err := os.Stat(filepath.Join(s.jobs.jobDir("j1"), fileSpec)); err == nil {
		t.Fatal("spec.json left behind")
	}
}

func TestJobIdempotentStart(t *testing.T) {
	s := newTestServer(t)
	spec := api.JobSpec{Argv: []string{"sh", "-c", "sleep 0.3; echo hi"}}
	if _, created, err := s.jobs.start("same", &spec); err != nil || !created {
		t.Fatal(err)
	}
	if _, created, err := s.jobs.start("same", &spec); err != nil || created {
		t.Fatalf("second start created=%v err=%v", created, err)
	}
	other := api.JobSpec{Argv: []string{"true"}}
	if _, _, err := s.jobs.start("same", &other); err != errConflict {
		t.Fatalf("different spec: %v", err)
	}
	waitFinal(t, s, "same", 10*time.Second)
	out, _ := output(collect(t, s, "same", 0))
	if out != "hi\n" {
		t.Fatalf("ran more than once? %q", out)
	}
}

func TestJobCancelKillsProcessTree(t *testing.T) {
	s := newTestServer(t)
	// The grandchild ignores SIGTERM, so only SIGKILL after the grace ends it.
	spec := api.JobSpec{Script: "sh -c 'trap \"\" TERM; echo pid=$$; sleep 300' &\nsleep 300 &\nwait\n"}
	if _, _, err := s.jobs.start("tree", &spec); err != nil {
		t.Fatal(err)
	}
	var pid int
	deadline := time.Now().Add(5 * time.Second)
	for pid == 0 && time.Now().Before(deadline) {
		out, _ := output(collect2(t, s, "tree", 0))
		if i := strings.Index(out, "pid="); i >= 0 {
			pid, _ = strconv.Atoi(strings.TrimSpace(strings.SplitN(out[i+4:], "\n", 2)[0]))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("grandchild never reported")
	}
	start := time.Now()
	j, err := s.jobs.cancel(context.Background(), "tree", time.Second, 15*time.Second)
	if err != nil || j.State != api.JobCanceled {
		t.Fatalf("%v %+v", err, j)
	}
	if d := time.Since(start); d < 900*time.Millisecond || d > 8*time.Second {
		t.Fatalf("cancel took %s; want about the 1s grace", d)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		if st, err := readProcStat(pid); err == nil && st.State != 'Z' {
			t.Fatalf("grandchild %d survived cancel", pid)
		}
	}
}

// collect2 reads what is recorded so far without waiting for the end.
func collect2(t *testing.T, s *Server, id string, from uint64) []api.JobEvent {
	t.Helper()
	rec := httptest.NewRecorder()
	_ = s.jobs.events(context.Background(), id, from, false, rec)
	var evs []api.JobEvent
	for _, l := range bytes.Split(bytes.TrimSpace(rec.Body.Bytes()), []byte("\n")) {
		var e api.JobEvent
		if json.Unmarshal(l, &e) == nil {
			evs = append(evs, e)
		}
	}
	return evs
}

func TestJobBackgroundHolderDoesNotHang(t *testing.T) {
	s := newTestServer(t)
	spec := api.JobSpec{Script: "sleep 4 &\necho started\n"}
	start := time.Now()
	if _, _, err := s.jobs.start("bg", &spec); err != nil {
		t.Fatal(err)
	}
	j := waitFinal(t, s, "bg", 15*time.Second)
	if j.State != api.JobSucceeded {
		t.Fatalf("%+v", j)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s", d)
	}
}

func TestJobOutputCapMarksTruncation(t *testing.T) {
	s := newTestServer(t)
	spec := api.JobSpec{Argv: []string{"sh", "-c", "head -c 200000 /dev/zero | tr '\\0' x; echo done >&2"}, MaxOutputBytes: 5000}
	if _, _, err := s.jobs.start("cap", &spec); err != nil {
		t.Fatal(err)
	}
	j := waitFinal(t, s, "cap", 10*time.Second)
	if j.State != api.JobSucceeded || !j.Truncated || j.OutputBytes > 5000 {
		t.Fatalf("%+v", j)
	}
	var sawMarker bool
	for _, e := range collect(t, s, "cap", 0) {
		if e.Stream == api.StreamTruncated {
			sawMarker = true
		}
	}
	if !sawMarker {
		t.Fatal("no truncation marker")
	}
}

func TestJobLostWhenRunnerDies(t *testing.T) {
	s := newTestServer(t)
	if _, _, err := s.jobs.start("lost", &api.JobSpec{Argv: []string{"sleep", "60"}}); err != nil {
		t.Fatal(err)
	}
	var st *jobStatus
	for i := 0; i < 200; i++ {
		var err error
		if st, err = s.jobs.status("lost"); err == nil && st.RunnerPID > 0 && st.ChildPID > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if st == nil || st.RunnerPID <= 0 || st.ChildPID <= 0 {
		t.Fatalf("job never started: %+v", st)
	}
	// Positive PIDs only: kill(0, ...) would take the test's own group down.
	syscall.Kill(st.ChildPID, syscall.SIGKILL)
	syscall.Kill(st.RunnerPID, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	for {
		j, _ := s.jobs.get("lost")
		if j.State == api.JobLost {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("state %s", j.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
	evs := collect(t, s, "lost", 0)
	if evs[len(evs)-1].Job.State != api.JobLost {
		t.Fatal("end event is not lost")
	}
}

func TestJobSurvivesServerRestart(t *testing.T) {
	dir := t.TempDir()
	mk := func() *Server {
		s, err := NewServer(Options{StateDir: dir, SocketPath: t.TempDir() + "/r/a.sock", SelfCmd: selfCmd})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s1 := mk()
	if _, _, err := s1.jobs.start("long", &api.JobSpec{Script: "echo before; sleep 1; echo after"}); err != nil {
		t.Fatal(err)
	}
	s1 = nil // the "old agent" is gone; only the runner remains
	s2 := mk()
	j := waitFinal(t, s2, "long", 10*time.Second)
	out, _ := output(collect(t, s2, "long", 0))
	if j.State != api.JobSucceeded || out != "before\nafter\n" {
		t.Fatalf("%+v %q", j, out)
	}
}

func TestJobValidation(t *testing.T) {
	s := newTestServer(t)
	for _, c := range []struct {
		id   string
		spec api.JobSpec
	}{
		{"../x", api.JobSpec{Argv: []string{"true"}}},
		{"ok", api.JobSpec{}},
		{"ok", api.JobSpec{Argv: []string{"true"}, Script: "x"}},
		{"ok", api.JobSpec{Argv: []string{"true"}, User: "no-such-user-xyz"}},
		{"ok", api.JobSpec{Argv: []string{"true"}, Dir: "relative"}},
	} {
		if _, _, err := s.jobs.start(c.id, &c.spec); err == nil {
			t.Errorf("accepted %q %+v", c.id, c.spec)
		}
	}
}

func TestJobStartFailureIsReported(t *testing.T) {
	s := newTestServer(t)
	if _, _, err := s.jobs.start("nobin", &api.JobSpec{Argv: []string{"/no/such/binary"}}); err != nil {
		t.Fatal(err)
	}
	j := waitFinal(t, s, "nobin", 5*time.Second)
	if j.State != api.JobFailed || j.Error == "" {
		t.Fatalf("%+v", j)
	}
}

// A working directory that is missing or is a file is reported by its name:
// the system's own message ("fork/exec /usr/bin/ansible-playbook: not a
// directory") names the program and sends people to the wrong place.
func TestJobWorkingDirectoryErrorsNameTheDirectory(t *testing.T) {
	s := newTestServer(t)
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for id, c := range map[string]struct{ dir, want string }{
		"dirfile":    {file, file + " is a file, not a directory"},
		"dirmissing": {file + "-none", file + "-none does not exist"},
	} {
		if _, _, err := s.jobs.start(id, &api.JobSpec{Argv: []string{"true"}, Dir: c.dir}); err != nil {
			t.Fatal(err)
		}
		j := waitFinal(t, s, id, 5*time.Second)
		if j.State != api.JobFailed || !strings.Contains(j.Error, c.want) || strings.Contains(j.Error, "fork/exec") {
			t.Errorf("%s: %+v", id, j)
		}
	}
}

func TestPrune(t *testing.T) {
	s := newTestServer(t)
	s.jobs.retain = time.Millisecond
	if _, _, err := s.jobs.start("old", &api.JobSpec{Argv: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	waitFinal(t, s, "old", 5*time.Second)
	time.Sleep(10 * time.Millisecond)
	s.jobs.prune()
	if _, err := s.jobs.get("old"); err == nil {
		t.Fatal("not pruned")
	}
	if _, _, err := s.jobs.start("running", &api.JobSpec{Argv: []string{"sleep", "5"}}); err != nil {
		t.Fatal(err)
	}
	s.jobs.prune()
	if j, err := s.jobs.get("running"); err != nil || j.State.Final() {
		t.Fatal("running job pruned")
	}
	s.jobs.cancel(context.Background(), "running", 100*time.Millisecond, 5*time.Second)
}

func TestHTTPHandlers(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", api.PathInfo, nil))
	var info api.Info
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &info) != nil || info.APIVersion != api.APIVersion || len(info.ExeSHA256) != 64 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/jobs/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatal(rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/ready?timeout=0s&mount=/proc&mount=/definitely/not", nil))
	var r api.Ready
	json.Unmarshal(rec.Body.Bytes(), &r)
	if len(r.Mounts) != 2 || !r.Mounts[0].Mounted || r.Mounts[1].Mounted || r.Ready {
		t.Fatalf("%+v", r)
	}
}

func pidGone(pid int) bool {
	st, err := readProcStat(pid)
	return err != nil || st.State == 'Z'
}

func waitFile(t *testing.T, p string) int {
	t.Helper()
	for i := 0; i < 200; i++ {
		if b, err := os.ReadFile(p); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				return n
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", p)
	return 0
}

func runnerOf(t *testing.T, s *Server, id string) *jobStatus {
	t.Helper()
	for i := 0; i < 200; i++ {
		if st, err := s.jobs.status(id); err == nil && st.RunnerPID > 0 && st.ChildPID > 0 {
			return st
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("job never started")
	return nil
}

// The main process exits late in the grace period; a child that ignores
// SIGTERM and has closed its output must still be killed at the original
// deadline, before the job is reported as canceled.
func TestCancelDeadlineCoversChildrenOfAnExitedMain(t *testing.T) {
	s := newTestServer(t)
	pidfile := filepath.Join(t.TempDir(), "pid")
	script := `sh -c 'trap "" TERM; echo $$ > "$1.tmp"; mv "$1.tmp" "$1"; exec sleep 300' sh ` + pidfile + ` >/dev/null 2>&1 </dev/null &
trap 'sleep 6; exit 0' TERM
echo ready
while :; do sleep 1; done
`
	if _, _, err := s.jobs.start("late", &api.JobSpec{Script: script}); err != nil {
		t.Fatal(err)
	}
	pid := waitFile(t, pidfile)
	start := time.Now()
	j, err := s.jobs.cancel(context.Background(), "late", 8*time.Second, 30*time.Second)
	if err != nil || j.State != api.JobCanceled {
		t.Fatalf("%v %+v", err, j)
	}
	if !pidGone(pid) {
		t.Fatalf("child %d is still running although the job is reported canceled (after %s)", pid, time.Since(start))
	}
	if d := time.Since(start); d < 7*time.Second || d > 16*time.Second { // the limit is the deadline plus what a loaded machine adds
		t.Fatalf("finished after %s; the child should die at the 8s deadline", d)
	}
}

func TestSystemTerminationIsLostNotCanceled(t *testing.T) {
	term := func(t *testing.T, id, script string) (*api.Job, time.Duration, *jobStatus) {
		s := newTestServer(t)
		if _, _, err := s.jobs.start(id, &api.JobSpec{Script: script}); err != nil {
			t.Fatal(err)
		}
		st := runnerOf(t, s, id)
		time.Sleep(300 * time.Millisecond) // let the script install its traps
		start := time.Now()
		syscall.Kill(st.RunnerPID, syscall.SIGTERM) // what init does at shutdown
		j := waitFinal(t, s, id, 15*time.Second)
		return j, time.Since(start), st
	}
	t.Run("plain", func(t *testing.T) {
		j, d, st := term(t, "t1", "sleep 300")
		if j.State != api.JobLost || !strings.Contains(j.Error, "terminated by the system") || d > 4*time.Second {
			t.Fatalf("%+v after %s", j, d)
		}
		if !pidGone(st.ChildPID) {
			t.Fatal("job process survived")
		}
	})
	t.Run("ignores SIGTERM", func(t *testing.T) {
		j, d, st := term(t, "t2", "trap '' TERM\nsleep 300 &\nwait")
		if j.State != api.JobLost || d < time.Second || d > 5*time.Second {
			t.Fatalf("%+v after %s", j, d)
		}
		if !pidGone(st.ChildPID) {
			t.Fatal("job process survived")
		}
	})
	t.Run("exits cleanly on its own", func(t *testing.T) {
		j, _, _ := term(t, "t3", "trap 'exit 0' TERM\nwhile :; do sleep 0.2; done")
		if j.State != api.JobSucceeded {
			t.Fatalf("%+v", j)
		}
	})
	t.Run("a cancel request still wins", func(t *testing.T) {
		s := newTestServer(t)
		if _, _, err := s.jobs.start("t4", &api.JobSpec{Argv: []string{"sleep", "300"}}); err != nil {
			t.Fatal(err)
		}
		st := runnerOf(t, s, "t4")
		os.WriteFile(filepath.Join(s.jobs.jobDir("t4"), fileCancel), []byte("1"), 0o600)
		syscall.Kill(st.RunnerPID, syscall.SIGTERM)
		if j := waitFinal(t, s, "t4", 10*time.Second); j.State != api.JobCanceled {
			t.Fatalf("%+v", j)
		}
	})
}
