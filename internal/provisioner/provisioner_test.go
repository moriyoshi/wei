package provisioner_test

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lxc/incus/v7/shared/api"

	provapi "github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/incus/incustest"
	"github.com/moriyoshi/wei/internal/provisioner"
)

func TestMaskerHidesSecretsAcrossAnyChunking(t *testing.T) {
	secrets := []string{"hunter2", "p@ss", "abcd", "cdx", "ab", "abc"}
	input := []byte("a hunter2 b p@ss c abcd cdx abcdx hunter hunter2hunter2 ab abc abx tail-hun")
	whole := func() string {
		m := provisioner.NewMasker(secrets)
		return string(append(m.Write(input), m.Flush()...))
	}()
	for _, s := range secrets {
		if strings.Contains(whole, s) && s != "abx" {
			// "ab" etc may legitimately remain inside words that are not secrets
			// only if no secret matched there; with these inputs none may.
			t.Errorf("secret %q leaked in %q", s, whole)
		}
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 500; i++ {
		m := provisioner.NewMasker(secrets)
		var got []byte
		rest := input
		for len(rest) > 0 {
			n := 1 + rng.Intn(5)
			n = min(n, len(rest))
			got = append(got, m.Write(rest[:n])...)
			rest = rest[n:]
		}
		got = append(got, m.Flush()...)
		if string(got) != whole {
			t.Fatalf("chunking changed the result:\n got %q\nwant %q", got, whole)
		}
	}
	m := provisioner.NewMasker(nil)
	if string(m.Write([]byte("plain"))) != "plain" || m.Flush() != nil {
		t.Error("no secrets: output changed")
	}
	if got := provisioner.NewMasker([]string{""}).Write([]byte("x")); string(got) != "x" {
		t.Error("an empty secret masked something")
	}
}

func TestJobIDIsStableValidAndDistinct(t *testing.T) {
	a := provisioner.JobID("op1", "web", "install", "")
	if a != provisioner.JobID("op1", "web", "install", "") {
		t.Error("not stable")
	}
	if !agentapi.ValidJobID(a) {
		t.Errorf("%q is not a valid job ID", a)
	}
	seen := map[string]bool{a: true}
	for _, id := range []string{
		provisioner.JobID("op2", "web", "install", ""), provisioner.JobID("op1", "db", "install", ""),
		provisioner.JobID("op1", "web", "other", ""), provisioner.JobID("op1", "web", "install", "install"),
		provisioner.JobID("op1web", "", "install", ""),
	} {
		if seen[id] {
			t.Errorf("collision on %q", id)
		}
		seen[id] = true
	}
}

func mkTar(entries ...[2]string) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range entries {
		if strings.HasSuffix(e[0], "/") {
			tw.WriteHeader(&tar.Header{Name: e[0], Typeflag: tar.TypeDir, Mode: 0o755})
			continue
		}
		tw.WriteHeader(&tar.Header{Name: e[0], Size: int64(len(e[1])), Mode: 0o644, Typeflag: tar.TypeReg})
		tw.Write([]byte(e[1]))
	}
	tw.Close()
	return b.Bytes()
}

func TestInspectTar(t *testing.T) {
	for name, c := range map[string]struct {
		data     []byte
		kind     string
		contents bool
		err      bool
	}{
		"single file":   {mkTar([2]string{"app.conf", "x"}), "file", false, false},
		"one directory": {mkTar([2]string{"site/", ""}, [2]string{"site/a", "1"}, [2]string{"site/b/", ""}), "dir", false, false},
		"loose files":   {mkTar([2]string{"a", "1"}, [2]string{"b", "2"}), "dir", true, false},
		"dot prefix":    {mkTar([2]string{"./site/a", "1"}), "dir", false, false},
		"empty":         {mkTar(), "", false, true},
		"dotdot":        {mkTar([2]string{"../etc/passwd", "x"}), "", false, true},
		"absolute":      {mkTar([2]string{"/etc/passwd", "x"}), "", false, true},
		"not a tar":     {[]byte("hello, this is not a tar archive at all, but it is long enough to read a header from"), "", false, true},
	} {
		kind, contents, err := provisioner.InspectTar(bytes.NewReader(c.data))
		if (err != nil) != c.err || kind != c.kind || contents != c.contents {
			t.Errorf("%s: got (%q,%v,%v), want (%q,%v,err=%v)", name, kind, contents, err, c.kind, c.contents, c.err)
		}
	}
}

