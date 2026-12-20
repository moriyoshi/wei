package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

func envNames(t *testing.T, tgt *inproc) []string {
	t.Helper()
	envs, err := client.NewUnix(tgt.sock).ListEnvironments(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range envs {
		out = append(out, string(e.Name))
	}
	return out
}

func TestScenarioPasses(t *testing.T) {
	tgt := newInproc(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lib.star"), []byte(`def machine(name):
    return {"name": name, "box": "images:debian/13/cloud"}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	sc := scenarioIn(t, dir, "ok", `
load("lib.star", "machine")
env = env_put([machine("a")])
r = up(env["name"])
assert_true(r["ok"])
assert_eq(status(env["name"], "a")["state"], "running")
`)
	res := runScenario(t, tgt, testConfig(t, tgt), sc)
	if res.Status != Pass {
		t.Fatalf("%s: %s\n%s", res.Status, res.Reason, res.Detail)
	}
	if got := envNames(t, tgt); len(got) != 0 {
		t.Errorf("the environment was left: %v", got)
	}
}

func TestFailureReportsLineRequestAndDaemonLog(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "bad", `
env = env_put([{"name": "a", "box": "images:debian/13/cloud"}])
up(env["name"], machines = ["nosuch"])
`)
	cfg := testConfig(t, tgt)
	res := runScenario(t, tgt, cfg, sc)
	if res.Status != Fail {
		t.Fatalf("status %s", res.Status)
	}
	for _, want := range []string{"bad.star:5", "up()", "POST /wei/1.0/environments/", "404", "nosuch"} {
		if !strings.Contains(res.Detail, want) {
			t.Errorf("the failure report lacks %q:\n%s", want, res.Detail)
		}
	}
	// The scenario's own log file carries the daemon log slice.
	b, err := os.ReadFile(res.LogFile)
	if err != nil || !strings.Contains(string(b), "--- daemon log since the scenario began") {
		t.Errorf("scenario log: %v\n%s", err, b)
	}
}

func TestCleanupAfterFailure(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "failing", `
env = env_put([{"name": "a", "box": "images:debian/13/cloud"}])
up(env["name"])
fail("on purpose, with a running machine")
`)
	res := runScenario(t, tgt, testConfig(t, tgt), sc)
	if res.Status != Fail || !strings.Contains(res.Reason, "on purpose") {
		t.Fatalf("%s: %s", res.Status, res.Reason)
	}
	if got := envNames(t, tgt); len(got) != 0 {
		t.Errorf("a failed scenario left environments behind: %v", got)
	}
	if len(res.Leaks) != 0 {
		t.Errorf("leaks reported although cleanup removed everything: %v", res.Leaks)
	}
}

func TestCleanupAfterTimeoutAndChildrenKilled(t *testing.T) {
	tgt := newInproc(t)
	marker := "59.137"
	sc := scenarioFile(t, "slow", `
env = env_put([{"name": "a", "box": "images:debian/13/cloud"}])
up(env["name"])
sh("sleep `+marker+` & sleep `+marker+`", timeout = 120)
`)
	cfg := testConfig(t, tgt)
	cfg.Timeout = 700 * time.Millisecond
	start := time.Now()
	res := runScenario(t, tgt, cfg, sc)
	if res.Status != Fail || !strings.Contains(res.Reason, "timed out") {
		t.Fatalf("%s: %s", res.Status, res.Reason)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("the timeout took %s to take effect", d)
	}
	if got := envNames(t, tgt); len(got) != 0 {
		t.Errorf("a timed-out scenario left environments behind: %v", got)
	}
	time.Sleep(200 * time.Millisecond)
	if out, _ := exec.Command("pgrep", "-f", "sleep "+marker).Output(); len(out) != 0 {
		t.Errorf("the scenario's child processes survived the timeout: %s", out)
	}
}

func TestLeakIsAFailure(t *testing.T) {
	tgt := newInproc(t)
	// The environment is made behind the harness's back, so it is nobody's to remove.
	sc := scenarioFile(t, "leaky", `
body = {"project_path": "/tmp", "owner": {"uid": 1, "gid": 1}, "machines": [{"name": "a", "box": "images:debian/13/cloud"}]}
r = api_request("PUT", "/environments/e2e-leaked-by-test", body = body)
assert_eq(r["status"], 200)
`)
	res := runScenario(t, tgt, testConfig(t, tgt), sc)
	if res.Status != Fail {
		t.Fatalf("a leak must fail the scenario, got %s", res.Status)
	}
	if len(res.Leaks) != 1 || !strings.Contains(res.Leaks[0], "environment e2e-leaked-by-test") {
		t.Errorf("leaks: %v", res.Leaks)
	}
}

