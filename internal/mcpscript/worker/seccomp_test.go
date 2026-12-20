package worker

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const probeMode = "WEI_PROBE"

func TestMain(m *testing.M) {
	switch os.Getenv(probeMode) {
	case "filtered", "control":
		var a ProbeArgs
		_ = json.Unmarshal([]byte(os.Getenv(probeMode+"_ARGS")), &a)
		a.Filtered = os.Getenv(probeMode) == "filtered"
		os.Exit(Probe(a, os.Stdout))
	case "fds":
		os.Exit(ProbeFDs(os.Stdout))
	case "hop":
		os.Exit(hopProbe())
	case "busy":
		os.Exit(busyProbe())
	}
	os.Exit(m.Run())
}

func runProbe(t *testing.T, mode string, a ProbeArgs, extra ...*os.File) map[string]string {
	t.Helper()
	b, _ := json.Marshal(a)
	cmd := exec.Command(os.Args[0], "-test.run=NONE")
	cmd.Env = []string{probeMode + "=" + mode, probeMode + "_ARGS=" + string(b)}
	cmd.ExtraFiles = extra
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s probe: %v\n%s", mode, err, out)
	}
	res := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			res[k] = v
		}
	}
	return res
}

// Each thing a compromised worker would try fails in the confined probe, and
// is let through (or fails otherwise) in the control run, so that the failure
// is the filter's and not the test's circumstances.
func TestTheConfinedWorkerCanDoNoneOfWhatAnEscapeWouldWant(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	run := func(mode string) map[string]string {
		dir := t.TempDir()
		secret := filepath.Join(dir, "secret")
		victim := filepath.Join(dir, "victim")
		os.WriteFile(secret, []byte("x"), 0o644)
		os.WriteFile(victim, []byte("x"), 0o644)
		return runProbe(t, mode, ProbeArgs{Reads: []string{secret, "/etc/passwd", "/proc/self/mem"}, Dir: dir, Victim: victim, Pid: os.Getpid()})
	}
	conf, ctl := run("filtered"), run("control")
	t.Logf("confined as: %s", conf["confined"])
	if conf["works"] != "ok" || ctl["works"] != "ok" {
		t.Fatalf("the probe did not run to the end: %v %v", conf, ctl)
	}
	for _, k := range []string{"open_read_0", "open_read_1", "open_read_2", "create", "mkdir", "symlink", "truncate", "chmod", "rename", "unlink", "io_uring_setup", "socket", "execve",
		"ptrace", "clone3", "x32", "fork", "kill_daemon", "tkill_daemon", "tgkill_daemon", "sigqueue_daemon", "pidfd_open_daemon", "prlimit_daemon"} {
		want := "EPERM"
		if k == "clone3" {
			want = "ENOSYS" // so that a C library falls back to clone, which is checked
		}
		if conf[k] != want {
			t.Errorf("%s: the confined worker got %q, want %s", k, conf[k], want)
		}
		switch ctl[k] {
		case "EPERM", "n/a", "":
			// The control run is refused too: here, by the system. The
			// attempt can not be shown to work without the filter.
			if ctl[k] != "n/a" {
				t.Logf("%s: not shown to succeed without the filter (%q)", k, ctl[k])
			}
		}
	}
	// Where the attempt is certain to work as an ordinary user, it did.
	for _, k := range []string{"open_read_0", "open_read_1", "create", "mkdir", "symlink", "truncate", "chmod", "rename", "unlink", "socket", "fork", "kill_daemon", "tgkill_daemon", "prlimit_daemon", "pidfd_open_daemon"} {
		if ctl[k] != "ok" {
			t.Errorf("%s: without the filter the attempt gave %q, so the test proves nothing about it", k, ctl[k])
		}
	}
	for _, k := range []string{"execve", "ptrace", "io_uring_setup", "x32", "clone3"} {
		if ctl[k] == "EPERM" {
			t.Logf("%s: the control run is refused by the system too", k)
		}
	}
}