func TestAnsibleArgvIsAnArgumentList(t *testing.T) {
	a := provapi.NewAnsibleLocal("play", "site.yml")
	a.Tags, a.SkipTags, a.Limit, a.Become = []string{"web", "db"}, []string{"slow"}, "web; rm -rf /", true
	a.ExtraVars = map[string]any{"b": 2, "a": "x y"}
	a.RawArguments = []string{"-vv"}
	argv, err := provisioner.AnsibleArgv(&a)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ansible-playbook", "--inventory", "localhost,", "--connection", "local", "--limit", "web; rm -rf /",
		"--tags", "web,db", "--skip-tags", "slow", "--extra-vars", `{"a":"x y","b":2}`, "--become", "-vv", "site.yml"}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("argv = %q\nwant   %q", argv, want)
	}
	a.Playbook = "--evil"
	if _, err := provisioner.AnsibleArgv(&a); err == nil {
		t.Error("a playbook that looks like a flag was accepted")
	}
}

// --- running provisioners against the fake agent ---------------------------------

type sink struct {
	mu    sync.Mutex
	out   map[string][]byte // "stream"
	steps []string
}

func (s *sink) Step(m string) { s.mu.Lock(); s.steps = append(s.steps, m); s.mu.Unlock() }
func (s *sink) Write(p string, st provapi.OutputStream, d []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.out == nil {
		s.out = map[string][]byte{}
	}
	s.out[string(st)] = append(s.out[string(st)], d...)
}
func (s *sink) text(st provapi.OutputStream) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.out[string(st)])
}

type uploads map[string][]byte

func (u uploads) Open(id string) (io.ReadSeekCloser, error) {
	b, ok := u[id]
	if !ok {
		return nil, io.ErrUnexpectedEOF
	}
	return nopSeeker{bytes.NewReader(b)}, nil
}

type nopSeeker struct{ *bytes.Reader }

func (nopSeeker) Close() error { return nil }

type env struct {
	inc   *incustest.Fake
	world *incustest.World
	agent incus.Agent
	r     *provisioner.Runner
}