func TestDeletingWhatTheScenarioDidNotMakeIsAFailure(t *testing.T) {
	tgt := newInproc(t)
	if err := tgt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := client.NewUnix(tgt.sock)
	// An environment that exists before the scenario, as another user's would.
	if _, err := c.PutEnvironment(context.Background(), "someone-elses", specOf(t)); err != nil {
		t.Fatal(err)
	}
	sc := scenarioFile(t, "vandal", `api_request("DELETE", "/environments/someone-elses")`)
	res := RunScenario(context.Background(), testConfig(t, tgt), sc)
	if res.Status != Fail || !strings.Contains(strings.Join(res.Leaks, "\n"), "removed, although it was not made by the scenario: environment someone-elses") {
		t.Errorf("%s %v", res.Status, res.Leaks)
	}
}

func TestPortLeak(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "portleak", `
p = free_port()
sh("python3 -c 'import socket,time; s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR,1); s.bind((\"127.0.0.1\", %d)); s.listen(); open(\"/dev/null\"); time.sleep(3)' >/dev/null 2>&1 &" % p)
sleep(0.5)
`)
	res := runScenario(t, tgt, testConfig(t, tgt), sc)
	if res.Status != Fail || !strings.Contains(strings.Join(res.Leaks, "\n"), "listening port") {
		t.Errorf("%s %v", res.Status, res.Leaks)
	}
	time.Sleep(3500 * time.Millisecond) // let the helper process end
}

func TestSkipAccounting(t *testing.T) {
	tgt := newInproc(t)
	dir := t.TempDir()
	scenarioIn(t, dir, "a_passes", `pass_ = 1`)
	scenarioIn(t, dir, "b_runtime_skip", `skip("only when the moon is full")`)
	// A scenario meant for another target is left out, and is not a skip.
	scenarioIn(t, dir, "d_other_target", "describe(\"elsewhere\")\ntargets(\"host\")\nrequires(\"incus\")\n")
	files, _ := Discover([]string{dir})
	all, errs := CheckAll(files)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := tgt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A capability the target lacks, on a scenario that is meant for it: fake-only scenarios may not
	// require what fake lacks (checked at load time), so test the skip path with a podman-kind target.
	tgt.kinds = []string{"fake", "podman"}
	vm := scenarioIn(t, dir, "e_needs_vm", "describe(\"needs a vm\")\ntargets(\"podman\")\nrequires(\"vm\")\nfail(\"must not run\")\n")
	all = append(all, vm)

	rep := RunSuite(context.Background(), testConfig(t, tgt), all, SuiteOptions{})
	pass, fail, skip, notrun := rep.Counts()
	if pass != 1 || fail != 0 || skip != 2 || notrun != 1 {
		for _, r := range rep.Results {
			t.Logf("%s %s %s", r.Scenario, r.Status, r.Reason)
		}
		t.Fatalf("pass %d fail %d skip %d notrun %d", pass, fail, skip, notrun)
	}
	if !rep.OK() {
		t.Error("skips alone do not fail a run without --require-no-skip")
	}
	for _, r := range rep.Results {
		switch r.Scenario {
		case "e_needs_vm":
			if r.Status != Skip || len(r.SkipCaps) != 1 || r.SkipCaps[0] != "vm" || !strings.Contains(r.Reason, "vm") {
				t.Errorf("a missing capability skips with the reason: %+v", r)
			}
		case "b_runtime_skip":
			if r.Status != Skip || r.Reason != "only when the moon is full" {
				t.Errorf("skip(): %+v", r)
			}
		}
	}

	// --require-no-skip turns every skip into a failure of the run ...
	rep = RunSuite(context.Background(), testConfig(t, tgt), all, SuiteOptions{RequireNoSkip: true})
	if rep.OK() || len(rep.Violations) != 2 {
		t.Errorf("require-no-skip: ok=%v violations=%v", rep.OK(), rep.Violations)
	}
	// ... or only those caused by the named capabilities.
	rep = RunSuite(context.Background(), testConfig(t, tgt), all, SuiteOptions{RequireNoSkip: true, RequireNoSkipOn: []string{"vm"}})
	if rep.OK() || len(rep.Violations) != 1 || !strings.Contains(rep.Violations[0], "e_needs_vm") {
		t.Errorf("require-no-skip=vm: ok=%v violations=%v", rep.OK(), rep.Violations)
	}
	rep = RunSuite(context.Background(), testConfig(t, tgt), all, SuiteOptions{RequireNoSkip: true, RequireNoSkipOn: []string{"btrfs"}})
	if !rep.OK() {
		t.Errorf("require-no-skip=btrfs must ignore a vm skip: %v", rep.Violations)
	}
}

