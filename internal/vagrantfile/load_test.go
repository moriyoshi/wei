package vagrantfile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/mruby"
)

var update = flag.Bool("update", false, "rewrite the golden files (needs Ruby)")

// interpreters are the Rubies a corpus case must give the same result with.
var interpreters = []string{"host", "builtin-only"}

// needInterp skips a test that can't run with an interpreter here.
func needInterp(t *testing.T, interp string) {
	t.Helper()
	switch interp {
	case "host":
		needRuby(t)
	default:
		skipNoEngine(t)
	}
}

// needRuby skips a test that evaluates a real Vagrantfile.
func needRuby(t *testing.T) string {
	t.Helper()
	exe, err := exec.LookPath("ruby")
	if err != nil {
		t.Skip("no ruby in PATH: these tests evaluate Vagrantfiles with the host's Ruby; " +
			"run test/vagrantfile/run.sh to run them in containers")
	}
	return exe
}

type golden struct {
	Config *Config `json:"config,omitempty"`
	Error  *Error  `json:"error,omitempty"`
	Output string  `json:"output,omitempty"`
}

// copyTree copies a corpus case, so that it runs in a folder with spaces and
// non-ASCII characters.
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.Walk(from, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if info.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

var (
	reLabel = regexp.MustCompile(`:in [^"]*$`)
)

// normalise makes a result the same for every Ruby version and folder.
func normalise(g *golden, dir string) {
	fix := func(s string) string { return strings.ReplaceAll(s, dir, "$DIR") }
	if g.Error != nil {
		g.Error.File = fix(g.Error.File)
		g.Error.Message = fix(g.Error.Message)
		if g.Error.Kind == "syntax" {
			// The text of a syntax error differs for each Ruby (parse.y, Prism).
			g.Error.Message = "(depends on the Ruby version)"
		}
		for i, b := range g.Error.Backtrace {
			// The frame label also differs: `name' before Ruby 3.4, 'Class.name' after.
			g.Error.Backtrace[i] = reLabel.ReplaceAllString(fix(b), "")
		}
	}
	if g.Config != nil {
		for _, ps := range [][]Problem{g.Config.Problems, g.Config.Warnings} {
			for i := range ps {
				ps[i].File = fix(ps[i].File)
				ps[i].Message = fix(ps[i].Message)
			}
		}
	}
	g.Output = fix(g.Output)
}

func readLines(t *testing.T, file string) []string {
	b, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// runCase evaluates testdata/<name> in a folder with spaces and non-ASCII characters.
func runCase(t *testing.T, interp, name string, extraEnv ...string) (*golden, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "with spaces é ü 日本", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	copyTree(t, filepath.Join("testdata", name), dir)
	var out bytes.Buffer
	env := append(os.Environ(), "LANG=C.UTF-8", "LC_ALL=C.UTF-8")
	env = append(env, readLines(t, filepath.Join(dir, "env"))...)
	env = append(env, extraEnv...)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cfg, err := Load(ctx, Options{
		Path: filepath.Join(dir, "Vagrantfile"),
		Args: readLines(t, filepath.Join(dir, "args")),
		Out:  &out,
		Env:  env,

		Interpreter: interp,
	})
	g := &golden{Config: cfg, Output: out.String()}
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			t.Fatalf("%s: %v", name, err)
		}
		g.Error = e
	}
	normalise(g, dir)
	return g, dir
}

// marshal is the golden form; dir, the folder of the case, becomes $DIR
// everywhere, also in the options of provisioners.
func marshal(t *testing.T, g *golden, dir string) []byte {
	t.Helper()
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	q, _ := json.Marshal(dir)
	b = bytes.ReplaceAll(b, q[1:len(q)-1], []byte("$DIR"))
	return append(b, '\n')
}