func newEnv(t *testing.T, ups uploads) *env {
	t.Helper()
	inc := incustest.New()
	w := incustest.NewWorld(inc)
	ctx := context.Background()
	if err := inc.CreateInstance(ctx, api.InstancesPost{Name: "m1", Type: api.InstanceTypeContainer}, incus.ImageRef{}, nil); err == nil {
		t.Fatal("created from a missing image")
	}
	inc.SeedImage("fp", "img", "container", nil)
	if err := inc.CreateInstance(ctx, api.InstancesPost{Name: "m1", Type: api.InstanceTypeContainer}, incus.ImageRef{Alias: "img"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := inc.SetState(ctx, "m1", api.InstanceStatePut{Action: "start"}); err != nil {
		t.Fatal(err)
	}
	ag, _, err := w.Provider().Ensure(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	return &env{inc: inc, world: w, agent: ag, r: &provisioner.Runner{Agent: ag, Uploads: ups}}
}

func shell(name, script string) provapi.ProvisionerSpec {
	s := provapi.NewShellProvisioner(provapi.ProvisionerName(name), script)
	return provapi.ProvisionerSpec{Shell: &s}
}

func TestShellOutputExitCodeAndUser(t *testing.T) {
	e := newEnv(t, nil)
	out := &sink{}
	res := e.r.Run(context.Background(), provisioner.Task{Spec: shell("hello", "echo hi\nerr oops\nexit 0"), Machine: "web", Operation: "op", User: "vagrant"}, out)
	if res.Status != provapi.ProvSucceeded || res.ExitCode == nil || *res.ExitCode != 0 || res.Err != nil {
		t.Fatalf("%+v", res)
	}
	if out.text(provapi.StreamStdout) != "hi\n" || out.text(provapi.StreamStderr) != "oops\n" {
		t.Errorf("output: %q %q", out.text(provapi.StreamStdout), out.text(provapi.StreamStderr))
	}
	spec, _ := e.world.JobSpec("m1", res.Jobs[0])
	if spec.User != "" {
		t.Errorf("a privileged script ran as %q", spec.User)
	}

	sh := provapi.NewShellProvisioner("unpriv", "echo x")
	sh.Privileged = false
	res = e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{Shell: &sh}, Machine: "web", Operation: "op", User: "vagrant"}, &sink{})
	spec, _ = e.world.JobSpec("m1", res.Jobs[0])
	if spec.User != "vagrant" {
		t.Errorf("an unprivileged script ran as %q", spec.User)
	}

	res = e.r.Run(context.Background(), provisioner.Task{Spec: shell("bad", "echo before\nexit 3"), Machine: "web", Operation: "op"}, out)
	if res.Status != provapi.ProvFailed || res.ExitCode == nil || *res.ExitCode != 3 || res.Err == nil || !strings.Contains(res.Err.Error(), "exit status 3") {
		t.Fatalf("failure: %+v", res)
	}
}

func TestShellMasksSensitiveEnvEvenWhenSplitAcrossChunks(t *testing.T) {
	e := newEnv(t, nil)
	sh := provapi.NewShellProvisioner("secret", "chunks token=s3cr3t-value!\nenv TOKEN\nerr s3cr3t-value stderr")
	sh.Env = map[string]string{"TOKEN": "s3cr3t-value", "PLAIN": "visible"}
	sh.SensitiveEnv = []string{"TOKEN"}
	out := &sink{}
	res := e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{Shell: &sh}, Machine: "web", Operation: "op"}, out)
	if res.Status != provapi.ProvSucceeded {
		t.Fatalf("%+v", res)
	}
	all := out.text(provapi.StreamStdout) + out.text(provapi.StreamStderr)
	if strings.Contains(all, "s3cr3t") {
		t.Fatalf("secret leaked: %q", all)
	}
	if out.text(provapi.StreamStdout) != "token=***!\n***\n" || out.text(provapi.StreamStderr) != "*** stderr\n" {
		t.Errorf("stdout=%q stderr=%q", out.text(provapi.StreamStdout), out.text(provapi.StreamStderr))
	}
	spec, _ := e.world.JobSpec("m1", res.Jobs[0])
	if spec.Env["TOKEN"] != "s3cr3t-value" {
		t.Error("the script didn't get the real value")
	}
}

func TestSameJobIsNeverStartedTwice(t *testing.T) {
	e := newEnv(t, nil)
	task := provisioner.Task{Spec: shell("once", "wait g\necho done"), Machine: "web", Operation: "op"}
	var wg sync.WaitGroup
	results := make([]provisioner.Result, 2)
	outs := []*sink{{}, {}}
	for i := range results {
		wg.Add(1)
		go func() { defer wg.Done(); results[i] = e.r.Run(context.Background(), task, outs[i]) }()
	}
	time.Sleep(100 * time.Millisecond)
	e.world.Open("g")
	wg.Wait()
	if n := e.world.Starts(provisioner.JobID("op", "web", "once", "")); n != 1 {
		t.Fatalf("the script ran %d times", n)
	}
	for i := range results {
		if results[i].Status != provapi.ProvSucceeded || outs[i].text(provapi.StreamStdout) != "done\n" {
			t.Errorf("run %d: %+v %q", i, results[i], outs[i].text(provapi.StreamStdout))
		}
	}
}