func TestExpectFail(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "expect", `
r = up("no-such-env", expect_fail = 404)
assert_eq(r["failed"], True)
assert_eq(r["http_status"], 404)
up("no-such-env", expect_fail = "no environment named")
`)
	if res := runScenario(t, tgt, testConfig(t, tgt), sc); res.Status != Pass {
		t.Fatalf("%s: %s\n%s", res.Status, res.Reason, res.Detail)
	}
	for name, body := range map[string]string{
		"wrong_status": `up("no-such-env", expect_fail = 409)`,
		"wrong_text":   `up("no-such-env", expect_fail = "something else")`,
		"did_not_fail": `server(expect_fail = True)`,
	} {
		tgt2 := newInproc(t)
		res := runScenario(t, tgt2, testConfig(t, tgt2), scenarioFile(t, name, body))
		if res.Status != Fail {
			t.Errorf("%s: expect_fail that is not met must fail the scenario, got %s", name, res.Status)
		}
	}
}

func TestDaemonRestartBuiltins(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "restart", `describe("restart")
targets("fake")
requires("daemon-control")
pid = daemon_pid()
daemon_restart()
assert_ne(daemon_pid(), pid)
daemon_kill()
assert_contains(daemon_log(), "daemon started")
assert_eq(server()["version"] != "", True)
`)
	if res := runScenario(t, tgt, testConfig(t, tgt), sc); res.Status != Pass {
		t.Fatalf("%s: %s\n%s", res.Status, res.Reason, res.Detail)
	}
}

func TestSandboxedFiles(t *testing.T) {
	tgt := newInproc(t)
	outside := filepath.Join(t.TempDir(), "precious")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	sc := scenarioFile(t, "files", `
d = temp_dir("x")
write_file(d + "/a/b.txt", "hello")
assert_eq(read_file(d + "/a/b.txt"), "hello")
remove_all(d + "/a")
write_file("`+outside+`", "overwritten", expect_fail = "outside every temp_dir")
remove_all("`+outside+`", expect_fail = "outside every temp_dir")
remove_all("/", expect_fail = True)
`)
	cfg := testConfig(t, tgt)
	res := runScenario(t, tgt, cfg, sc)
	if res.Status != Pass {
		t.Fatalf("%s: %s\n%s", res.Status, res.Reason, res.Detail)
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Errorf("a file outside the sandbox was touched: %q", b)
	}
	// And the scenario's directory is gone.
	left, _ := filepath.Glob(filepath.Join(tempBase(), tempDirPrefix+"x-*"))
	if len(left) != 0 {
		t.Errorf("temp_dir left behind: %v", left)
	}
}

func TestTimeoutDoesNotHangOnBuiltinsThatBlock(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "block", `sleep(60)`)
	cfg := testConfig(t, tgt)
	cfg.Timeout = 300 * time.Millisecond
	start := time.Now()
	res := runScenario(t, tgt, cfg, sc)
	if res.Status != Fail || !strings.Contains(res.Reason, "timed out") || time.Since(start) > 10*time.Second {
		t.Errorf("%s %q after %s", res.Status, res.Reason, time.Since(start))
	}
}

func TestRepeatAndFilter(t *testing.T) {
	tgt := newInproc(t)
	dir := t.TempDir()
	scenarioIn(t, dir, "alpha", `x = 1`)
	scenarioIn(t, dir, "beta", `x = 2`)
	files, _ := Discover([]string{dir})
	all, errs := CheckAll(files)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	got, err := Select(all, []string{"alp"})
	if err != nil || len(got) != 1 || got[0].Name != "alpha" {
		t.Fatalf("select: %v %v", got, err)
	}
	if _, err := Select(all, []string{"nothing-like-it"}); err == nil {
		t.Error("a filter that matches nothing must be an error, not an empty green run")
	}
	if err := tgt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	rep := RunSuite(context.Background(), testConfig(t, tgt), got, SuiteOptions{Repeat: 3})
	if p, _, _, _ := rep.Counts(); p != 3 {
		t.Errorf("repeat 3 should run 3 times, passed %d", p)
	}
}

