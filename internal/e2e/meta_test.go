package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

func repoRootDir(t *testing.T) string {
	t.Helper()
	d, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
		if p := filepath.Dir(d); p != d {
			d = p
			continue
		}
		t.Fatal("no go.mod above the test directory")
	}
}

// TestPredeclaredNamesInSync: the names the resolver accepts, the globals a
// run gets and the builtin table are one list.
func TestPredeclaredNamesInSync(t *testing.T) {
	tgt := newInproc(t)
	s := newSession(testConfig(t, tgt), &Scenario{Name: "x"})
	pre, err := s.predeclared()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range builtinDefs() {
		names = append(names, d.Name)
		if !predeclaredName(d.Name) {
			t.Errorf("builtin %s is not accepted by the resolver", d.Name)
		}
		if _, ok := pre[d.Name]; !ok {
			t.Errorf("builtin %s is not predeclared in a run", d.Name)
		}
		if d.Usage == "" || d.Doc == "" || d.Fn == nil {
			t.Errorf("builtin %s lacks usage, documentation or a function", d.Name)
		}
		if !strings.HasPrefix(d.Usage, d.Name+"(") {
			t.Errorf("usage of %s does not start with its name: %s", d.Name, d.Usage)
		}
		if d.Needs != "" && !contains(KnownCaps, d.Needs) {
			t.Errorf("builtin %s needs unknown capability %q", d.Name, d.Needs)
		}
	}
	for name := range pre {
		if !predeclaredName(name) {
			t.Errorf("a run predeclares %s but the resolver rejects it", name)
		}
	}
	if !sort.StringsAreSorted(names) {
		t.Error("the table is not sorted")
	}
	// A name that is not registered must not resolve.
	if predeclaredName("no_such_builtin") {
		t.Error("an unregistered name resolves")
	}
}

func TestBuiltinsAreDocumented(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join(repoRootDir(t), ".agents", "docs", "testing.md"))
	if err != nil {
		t.Fatal(err)
	}
	block, ok := DocsBlock(string(doc))
	if !ok {
		t.Fatal(".agents/docs/testing.md has no generated builtins block")
	}
	if want := strings.TrimSpace(BuiltinsMarkdown()); block != want {
		t.Errorf("the builtins reference in .agents/docs/testing.md is out of date: run `make e2e-docs`")
	}
}

// TestAllScenariosCheck is `make e2e-check` run by go test: every scenario in
// the repository parses, resolves and declares itself, and none uses a
// capability it did not declare.
func TestAllScenariosCheck(t *testing.T) {
	dir := filepath.Join(repoRootDir(t), "e2e", "scenarios")
	files, err := Discover([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 10 {
		t.Fatalf("only %d scenarios in %s", len(files), dir)
	}
	all, errs := CheckAll(files)
	for _, e := range errs {
		t.Error(e)
	}
	// Every scenario is meant for at least one target, and only for known ones.
	var forFake int
	for _, sc := range all {
		if contains(sc.Meta.Targets, "fake") {
			forFake++
		}
	}
	if forFake == 0 {
		t.Error("no scenario is meant for the fake target")
	}
}

func TestLoadRefusesWhatItCannotRead(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"no describe":      {"targets(\"fake\")\n", "no describe"},
		"no targets":       {"describe(\"x\")\n", "no targets"},
		"unknown target":   {"describe(\"x\")\ntargets(\"moon\")\n", "unknown target"},
		"unknown cap":      {"describe(\"x\")\ntargets(\"podman\")\nrequires(\"magic\")\n", "unknown capability"},
		"undefined name":   {"describe(\"x\")\ntargets(\"fake\")\nuppp(\"a\")\n", "undefined: uppp"},
		"syntax":           {"describe(\"x\"\n", ""},
		"meta not literal": {"s = \"fake\"\ndescribe(\"x\")\ntargets(s)\n", "string literals"},
		"meta in a branch": {"describe(\"x\")\ntargets(\"fake\")\nif True:\n    requires(\"vm\")\n", "top-level statement"},
		"needs undeclared": {"describe(\"x\")\ntargets(\"podman\")\nincus(\"list\")\n", "add requires(\"incus\")"},
		"fake needs incus": {"describe(\"x\")\ntargets(\"fake\")\nrequires(\"incus\")\n", "skipped on every run"},
		"load outside":     {"describe(\"x\")\ntargets(\"fake\")\nload(\"../x.star\", \"y\")\n", "leaves the scenarios directory"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "s.star")
			if err := os.WriteFile(p, []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Load(p)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q lacks %q", err, tc.want)
			}
		})
	}
}

// TestCheckResolves: --check must catch a misspelt name, which a parse-only
// check lets through to fail in the middle of a run.
func TestCheckResolves(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "typo.star")
	os.WriteFile(p, []byte("describe(\"x\")\ntargets(\"fake\")\nif False:\n    assert_equal(1, 1)\n"), 0o644)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "assert_equal") {
		t.Errorf("a misspelt builtin in a branch that never runs must still fail the check: %v", err)
	}
}

// TestE2EIsNotLinkedIntoTheProduct: the harness and Starlark must not reach
// the daemon or the guest agent.
func TestE2EIsNotLinkedIntoTheProduct(t *testing.T) {
	root := repoRootDir(t)
	goBin := filepath.Join(runtime.GOROOT(), "bin", "go") //nolint:staticcheck // SA1019: the go tool that built this test, with no PATH lookup
	for _, pkg := range []string{"./cmd/weid", "./cmd/wei-agent"} {
		cmd := exec.Command(goBin, "list", "-deps", pkg)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list -deps %s: %v\n%s", pkg, err, out)
		}
		for _, dep := range strings.Fields(string(out)) {
			if strings.HasPrefix(dep, "github.com/moriyoshi/wei/internal/e2e") || strings.HasPrefix(dep, "github.com/moriyoshi/wei/cmd/wei-e2e") || strings.HasPrefix(dep, "go.starlark.net") {
				t.Errorf("%s depends on %s", pkg, dep)
			}
		}
	}
}