func TestResumeSkipsOutputAlreadyDelivered(t *testing.T) {
	e := newEnv(t, nil)
	sh := provapi.NewShellProvisioner("long", "echo line one\nchunks tok=SECRET-12345 end\nwait g\necho last")
	sh.Env, sh.SensitiveEnv = map[string]string{"X": "SECRET-12345"}, []string{"X"}
	task := provisioner.Task{Spec: provapi.ProvisionerSpec{Shell: &sh}, Machine: "web", Operation: "op"}

	// The first daemon follows until it is stopped mid-job.
	first := &sink{}
	ctx, cancel := context.WithCancel(context.Background())
	r1 := &provisioner.Runner{Agent: e.agent, Shutdown: func() bool { return true }}
	done := make(chan provisioner.Result)
	go func() { done <- r1.Run(ctx, task, first) }()
	for i := 0; i < 100 && !strings.Contains(first.text(provapi.StreamStdout), "end"); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	res := <-done
	if res.Status != provapi.ProvRunning {
		t.Fatalf("a daemon shutting down must leave the job running: %+v", res)
	}
	if e.world.Starts(provisioner.JobID("op", "web", "long", "")) != 1 {
		t.Fatal("job did not start")
	}

	// The second daemon reattaches, skipping what the first delivered.
	second := &sink{}
	task.Skip = map[provapi.OutputStream]int64{provapi.StreamStdout: int64(len(first.text(provapi.StreamStdout)))}
	go func() { time.Sleep(100 * time.Millisecond); e.world.Open("g") }()
	res = e.r.Run(context.Background(), task, second)
	if res.Status != provapi.ProvSucceeded {
		t.Fatalf("%+v", res)
	}
	if got, want := first.text(provapi.StreamStdout)+second.text(provapi.StreamStdout), "line one\ntok=*** end\nlast\n"; got != want {
		t.Errorf("combined output %q, want %q", got, want)
	}
	if e.world.Starts(provisioner.JobID("op", "web", "long", "")) != 1 {
		t.Error("the script ran again after the restart")
	}
}

func TestCancelStopsTheJobButShutdownDoesNot(t *testing.T) {
	e := newEnv(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan provisioner.Result)
	go func() {
		done <- e.r.Run(ctx, provisioner.Task{Spec: shell("stuck", "echo start\nwait never"), Machine: "web", Operation: "op"}, &sink{})
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	res := <-done
	if res.Status != provapi.ProvCancelled {
		t.Fatalf("%+v", res)
	}
	j, err := e.agent.Job(context.Background(), provisioner.JobID("op", "web", "stuck", ""))
	if err != nil || j.State != agentapi.JobCanceled {
		t.Fatalf("job after cancel: %+v %v", j, err)
	}
}

func TestFileProvisionerSendsTheRightKind(t *testing.T) {
	ups := uploads{
		"single": mkTar([2]string{"app.conf", "x"}),
		"tree":   mkTar([2]string{"site/", ""}, [2]string{"site/index.html", "<p>"}),
	}
	e := newEnv(t, ups)
	f1 := provapi.FileProvisioner{Name: "f1", Run: provapi.RunOnce, Upload: "single", Destination: "/etc/app.conf"}
	f2 := provapi.FileProvisioner{Name: "f2", Run: provapi.RunOnce, Upload: "tree", Destination: "/var/www"}
	for _, f := range []provapi.FileProvisioner{f1, f2} {
		f := f
		res := e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{File: &f}, Machine: "web", Operation: "op", User: "vagrant"}, &sink{})
		if res.Status != provapi.ProvSucceeded {
			t.Fatalf("%s: %+v", f.Name, res)
		}
	}
	got := e.world.Files("m1")
	if len(got) != 2 || got[0].Query.Kind != "file" || got[0].Query.Dest != "/etc/app.conf" || got[0].Query.User != "vagrant" ||
		got[1].Query.Kind != "dir" || got[1].Query.Contents {
		t.Fatalf("%+v", got)
	}
	missing := provapi.FileProvisioner{Name: "f3", Run: provapi.RunOnce, Upload: "nope", Destination: "/x"}
	if res := e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{File: &missing}, Machine: "web", Operation: "op"}, &sink{}); res.Status != provapi.ProvFailed {
		t.Errorf("a missing upload succeeded: %+v", res)
	}
}

