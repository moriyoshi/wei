package obihost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/obi"
	"github.com/moriyoshi/wei/internal/obiintake"
	"github.com/moriyoshi/wei/internal/otlprouter"
)

// The fake OBI: the test binary itself, run with WEI_FAKE_OBI set. It records what it was started with (arguments, environment, the user and the capabilities
// it holds) into the file named by WEI_FAKE_OUT, posts one OTLP request to the endpoint and token it was given the way OBI would, and then does what
// WEI_FAKE_MODE says: stays (default), or exits at once with a line on stderr (exit).
func TestMain(m *testing.M) {
	if os.Getenv("WEI_FAKE_OBI") == "1" {
		fakeOBI()
		return
	}
	os.Exit(m.Run())
}

type fakeRecord struct {
	Pid  int      `json:"pid"`
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Caps string   `json:"caps"`
}

func fakeOBI() {
	status, _ := os.ReadFile("/proc/self/status")
	caps := ""
	for _, l := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(l, "CapEff:") {
			caps = strings.TrimSpace(strings.TrimPrefix(l, "CapEff:"))
		}
	}
	rec := fakeRecord{Pid: os.Getpid(), Args: os.Args, Env: os.Environ(), Caps: caps}
	b, _ := json.Marshal(rec)
	_ = os.WriteFile(os.Getenv("WEI_FAKE_OUT")+".tmp", b, 0o600)
	_ = os.Rename(os.Getenv("WEI_FAKE_OUT")+".tmp", os.Getenv("WEI_FAKE_OUT"))
	if ep := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); ep != "" {
		req, _ := http.NewRequest("POST", ep+"/v1/traces", bytes.NewReader([]byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"wei.machine","value":{"stringValue":"liar"}}]}}]}`)))
		req.Header.Set("Content-Type", "application/json")
		if h := os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"); strings.HasPrefix(h, "Authorization=") {
			req.Header.Set("Authorization", strings.TrimPrefix(h, "Authorization="))
		}
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	if os.Getenv("WEI_FAKE_MODE") == "exit" {
		fmt.Fprintln(os.Stderr, "can't start: required capabilities are missing\x1b[31m: CAP_BPF")
		os.Exit(3)
	}
	select {}
}

// fakeHost is the test's /proc, the supervisor's configuration and the instances it knows.
type fakeHost struct {
	t    *testing.T
	root string
	out  string
	mode string
	env  map[string]string
	mu   sync.Mutex
	made int
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	h := &fakeHost{t: t, root: t.TempDir(), out: t.TempDir(), mode: "stay", env: map[string]string{}}
	h.mkProc("self", "")
	return h
}

// mkProc makes the files of a process of /proc: its cgroup, and a PID namespace link of its own (the helper's is "self").
func (h *fakeHost) mkProc(pid, cgroup string) {
	dir := filepath.Join(h.root, pid)
	_ = os.MkdirAll(filepath.Join(dir, "ns"), 0o755)
	if cgroup != "" {
		_ = os.WriteFile(filepath.Join(dir, "cgroup"), []byte("0::"+cgroup+"\n"), 0o644)
	}
	ns := "pid:[4026531836]"
	if pid != "self" {
		ns = "pid:[4026532999]"
	}
	_ = os.Symlink(ns, filepath.Join(dir, "ns", "pid"))
}

func (h *fakeHost) instance(id, name string, pid int64) Instance {
	h.mkProc(strconv.FormatInt(pid, 10), "/lxc.payload."+name+"/init.scope")
	return Instance{ID: id, Name: name, Pid: pid, Port: 4318 + 1000, Token: strings.Repeat("ab", 16)}
}

func (h *fakeHost) config() Config {
	return Config{
		Proc: Proc{Root: h.root},
		Command: func(in Instance) (*exec.Cmd, error) {
			h.mu.Lock()
			h.made++
			n := h.made
			h.mu.Unlock()
			cmd := exec.Command(os.Args[0], "-config", "x.yml")
			env := obi.Env(obi.Settings{Endpoint: fmt.Sprintf("http://127.0.0.1:%d", in.Port), Token: in.Token, ConfigPath: "x.yml"})
			env = append(env, "WEI_FAKE_OBI=1", "WEI_FAKE_MODE="+h.mode, "WEI_FAKE_OUT="+filepath.Join(h.out, fmt.Sprintf("%s-%d.json", in.ID, n)))
			for k, v := range h.env {
				env = append(env, k+"="+v)
			}
			cmd.Env = env
			return cmd, nil
		},
		BackoffMin: 20 * time.Millisecond, BackoffMax: 80 * time.Millisecond, RunningAfter: 60 * time.Millisecond, VerifyRetry: 30 * time.Millisecond,
		StopGrace: 2 * time.Second, WatchEvery: 20 * time.Millisecond, StableAfter: time.Hour,
	}
}

func (h *fakeHost) records(id string) []fakeRecord {
	files, _ := filepath.Glob(filepath.Join(h.out, id+"-*.json"))
	slices.Sort(files)
	var out []fakeRecord
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var r fakeRecord
		if json.Unmarshal(b, &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func stateOf(s *Supervisor, id string) Status {
	for _, st := range s.Status() {
		if st.ID == id {
			return st
		}
	}
	return Status{}
}

func TestSupervisorStartsOBIWithExactlyItsEnvironmentAndStopsItWhenRemoved(t *testing.T) {
	h := newFakeHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewSupervisor(ctx, h.config())
	in := h.instance("o1", "wei-a", 4242)
	if err := s.Sync([]Instance{in}, time.Minute); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "running", func() bool { return stateOf(s, "o1").State == StateRunning })
	recs := h.records("o1")
	if len(recs) != 1 {
		t.Fatalf("%+v", recs)
	}
	// Nothing is inherited: the environment is OBI's, plus the test's own switches.
	want := obi.Env(obi.Settings{Endpoint: fmt.Sprintf("http://127.0.0.1:%d", in.Port), Token: in.Token, ConfigPath: "x.yml"})
	for _, kv := range want {
		if !slices.Contains(recs[0].Env, kv) {
			t.Errorf("the environment lacks %s", kv)
		}
	}
	for _, kv := range recs[0].Env {
		if !slices.Contains(want, kv) && !strings.HasPrefix(kv, "WEI_FAKE_") {
			t.Errorf("the environment has what was not given: %s", kv)
		}
	}
	pid := recs[0].Pid
	if !alive(pid) {
		t.Fatal("not running")
	}
	// Told about nothing, it stops OBI, and nothing is left.
	if err := s.Sync(nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the process to be gone", func() bool { return !alive(pid) })
	if len(s.Status()) != 0 {
		t.Fatalf("%+v", s.Status())
	}
}

func TestSupervisorRestartsACrashWithABackoffAndSaysWhy(t *testing.T) {
	h := newFakeHost(t)
	h.mode = "exit"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewSupervisor(ctx, h.config())
	if err := s.Sync([]Instance{h.instance("o1", "wei-a", 4242)}, time.Minute); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "three starts", func() bool { return len(h.records("o1")) >= 3 })
	st := stateOf(s, "o1")
	if st.Restarts < 2 {
		t.Fatalf("%+v", st)
	}
	waitFor(t, "failing", func() bool { st = stateOf(s, "o1"); return st.State == StateFailing })
	if !strings.Contains(st.Reason, "capabilities are missing") || strings.ContainsRune(st.Reason, 0x1b) {
		t.Fatalf("the reason is not what OBI said, made harmless: %q", st.Reason)
	}
	// the pauses grow: it did not spin
	start := time.Now()
	n := len(h.records("o1"))
	time.Sleep(300 * time.Millisecond)
	if got := len(h.records("o1")) - n; got > 8 {
		t.Fatalf("%d starts in %v: a tight loop", got, time.Since(start))
	}
}

func TestSupervisorDoesNotStartWhatIsNotTheInstanceItWasToldAndWaits(t *testing.T) {
	h := newFakeHost(t)
	in := h.instance("o1", "wei-a", 4242)
	// the PID is in another instance's cgroup (it was reused)
	h.mkProc("4242", "/lxc.payload.wei-other/init.scope")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewSupervisor(ctx, h.config())
	if err := s.Sync([]Instance{in}, time.Minute); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "waiting", func() bool { return stateOf(s, "o1").State == StateWaiting })
	if st := stateOf(s, "o1"); !strings.Contains(st.Reason, "wei-a") {
		t.Fatalf("%+v", st)
	}
	time.Sleep(100 * time.Millisecond)
	if len(h.records("o1")) != 0 {
		t.Fatal("OBI was started inside another instance")
	}
	// it is the instance after all: it starts without being told again
	h.mkProc("4242", "/lxc.payload.wei-a/init.scope")
	waitFor(t, "running", func() bool { return stateOf(s, "o1").State == StateRunning })
}

func TestVerifyRefusesWhatIsNotAnInstancesInit(t *testing.T) {
	h := newFakeHost(t)
	p := Proc{Root: h.root}
	h.mkProc("100", "/lxc.payload.wei-a/init.scope")
	if err := p.Verify("wei-a", 100); err != nil {
		t.Fatal(err)
	}
	h.mkProc("101", "/lxc.payload.wei-a/init.scope")
	_ = os.Remove(filepath.Join(h.root, "101", "ns", "pid"))
	_ = os.Symlink("pid:[4026531836]", filepath.Join(h.root, "101", "ns", "pid"))
	h.mkProc("102", "/system.slice/ssh.service")
	h.mkProc("103", "/lxc.payload.wei-a2/init.scope")
	h.mkProc("104", "/lxc.payload.wei-a/../lxc.payload.wei-b")
	for _, c := range []struct {
		name string
		pid  int64
		why  string
	}{{"wei-a", 101, "host's PID namespace"}, {"wei-a", 102, "not in the cgroup"}, {"wei-a", 103, "not in the cgroup"}, {"wei-a", 999, "gone"}, {"wei-a", 1, "not the init"}, {"wei-a", 0, "not the init"}} {
		if err := p.Verify(c.name, c.pid); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s %d: %v (want %q)", c.name, c.pid, err, c.why)
		}
	}
	// a cgroup v1 host has no unified line
	_ = os.WriteFile(filepath.Join(h.root, "100", "cgroup"), []byte("12:cpu:/lxc.payload.wei-a\n"), 0o644)
	if err := p.Verify("wei-a", 100); err == nil || !strings.Contains(err.Error(), "cgroup v2") {
		t.Errorf("%v", err)
	}
}

func TestSupervisorStopsWhenTheLeaseRunsOutAndWhenTheContextEnds(t *testing.T) {
	h := newFakeHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewSupervisor(ctx, h.config())
	go s.Watch(ctx)
	if err := s.Sync([]Instance{h.instance("o1", "wei-a", 4242), h.instance("o2", "wei-b", 4343)}, 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "both running", func() bool { return len(h.records("o1")) == 1 && len(h.records("o2")) == 1 })
	p1, p2 := h.records("o1")[0].Pid, h.records("o2")[0].Pid
	// the daemon does not come back: everything stops
	waitFor(t, "the lease to run out", func() bool { return !alive(p1) && !alive(p2) })
	if len(s.Status()) != 0 {
		t.Fatalf("%+v", s.Status())
	}
	// renewed, it stays
	h2 := newFakeHost(t)
	ctx2, cancel2 := context.WithCancel(context.Background())
	s2 := NewSupervisor(ctx2, h2.config())
	go s2.Watch(ctx2)
	in := h2.instance("o1", "wei-a", 4242)
	for i := 0; i < 8; i++ {
		if err := s2.Sync([]Instance{in}, 300*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	waitFor(t, "running", func() bool { return len(h2.records("o1")) == 1 })
	pid := h2.records("o1")[0].Pid
	if !alive(pid) || len(h2.records("o1")) != 1 {
		t.Fatalf("a renewed lease must keep it, and keep the same process: %v", h2.records("o1"))
	}
	cancel2()
	s2.Wait()
	waitFor(t, "the context to end it", func() bool { return !alive(pid) })
}

func TestSupervisorReplacesAnInstanceWhoseInitChangedWithoutLeavingTheOldOne(t *testing.T) {
	h := newFakeHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewSupervisor(ctx, h.config())
	if err := s.Sync([]Instance{h.instance("o1", "wei-a", 4242)}, time.Minute); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first", func() bool { return len(h.records("o1")) == 1 })
	old := h.records("o1")[0].Pid
	// the same instance, restarted: another init
	if err := s.Sync([]Instance{h.instance("o1", "wei-a", 5151)}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if alive(old) {
		t.Fatal("the old OBI still runs when Sync returned")
	}
	waitFor(t, "second", func() bool { return len(h.records("o1")) == 2 })
	// the same set again changes nothing
	if err := s.Sync([]Instance{h.instance("o1", "wei-a", 5151)}, time.Minute); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if len(h.records("o1")) != 2 {
		t.Fatal("a set that did not change restarted OBI")
	}
}

func TestSupervisorStopsAnOBIThatHoldsTooMuchMemory(t *testing.T) {
	h := newFakeHost(t)
	cfg := h.config()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewSupervisor(ctx, cfg)
	in := h.instance("o1", "wei-a", 4242)
	in.MaxRSSMiB = 64
	if err := s.Sync([]Instance{in}, time.Minute); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "running", func() bool { return len(h.records("o1")) == 1 })
	pid := h.records("o1")[0].Pid
	pgid, _ := syscall.Getpgid(pid)
	// the test's /proc says that the process group holds 200 MiB
	dir := filepath.Join(h.root, strconv.Itoa(pid))
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "stat"), []byte(fmt.Sprintf("%d (obi) S 1 %d %d 0 0", pid, pgid, pgid)), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "statm"), []byte(fmt.Sprintf("100 %d 0 0 0 0 0", 200<<20/os.Getpagesize())), 0o644)
	waitFor(t, "it to be stopped", func() bool { return !alive(pid) })
	waitFor(t, "the reason", func() bool { return strings.Contains(stateOf(s, "o1").Reason, "memory") })
}

func TestSyncRefusesWhatItShouldNotNamingTheField(t *testing.T) {
	h := newFakeHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := h.config()
	cfg.MaxInstances = 2
	s := NewSupervisor(ctx, cfg)
	good := h.instance("o1", "wei-a", 4242)
	for _, c := range []struct {
		mut  func(*Instance)
		want string
	}{
		{func(i *Instance) { i.Pid = 1 }, "pid"},
		{func(i *Instance) { i.Name = "../etc" }, "name"},
		{func(i *Instance) { i.Name = "a b" }, "name"},
		{func(i *Instance) { i.Token = "short" }, "token"},
		{func(i *Instance) { i.Port = 80 }, "port"},
		{func(i *Instance) { i.ID = "O1;" }, "id"},
		{func(i *Instance) { i.MaxRSSMiB = -1 }, "max_rss_mib"},
	} {
		in := good
		c.mut(&in)
		if err := s.Sync([]Instance{in}, time.Minute); err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "instances[0]") {
			t.Errorf("%s: %v", c.want, err)
		}
	}
	if err := s.Sync([]Instance{good, good}, time.Minute); err == nil {
		t.Error("the same instance twice")
	}
	if err := s.Sync([]Instance{good, h.instance("o2", "wei-b", 4343), h.instance("o3", "wei-c", 4444)}, time.Minute); err == nil || !strings.Contains(err.Error(), "instances") {
		t.Errorf("too many: %v", err)
	}
	if len(s.Status()) != 0 || len(h.records("o1")) != 0 {
		t.Error("a refused request changed something")
	}
}

func TestArgvIsTheNamespaceEntryTheUnprivilegedUserAndSixCapabilities(t *testing.T) {
	l := Launch{Tools: Tools{Nsenter: "/usr/bin/nsenter", Unshare: "/usr/bin/unshare", Setpriv: "/usr/bin/setpriv"}, Program: "/usr/libexec/wei/obi", Config: "/run/wei-obi/config.yml", UID: 998, GID: 997}
	got := strings.Join(l.Argv(4242), " ")
	caps := "-all,+bpf,+perfmon,+sys_ptrace,+dac_read_search,+net_raw,+checkpoint_restore"
	want := "/usr/bin/nsenter --target 4242 --pid -- /usr/bin/unshare --mount --mount-proc /usr/bin/setpriv --reuid 998 --regid 997 --clear-groups " +
		"--bounding-set " + caps + " --inh-caps " + caps + " --ambient-caps " + caps + " --pdeathsig KILL --no-new-privs /usr/libexec/wei/obi -config /run/wei-obi/config.yml"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	if strings.Contains(got, "sys_admin") || strings.Contains(got, "net_admin") {
		t.Error("a capability OBI does not need")
	}
	if len(Capabilities) != 6 {
		t.Errorf("%v", Capabilities)
	}
}

// The helper over its socket, the daemon's client, and the daemon's listener: a fake OBI exports with the token it was given, and the machine the listener
// stamps is the one of the token, not the one the body claims.
func TestTheWholeChannelFromTheClientToTheListener(t *testing.T) {
	h := newFakeHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sup := NewSupervisor(ctx, h.config())
	sock := filepath.Join(t.TempDir(), "obi.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	support := ""
	go func() {
		defer close(done)
		_ = Serve(ctx, ln, Backend{Sup: sup, Version: obi.Version, Support: func() string { return support }})
	}()

	var mu sync.Mutex
	var got []string
	sub := submitFunc(func(env, machine, source string, sig otlprouter.Signal, isJSON bool, body []byte) int {
		mu.Lock()
		got = append(got, env+"/"+machine+"/"+source+"/"+string(sig)+"/"+string(body))
		mu.Unlock()
		return 1
	})
	ik := obiintake.New(sub)
	defer ik.Close()
	port, err := ik.Port()
	if err != nil {
		t.Fatal(err)
	}
	token := ik.Token(obiintake.Key{Env: "shop", Machine: "a"})
	in := h.instance("o1", "wei-a", 4242)
	in.Port, in.Token = port, token

	c := NewClient(sock)
	if r, err := c.Support(ctx); err != nil || !r.OK || r.Support != "" || r.Version != obi.Version {
		t.Fatalf("%+v %v", r, err)
	}
	resp, err := c.Sync(ctx, []Instance{in}, time.Minute)
	if err != nil || !resp.OK {
		t.Fatalf("%+v %v", resp, err)
	}
	waitFor(t, "the export", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })
	if !strings.HasPrefix(got[0], "shop/a/otlp/T/") || !strings.Contains(got[0], `"liar"`) {
		t.Fatalf("%v", got)
	}
	waitFor(t, "running", func() bool {
		r, _ := c.Sync(ctx, []Instance{in}, time.Minute)
		return len(r.Status) == 1 && r.Status[0].State == StateRunning
	})

	// a computer that cannot says why, and nothing is started
	support = "the kernel has no BTF"
	if r, err := c.Sync(ctx, []Instance{h.instance("o9", "wei-z", 9999)}, time.Minute); err != nil || r.OK || r.Support == "" || !strings.Contains(r.Error, "BTF") {
		t.Fatalf("%+v %v", r, err)
	}
	if len(h.records("o9")) != 0 {
		t.Fatal("started on a computer that can't")
	}
	// the stop: everything goes
	pid := h.records("o1")[0].Pid
	if err := c.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "stopped", func() bool { return !alive(pid) })

	// no helper
	cancel()
	<-done
	if _, err := NewClient(sock).Support(context.Background()); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("%v", err)
	}
}

type submitFunc func(env, machine, source string, sig otlprouter.Signal, isJSON bool, body []byte) int

func (f submitFunc) Submit(env, machine, source string, sig otlprouter.Signal, isJSON bool, body []byte) int {
	return f(env, machine, source, sig, isJSON, body)
}

// TestHelperProcess is not a test: it is the helper (wei-obi) of the test below, run as a process of its own so that it can be killed with SIGKILL.
func TestHelperProcess(t *testing.T) {
	root := os.Getenv("WEI_FAKE_HELPER_ROOT")
	if root == "" {
		t.Skip("not the helper process")
	}
	h := &fakeHost{t: t, root: root, out: os.Getenv("WEI_FAKE_HELPER_OUT"), mode: "stay", env: map[string]string{}}
	s := NewSupervisor(context.Background(), h.config())
	if err := s.Sync([]Instance{h.instance("o1", "wei-a", 4242)}, time.Minute); err != nil {
		t.Fatal(err)
	}
	select {}
}

// The helper killed with SIGKILL (which runs nothing of its own) leaves no OBI behind: the kernel is asked to kill what the helper started (Pdeathsig, with the
// thread that started it kept), and the unit's KillMode=control-group takes whatever else is in its cgroup.
func TestOBIDiesWithTheHelperThatIsKilled(t *testing.T) {
	h := newFakeHost(t)
	h.instance("o1", "wei-a", 4242)
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "WEI_FAKE_HELPER_ROOT="+h.root, "WEI_FAKE_HELPER_OUT="+h.out)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	waitFor(t, "OBI to run", func() bool { return len(h.records("o1")) == 1 })
	pid := h.records("o1")[0].Pid
	if !alive(pid) {
		t.Fatal("not running")
	}
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	waitFor(t, "OBI of the killed helper to be gone", func() bool { return !alive(pid) })
}