// TestRealFakeDaemon runs the fake target with the real daemon built with
// the fakeengine tag (the shipped one has no fake engine), including a kill and a restart, and checks that
// teardown leaves no process and no directory.
func TestRealFakeDaemon(t *testing.T) {
	root := repoRootDir(t)
	bin := filepath.Join(t.TempDir(), "weid-fake")
	goBin := filepath.Join(runtime.GOROOT(), "bin", "go") //nolint:staticcheck // SA1019: the go tool that built this test, with no PATH lookup
	build := exec.Command(goBin, "build", "-tags", "fakeengine", "-o", bin, "./cmd/weid")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the daemon (is the agent built? make agent): %v\n%s", err, out)
	}
	tgt := NewFake(FakeOptions{Daemon: bin, StepDelay: 5 * time.Millisecond})
	ctx := context.Background()
	for _, c := range tgt.Preflight(ctx) {
		if !c.OK {
			t.Fatalf("preflight %s: %s", c.Name, c.Detail)
		}
	}
	if err := tgt.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	sock := tgt.Socket()
	sc := scenarioFile(t, "real", `describe("real")
targets("fake")
requires("daemon-control")
env = env_put([{"name": "a", "box": "images:debian/13/cloud"}])
up(env["name"])
pid = daemon_pid()
daemon_kill()
assert_ne(daemon_pid(), pid)
assert_eq(len(envs()), 0, "the fake keeps nothing across a kill")
assert_contains(daemon_log(), "starting")
`)
	cfg := testConfig(t, nil)
	cfg.Target = tgt
	res := RunScenario(ctx, cfg, sc)
	if res.Status != Pass {
		t.Fatalf("%s: %s\n%s", res.Status, res.Reason, res.Detail)
	}
	pid, _ := tgt.DaemonPID(ctx)
	if err := tgt.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sock); err == nil {
		t.Error("the socket is still there after teardown")
	}
	if _, err := os.Stat(filepath.Dir(sock)); err == nil {
		t.Error("the temporary directory is still there after teardown")
	}
	if err := exec.Command("kill", "-0", itoa(pid)).Run(); err == nil {
		t.Errorf("the daemon (pid %d) still runs after teardown", pid)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestCheckFormatFindsWhatTheInterpreterWouldRefuse(t *testing.T) {
	src := func(s string) *syntax.BinaryExpr {
		e, err := syntax.LegacyFileOptions().ParseExpr("x.star", s, 0)
		if err != nil {
			t.Fatal(err)
		}
		return e.(*syntax.BinaryExpr)
	}
	for format, wantErr := range map[string]bool{
		`"%s and %d" % (a, b)`: false,
		`"%s: %r" % (a, b)`:    false,
		`"100%% of %s" % (a,)`: false,
		`"%(a)s %(b)d" % d`:    false,
		`"%f" % x`:             false,
		`"%.1f" % x`:           true,
		`"%-12s" % x`:          true,
		`"%5d" % x`:            true,
		`"%0.0f" % x`:          true,
		`"%s %s" % (a,)`:       true,
		`"%s" % (a, b)`:        true,
		`"100%" % x`:           true,
		`"%(a" % d`:            true,
		`"%y" % x`:             true,
		`"%s %s" % pair`:       false, // a name may hold a tuple: only the interpreter knows
		`"%s%%" % ("a" + "b")`: false,
	} {
		b := src(format)
		err := checkFormat(b.X.(*syntax.Literal).Value.(string), b.Y)
		if (err != nil) != wantErr {
			t.Errorf("%s: error %v, want error %v", format, err, wantErr)
		}
	}
}

// The check that chain_desktop makes of how far a block may move when the page scales the picture, run in the
// interpreter with the numbers of a run that failed on its first, fixed tolerance (red 95,140,119,50 then 97,136,121,52),
// and with a block that did move for real.
func TestChainDesktopScalingTolerance(t *testing.T) {
	root := repoRootDir(t)
	b, err := os.ReadFile(filepath.Join(root, "e2e", "scenarios", "chain_desktop.star"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	i, j := strings.Index(text, "s0, s1 ="), strings.Index(text, "click_center(\"green\")")
	if i < 0 || j < i {
		t.Fatal("chain_desktop.star no longer has the tolerance check this test runs")
	}
	check := text[i:j]
	run := func(red2 string) error {
		prelude := `
info0 = {"width": 1920, "height": 1080, "box": {"width": 960, "height": 540}}
info = {"width": 1920, "height": 1080, "box": {"width": 490, "height": 276}}
b = {"red": {"x": 95, "y": 140, "w": 119, "h": 50}}
b2 = {"red": ` + red2 + `}
def assert_true(ok, msg):
    if not ok:
        fail(msg)
`
		_, err := starlark.ExecFileOptions(fileOptions, &starlark.Thread{Name: "t"}, "check.star", prelude+check, starlark.StringDict{})
		return err
	}
	if err := run(`{"x": 97, "y": 136, "w": 121, "h": 52}`); err != nil {
		t.Errorf("the failed run's numbers are within the picture's grain: %v", err)
	}
	if err := run(`{"x": 107, "y": 140, "w": 119, "h": 50}`); err == nil {
		t.Error("a block that moved 12 guest pixels was accepted")
	}
	if err := run(`{"x": 95, "y": 140, "w": 160, "h": 50}`); err == nil {
		t.Error("a block that grew by 41 guest pixels was accepted")
	}
}