func TestAnsibleInstallsThenRunsInTheProvisioningPath(t *testing.T) {
	ups := uploads{"play": mkTar([2]string{"site.yml", "- hosts: all"})}
	e := newEnv(t, ups)
	a := provapi.NewAnsibleLocal("play", "site.yml")
	a.Upload = "play"
	a.ProvisioningPath = "/opt/play"
	a.GalaxyRoleFile = "requirements.yml"
	out := &sink{}
	res := e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{Ansible: &a}, Machine: "web", Operation: "op"}, out)
	if res.Status != provapi.ProvSucceeded {
		t.Fatalf("%+v", res)
	}
	if len(res.Jobs) != 3 {
		t.Fatalf("jobs = %v, want install, galaxy and playbook", res.Jobs)
	}
	install, _ := e.world.JobSpec("m1", res.Jobs[0])
	if !strings.Contains(install.Script, "apt-get") || !strings.Contains(install.Script, "apk add") {
		t.Errorf("install script lacks package managers: %q", install.Script)
	}
	run, _ := e.world.JobSpec("m1", res.Jobs[2])
	if run.Dir != "/opt/play" || run.Argv[0] != "ansible-playbook" || run.Argv[len(run.Argv)-1] != "site.yml" {
		t.Errorf("playbook job: %+v", run)
	}
	files := e.world.Files("m1")
	if len(files) != 1 || files[0].Query.Dest != "/opt/play/" || !files[0].Query.Contents {
		t.Errorf("playbook upload: %+v", files)
	}

	// With install: false there is no install job.
	b := provapi.NewAnsibleLocal("noinst", "site.yml")
	b.Install = false
	res = e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{Ansible: &b}, Machine: "web", Operation: "op"}, &sink{})
	if len(res.Jobs) != 1 {
		t.Errorf("jobs = %v", res.Jobs)
	}
}

// An upload of one file (play.yml) into a provisioning path that doesn't exist
// yet: the agent takes a one-file tar for a file and wrote it AS the path, and
// the playbook then failed to start in a "directory" that was the file.
func TestAnsibleWithOneFileUploadMakesTheProvisioningDirectory(t *testing.T) {
	ups := uploads{"one": mkTar([2]string{"play.yml", "- hosts: all"})}
	e := newEnv(t, ups)
	a := provapi.NewAnsibleLocal("one", "play.yml")
	a.Upload = "one"
	a.ProvisioningPath = "/vagrant/new"
	a.Install = false
	res := e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{Ansible: &a}, Machine: "web", Operation: "op"}, &sink{})
	if res.Status != provapi.ProvSucceeded {
		t.Fatalf("%+v", res)
	}
	if e.world.Path("m1", "/vagrant/new") != "dir" || e.world.Path("m1", "/vagrant/new/play.yml") != "file" {
		t.Errorf("the playbook is not in the directory: %q %q", e.world.Path("m1", "/vagrant/new"), e.world.Path("m1", "/vagrant/new/play.yml"))
	}

	// A file left at the path by an earlier run is named, and kept.
	e.world.PutPath("m1", "/vagrant/left", "file")
	b := provapi.NewAnsibleLocal("two", "play.yml")
	b.Upload = "one"
	b.ProvisioningPath = "/vagrant/left"
	b.Install = false
	res = e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{Ansible: &b}, Machine: "web", Operation: "op"}, &sink{})
	if res.Status != provapi.ProvFailed || res.Err == nil || !strings.Contains(res.Err.Error(), "/vagrant/left exists and is a file") {
		t.Fatalf("%+v", res)
	}
	if e.world.Path("m1", "/vagrant/left") != "file" {
		t.Error("the file was removed or replaced")
	}
}

// The file provisioner keeps Vagrant's meaning: a file goes AS the destination
// unless that is a directory or ends in a slash.
func TestFileProvisionerOneFileKeepsItsDestination(t *testing.T) {
	ups := uploads{"one": mkTar([2]string{"play.yml", "x"})}
	e := newEnv(t, ups)
	f := provapi.FileProvisioner{Name: "f", Run: provapi.RunOnce, Upload: "one", Destination: "/tmp/renamed"}
	if res := e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{File: &f}, Machine: "web", Operation: "op"}, &sink{}); res.Status != provapi.ProvSucceeded {
		t.Fatalf("%+v", res)
	}
	if got := e.world.Files("m1"); len(got) != 1 || got[0].Query.Dest != "/tmp/renamed" {
		t.Errorf("%+v", got)
	}
	if e.world.Path("m1", "/tmp/renamed") != "file" {
		t.Error("the file does not take the destination's name")
	}
}