// Descriptors that the daemon had open do not come along: the worker closes
// all but 0, 1, 2 and the lifeline at 3.
func TestOnlyTheStandardDescriptorsAndTheLifelineSurvive(t *testing.T) {
	t.Run("a few", func(t *testing.T) { onlyStandardDescriptors(t, 3) })
	// One read of /proc/self/fd holds a few hundred entries: with thousands
	// open, a worker that read once left the rest open.
	t.Run("thousands", func(t *testing.T) { onlyStandardDescriptors(t, 2000) })
}

func onlyStandardDescriptors(t *testing.T, n int) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	var files []*os.File
	for i := 0; i < n; i++ { // fd 3 (the lifeline), and the rest are leaks
		f, err := os.Open(os.Args[0])
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		files = append(files, f)
	}
	out, err := func() (string, error) {
		cmd := exec.Command(os.Args[0], "-test.run=NONE")
		cmd.Env = []string{probeMode + "=fds"}
		cmd.ExtraFiles = files
		b, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(b)), err
	}()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if out != "0 1 2 3" {
		t.Fatalf("descriptors left in the worker: %q", out)
	}
	_ = unix.Getpid
}

// hopProbe is what a goroutine that moves to another thread between two of
// confine's steps meets: no_new_privs is set on the thread that ran the first
// and the filter is put on by another.
func hopProbe() int {
	first := make(chan struct{})
	go func() {
		runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
		_ = dropCapabilities()
		close(first)
		select {}
	}()
	<-first
	res := make(chan error)
	go func() {
		runtime.LockOSThread()
		res <- installFilter()
	}()
	err := <-res
	if err == nil {
		fmt.Println("filter=ok")
	} else {
		fmt.Println("filter=" + err.Error())
	}
	return 0
}

// busyProbe confines the process while the runtime is busy and has threads
// to move the goroutine to, and checks that it stays on one thread.
func busyProbe() int {
	runtime.GOMAXPROCS(8)
	stop := make(chan struct{})
	for i := 0; i < 16; i++ {
		go func() {
			for {
				select {
				case <-stop:
					return
				default:
					runtime.Gosched()
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		runtime.Gosched()
	}
	if _, err := confine(); err != nil {
		fmt.Println("confine failed:", err)
		return 1
	}
	tid := unix.Gettid()
	for i := 0; i < 5000; i++ {
		runtime.Gosched()
		if got := unix.Gettid(); got != tid {
			fmt.Println("the goroutine moved to another thread after confine")
			return 1
		}
	}
	close(stop)
	fmt.Println("busy=ok")
	return 0
}

// The reason confine pins its thread: no_new_privs belongs to a thread, so a
// filter put on by another one is refused with "permission denied". Without
// the pin the worker failed this way at random on a busy machine.
func TestTheFilterNeedsNoNewPrivsOnItsOwnThread(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	b, _ := json.Marshal(ProbeArgs{})
	cmd := exec.Command(os.Args[0], "-test.run=NONE")
	cmd.Env = []string{probeMode + "=hop", probeMode + "_ARGS=" + string(b)}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(string(out), "filter=system call filter: permission denied") {
		t.Fatalf("the filter put on by another thread was not refused as the kernel is said to: %s", out)
	}
}

// Confining many processes at once, as busy as can be, never fails and never
// leaves the goroutine on a thread that has not been confined.
func TestConfiningUnderLoadNeverFails(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	const n = 48
	errs := make(chan string, n)
	for i := 0; i < n; i++ {
		go func() {
			cmd := exec.Command(os.Args[0], "-test.run=NONE")
			cmd.Env = []string{probeMode + "=busy"}
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "busy=ok") {
				errs <- fmt.Sprintf("%v: %s", err, out)
				return
			}
			errs <- ""
		}()
	}
	failed := 0
	for i := 0; i < n; i++ {
		if e := <-errs; e != "" {
			failed++
			if failed == 1 {
				t.Errorf("a confined worker failed: %s", e)
			}
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d failed", failed, n)
	}
}