func TestCorpus(t *testing.T) {
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "core" { // core: see TestCore
			continue
		}
		name := e.Name()
		for _, interp := range interpreters {
			t.Run(interp+"/"+name, func(t *testing.T) {
				needInterp(t, interp)
				if interp == "host" && strings.HasPrefix(name, "msg_") {
					// The wording of Ruby's own messages changes with its version; msg_ cases
					// are compared with the built-in Ruby only for the version of the golden file.
					if v := hostRubyVersion(t); !strings.HasPrefix(v, "3.4") {
						t.Skipf("the messages of Ruby %s are worded differently", v)
					}
				}
				if min, err := os.ReadFile(filepath.Join("testdata", name, "ruby-min")); err == nil && interp == "host" {
					// The Vagrantfile uses syntax of a newer Ruby (for example "def m = expr", 3.0).
					if v := hostRubyVersion(t); versionLess(v, strings.TrimSpace(string(min))) {
						t.Skipf("the Vagrantfile needs Ruby %s, this is %s", strings.TrimSpace(string(min)), v)
					}
				}
				if *update && interp != "host" {
					t.Skip("the golden files are made by the computer's Ruby")
				}
				g, dir := runCase(t, interp, name)
				if need, err := os.ReadFile(filepath.Join("testdata", name, "builtin-missing")); err == nil && interp != "host" {
					// The case is one that the built-in Ruby can't do; it must say so.
					if g.Error == nil || g.Error.Kind != "builtin" || !strings.Contains(g.Error.Message, strings.TrimSpace(string(need))) {
						t.Errorf("want an error that says the built-in Ruby lacks %q, got %+v", strings.TrimSpace(string(need)), g)
					}
					return
				}
				got := marshal(t, g, dir)
				file := filepath.Join("testdata", name, "golden.json")
				if *update {
					if err := os.WriteFile(file, got, 0o644); err != nil {
						t.Fatal(err)
					}
					return
				}
				want, err := os.ReadFile(file)
				if err != nil {
					t.Fatalf("%v (run with -update to create it)", err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
				}
			})
		}
	}
}

// The same Vagrantfile gives the same result whatever the locale is: a folder
// name with non-ASCII characters works with LANG=C too.
func TestLocaleC(t *testing.T) {
	for _, interp := range interpreters {
		t.Run(interp, func(t *testing.T) { testLocaleC(t, interp) })
	}
}

func testLocaleC(t *testing.T, interp string) {
	needInterp(t, interp)
	for _, name := range []string{"unicode_values", "file_dir", "heredocs"} {
		want, wdir := runCase(t, interp, name)
		got, gdir := runCase(t, interp, name, "LANG=C", "LC_ALL=C")
		if w, g := marshal(t, want, wdir), marshal(t, got, gdir); !bytes.Equal(g, w) {
			t.Errorf("%s: LANG=C changes the result:\n%s\nversus\n%s", name, g, w)
		}
	}
}