func TestRebootIsRequestedOnlyAfterSuccess(t *testing.T) {
	e := newEnv(t, nil)
	sh := provapi.NewShellProvisioner("r", "echo x")
	sh.Reboot = true
	if res := e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{Shell: &sh}, Machine: "w", Operation: "op"}, &sink{}); !res.Reboot {
		t.Error("no reboot after success")
	}
	sh2 := provapi.NewShellProvisioner("r2", "exit 1")
	sh2.Reboot = true
	if res := e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{Shell: &sh2}, Machine: "w", Operation: "op"}, &sink{}); res.Reboot {
		t.Error("reboot requested after a failure")
	}
}

func TestCleanupRemovesJobs(t *testing.T) {
	e := newEnv(t, nil)
	res := e.r.Run(context.Background(), provisioner.Task{Spec: shell("c", "echo x"), Machine: "w", Operation: "op"}, &sink{})
	if _, err := e.agent.Job(context.Background(), res.Jobs[0]); err != nil {
		t.Fatalf("the job disappeared before cleanup: %v", err)
	}
	e.r.Cleanup(context.Background(), res.Jobs)
	if _, err := e.agent.Job(context.Background(), res.Jobs[0]); err == nil {
		t.Error("job still there after cleanup")
	}
}

// An operation that failed or was lost can leave its job running in the guest.
// The next operation must follow that job, not start the same provisioner
// beside it.
func TestNewOperationFollowsAJobAnEarlierOneLeftRunning(t *testing.T) {
	e := newEnv(t, nil)
	task := provisioner.Task{Spec: shell("long", "echo begin\nwait g\necho end"), Machine: "web", Operation: "op1"}

	ctx, cancel := context.WithCancel(context.Background())
	r1 := &provisioner.Runner{Agent: e.agent, Shutdown: func() bool { return true }}
	first := &sink{}
	done := make(chan provisioner.Result)
	go func() { done <- r1.Run(ctx, task, first) }()
	for i := 0; i < 100 && !strings.Contains(first.text(provapi.StreamStdout), "begin"); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done

	task.Operation = "op2"
	second := &sink{}
	go func() { time.Sleep(100 * time.Millisecond); e.world.Open("g") }()
	res := e.r.Run(context.Background(), task, second)
	if res.Status != provapi.ProvSucceeded {
		t.Fatalf("%+v", res)
	}
	total := 0
	for _, n := range e.world.AllStarts() {
		total += n
	}
	if total != 1 {
		t.Errorf("the provisioner was started %d times: %v", total, e.world.AllStarts())
	}
	if got := second.text(provapi.StreamStdout); got != "begin\nend\n" {
		t.Errorf("the new operation saw %q", got)
	}
	if len(res.Jobs) != 1 || res.Jobs[0] != provisioner.JobID("op1", "web", "long", "") {
		t.Errorf("jobs to clean up: %v", res.Jobs)
	}
}

// What the agent reports about a job that couldn't run can quote a secret (a
// command line, an environment), so it is masked like the job's output.
func TestJobErrorsAreMasked(t *testing.T) {
	e := newEnv(t, nil)
	sh := provapi.NewShellProvisioner("leaky", "fail exec failed: TOKEN=hunter2-hunter2 not found")
	sh.Env, sh.SensitiveEnv = map[string]string{"TOKEN": "hunter2-hunter2"}, []string{"TOKEN"}
	res := e.r.Run(context.Background(), provisioner.Task{Spec: provapi.ProvisionerSpec{Shell: &sh}, Machine: "web", Operation: "op"}, &sink{})
	if res.Status != provapi.ProvFailed || res.Err == nil {
		t.Fatalf("%+v", res)
	}
	if strings.Contains(res.Err.Error(), "hunter2") || !strings.Contains(res.Err.Error(), "***") {
		t.Errorf("the error repeats the secret or lost its place: %q", res.Err)
	}
}