func TestReports(t *testing.T) {
	tgt := newInproc(t)
	dir := t.TempDir()
	scenarioIn(t, dir, "good", `x = 1`)
	scenarioIn(t, dir, "bad", `fail("nope")`)
	scenarioIn(t, dir, "skipped", `skip("later")`)
	files, _ := Discover([]string{dir})
	all, _ := CheckAll(files)
	if err := tgt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	rep := RunSuite(context.Background(), testConfig(t, tgt), all, SuiteOptions{})
	out := t.TempDir()
	if err := rep.WriteReports(out); err != nil {
		t.Fatal(err)
	}
	x, _ := os.ReadFile(filepath.Join(out, "junit.xml"))
	for _, want := range []string{`tests="3"`, `failures="1"`, `skipped="1"`, "<failure", "<skipped"} {
		if !strings.Contains(string(x), want) {
			t.Errorf("junit.xml lacks %s:\n%s", want, x)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "report.json")); err != nil {
		t.Error(err)
	}
}

func specOf(t *testing.T) api.EnvironmentSpec {
	t.Helper()
	m := api.NewMachineSpec("a", "images:debian/13/cloud")
	return api.EnvironmentSpec{ProjectPath: "/tmp", Owner: api.Owner{UID: 1, GID: 1}, Machines: []api.MachineSpec{m}}
}

// stubIncus is an in-process target that pretends to have an Incus: what
// "incus query" would print is canned.
type stubIncus struct {
	*inproc
	reply string
	ran   []string
}

func (s *stubIncus) IncusSocket() string { return "/stub" }
func (s *stubIncus) RunHost(ctx context.Context, script string) (HostResult, error) {
	s.ran = append(s.ran, script)
	return HostResult{Output: s.reply}, nil
}

func TestTransients(t *testing.T) {
	stub := &stubIncus{inproc: newInproc(t), reply: `[
 {"name":"clean","config":{"user.wei.env":"e"},"snapshots":[{"name":"clean/keep"}]},
 {"name":"marked","config":{"user.wei.paused":"op1"},"snapshots":[]},
 {"name":"leftover","config":{},"snapshots":[{"name":"leftover/provision-tmp-abc123"},{"name":"leftover/s1"}]}]`}
	got, err := Transients(context.Background(), stub)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"instance leftover: temporary snapshot provision-tmp-abc123",
		"instance marked: pause mark user.wei.paused=op1",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q\nwant %q", got, want)
	}
	// A target with no Incus has nothing to look at.
	if got, err := Transients(context.Background(), newInproc(t)); err != nil || got != nil {
		t.Errorf("no Incus: %v %v", got, err)
	}
}

// TestEarlyCleanupRunsBeforeEnvironmentsAreRemoved: a scenario that breaks
// something on purpose mends it before the daemon is asked to clean up.
func TestEarlyCleanupRunsBeforeEnvironmentsAreRemoved(t *testing.T) {
	tgt := newInproc(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "order")
	sc := scenarioFile(t, "order", `
env = env_put([{"name": "a", "box": "images:debian/13/cloud"}])
up(env["name"])
on_cleanup("echo late >> `+log+`")
on_cleanup("echo early >> `+log+`", early = True)
`)
	if res := runScenario(t, tgt, testConfig(t, tgt), sc); res.Status != Pass {
		t.Fatalf("%s: %s", res.Status, res.Reason)
	}
	b, _ := os.ReadFile(log)
	if string(b) != "early\nlate\n" {
		t.Errorf("cleanup order %q", b)
	}
}

// TestUniqueNamesDifferForScenariosThatStartAlike: env_snapshot_same_moment
// and env_snapshot_suspended_machine were both "env-snapshot-s".
func TestUniqueNamesDifferForScenariosThatStartAlike(t *testing.T) {
	a := newSession(testConfig(t, newInproc(t)), &Scenario{Name: "env_snapshot_same_moment"})
	b := newSession(testConfig(t, newInproc(t)), &Scenario{Name: "env_snapshot_suspended_machine"})
	na, nb := a.uniqueName("x"), b.uniqueName("x")
	if na == nb {
		t.Errorf("both are %s", na)
	}
	if len(na) > 40 {
		t.Errorf("%s is longer than it needs to be", na)
	}
}