func TestCancel(t *testing.T) {
	needRuby(t)
	dir := t.TempDir()
	vf := filepath.Join(dir, "Vagrantfile")
	if err := os.WriteFile(vf, []byte("sleep 60\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Load(ctx, Options{Path: vf})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context's", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v to stop", d)
	}
}

// A process that the Vagrantfile leaves running must not keep Load waiting.
func TestBackgroundProcess(t *testing.T) {
	needRuby(t)
	dir := t.TempDir()
	vf := filepath.Join(dir, "Vagrantfile")
	src := "Process.detach(spawn('sleep', '30'))\nVagrant.configure('2') { |c| c.vm.box = 'x' }\n"
	if err := os.WriteFile(vf, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	cfg, err := Load(context.Background(), Options{Path: vf})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Machines[0].Box != "x" {
		t.Fatalf("box = %q", cfg.Machines[0].Box)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v", d)
	}
}

// A Vagrantfile can read its standard input when the caller gives one.
func TestStdin(t *testing.T) {
	needRuby(t)
	dir := t.TempDir()
	vf := filepath.Join(dir, "Vagrantfile")
	src := "name = $stdin.gets.to_s.strip\nVagrant.configure('2') { |c| c.vm.box = name }\n"
	if err := os.WriteFile(vf, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(context.Background(), Options{Path: vf, Stdin: strings.NewReader("from-stdin\n")})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Machines[0].Box != "from-stdin" {
		t.Fatalf("box = %q", cfg.Machines[0].Box)
	}
}

// Spot checks that don't depend on the golden files.
func TestSemantics(t *testing.T) {
	needRuby(t)
	g, _ := runCase(t, "host", "provisioner_order")
	if g.Config == nil {
		t.Fatal(g.Error)
	}
	var web, db []string
	for _, m := range g.Config.Machines {
		var names []string
		for _, p := range m.Provisioners {
			names = append(names, p.Options["inline"].(string))
		}
		switch m.Name {
		case "web":
			web = names
		case "db":
			db = names
		}
	}
	// Outside in: the outer ones (foo, baz) first, the machine's after; the
	// override of "named" moves it to the machine's turn.
	if got, want := strings.Join(web, "|"), "echo foo|echo baz|echo bar|echo OVERRIDDEN"; got != want {
		t.Errorf("web provisioners = %s, want %s", got, want)
	}
	if got, want := strings.Join(db, "|"), "echo foo|echo baz|echo SHORT FORM"; got != want {
		t.Errorf("db provisioners = %s, want %s", got, want)
	}
}

// A syntax error says where it is and what it is, in the words of the Ruby.
func TestSyntaxError(t *testing.T) {
	needRuby(t)
	dir := t.TempDir()
	vf := filepath.Join(dir, "Vagrantfile")
	src := "Vagrant.configure('2') do |config|\n  config.vm.box = 'x'\n  config.vm.hostname = = 'a'\n\n  [1].each do |i|\n  end\nend\n"
	if err := os.WriteFile(vf, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(context.Background(), Options{Path: vf})
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v", err)
	}
	t.Logf("%q", e.Message)
	if e.Kind != "syntax" || e.File != vf || e.Line != 3 {
		t.Errorf("error = %+v", e)
	}
	if e.Message == "" || strings.HasPrefix(e.Message, vf) {
		t.Errorf("message = %q", e.Message)
	}
	if len(e.Backtrace) != 0 {
		t.Errorf("backtrace = %v", e.Backtrace)
	}
}

// Problems and warnings are sorted by place, not by when they were found.
func TestOrderOfDiagnostics(t *testing.T) {
	needRuby(t)
	g, _ := runCase(t, "host", "typos")
	last := 0
	for _, p := range g.Config.Problems {
		if p.Line < last {
			t.Errorf("problem at line %d after line %d", p.Line, last)
		}
		last = p.Line
	}
}

// hostRubyVersion is the version of the computer's Ruby.
func hostRubyVersion(t *testing.T) string {
	t.Helper()
	exe := needRuby(t)
	out, err := exec.Command(exe, "-e", "print RUBY_VERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// skipNoEngine skips a test that needs the built-in Ruby when this build has none (the race
// detector builds). WEI_REQUIRE_BUILTIN=1 (make test-builtin, CI) turns the skip into
// a failure, so that the tests can't go unrun unnoticed.
func skipNoEngine(t *testing.T) {
	t.Helper()
	if mruby.Available {
		return
	}
	if os.Getenv("WEI_REQUIRE_BUILTIN") == "1" {
		t.Fatal("WEI_REQUIRE_BUILTIN=1, but this build has no built-in Ruby (race detector?)")
	}
	t.Skip("the built-in Ruby is not compiled into race-detector builds (see internal/mruby/engine_race.go)")
}

// versionLess says whether Ruby version a ("2.7.8") is older than b ("3.0").
func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pb); i++ {
		x, y := 0, 0
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		y, _ = strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	return false
}