// TestDaemonStopStart: the daemon is not answering between the two, and the
// harness repairs a scenario that forgot to start it.
func TestDaemonStopStart(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "stopped", `describe("stop")
targets("fake")
requires("daemon-control")
took = daemon_stop()
assert_true(took < 10)
server(expect_fail = True)
daemon_start()
assert_true(server()["version"] != "")
daemon_stop()
`)
	res := runScenario(t, tgt, testConfig(t, tgt), sc)
	if res.Status != Pass {
		t.Fatalf("%s: %s\n%s", res.Status, res.Reason, res.Detail)
	}
	if _, err := client.NewUnix(tgt.sock).Server(context.Background()); err != nil {
		t.Errorf("a scenario that ended with the daemon stopped was not repaired: %v", err)
	}
}

// A command that is cut short (the scenario's timeout) leaves an environment
// the builtins never saw, and an operation running on it. Both are the
// scenario's: removed with it, so that they do not show up in the next
// scenario's leak check (rpm_opensuse timing out spoiled rpm_rocky10). What
// proves them the scenario's is the run's id in the name, or a project folder
// that the run made.
func TestAnEnvironmentThatNoBuiltinTrackedIsRemovedWithAFailedScenario(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "stray", `
dir = temp_dir("proj")
def make(name, path):
    r = api_request("PUT", "/environments/" + name, body = {"project_path": path, "owner": {"uid": 1000, "gid": 1000}, "machines": [{"name": "m", "box": "images:debian/13/cloud"}]})
    assert_eq(r["status"], 200, r["body"])
    r = api_request("POST", "/environments/" + name + "/:up", body = {"provision": "never"})
    assert_true(r["status"] < 300, r["body"])
make("e2e-t1-by-name", "/p")
make("by-folder", dir)
fail("the scenario fails with environments and their operations left")
`)
	cfg := testConfig(t, tgt)
	res := runScenario(t, tgt, cfg, sc)
	if res.Status != Fail || !strings.Contains(res.Detail, "the scenario fails") {
		t.Fatalf("%s %s\n%s", res.Status, res.Reason, res.Detail)
	}
	if strings.Contains(res.Detail, "left behind") || strings.Contains(res.Detail, "could not clean up") || len(res.Leaks) > 0 {
		t.Fatalf("what the failed scenario left was not removed:\n%s\n%v", res.Detail, res.Leaks)
	}
}

// What appears during a failing scenario and is not provably its own may be
// somebody else's (--target host runs where people work too): it stays, with
// its operation running, and is reported as left behind.
func TestAForeignEnvironmentThatAppearsDuringAFailingScenarioStays(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "foreign", `
r = api_request("PUT", "/environments/somebody-elses", body = {"project_path": "/home/somebody/project", "owner": {"uid": 1000, "gid": 1000}, "machines": [{"name": "m", "box": "images:debian/13/cloud"}]})
assert_eq(r["status"], 200, r["body"])
r = api_request("POST", "/environments/somebody-elses/:up", body = {"provision": "never"})
assert_true(r["status"] < 300, r["body"])
fail("the scenario fails while somebody else works")
`)
	res := runScenario(t, tgt, testConfig(t, tgt), sc)
	if res.Status != Fail || !strings.Contains(strings.Join(res.Leaks, "\n"), "left behind: environment somebody-elses") {
		t.Fatalf("%s\n%s\n%v", res.Status, res.Detail, res.Leaks)
	}
	c := client.NewUnix(tgt.sock)
	ctx := context.Background()
	if _, err := c.GetEnvironment(ctx, "somebody-elses"); err != nil {
		t.Fatalf("the foreign environment was removed: %v", err)
	}
	ops, err := c.ListOperations(ctx, "somebody-elses", 10)
	if err != nil || len(ops) == 0 {
		t.Fatalf("%v %v", ops, err)
	}
	for _, o := range ops {
		if o.Status == api.OpCancelled {
			t.Errorf("the foreign operation %s was cancelled", o.ID)
		}
	}
}
