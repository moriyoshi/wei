package vagrantfile

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests are about the choice between the built-in Ruby and the computer's, and about the
// limits of the built-in one. They don't need a Ruby: a fake `ruby` in PATH stands for the
// computer's.

func needBuiltin(t *testing.T) {
	t.Helper()
	skipNoEngine(t)
}

// fakeHostRuby puts a `ruby` that writes marker and answers with box "from-host" first in PATH,
// and returns the marker's path.
func fakeHostRuby(t *testing.T) (marker string) {
	t.Helper()
	dir := t.TempDir()
	marker = filepath.Join(dir, "ran")
	script := "#!/bin/sh\ntouch '" + marker + "'\necho 'host ruby output'\n" +
		`echo '{"ok":true,"config":{"machines":[{"name":"default","autostart":true,"box":"from-host"}]}}' >&3` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "ruby"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return marker
}

// noHostRuby makes sure that there is no ruby in PATH.
func noHostRuby(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	for _, n := range []string{"sh", "true", "sleep", "echo"} {
		if exe, err := exec.LookPath(n); err == nil {
			if err := os.Symlink(exe, filepath.Join(dir, n)); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("PATH", dir)
}

func writeVF(t *testing.T, src string) string {
	t.Helper()
	vf := filepath.Join(t.TempDir(), "Vagrantfile")
	if err := os.WriteFile(vf, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return vf
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

const needsMore = "Marshal.dump(1)\n" // not in the built-in Ruby: a reason to use the computer's

func TestBuiltinRuns(t *testing.T) {
	needBuiltin(t)
	noHostRuby(t)
	vf := writeVF(t, "puts 'hello'\nVagrant.configure('2') { |c| c.vm.box = 'b' }\n")
	var out bytes.Buffer
	cfg, err := Load(context.Background(), Options{Path: vf, Out: &out, Interpreter: "builtin"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Machines[0].Box != "b" || out.String() != "hello\n" {
		t.Fatalf("box %q, output %q", cfg.Machines[0].Box, out.String())
	}
}

func TestFallsBackToHostRuby(t *testing.T) {
	needBuiltin(t)
	marker := fakeHostRuby(t)
	vf := writeVF(t, "puts 'held back'\n"+needsMore+"Vagrant.configure('2') { |c| c.vm.box = 'from-builtin' }\n")
	var out bytes.Buffer
	cfg, err := Load(context.Background(), Options{Path: vf, Out: &out, Interpreter: "builtin"})
	if err != nil {
		t.Fatal(err)
	}
	if !exists(marker) || cfg.Machines[0].Box != "from-host" {
		t.Fatalf("the computer's Ruby did not run: box %q", cfg.Machines[0].Box)
	}
	// What the built-in Ruby printed before it gave up is not shown: the other Ruby prints it again.
	if strings.Contains(out.String(), "held back") || strings.Count(out.String(), "host ruby output") != 1 {
		t.Errorf("output = %q", out.String())
	}
}

func TestBuiltinOnlyDoesNotFallBack(t *testing.T) {
	needBuiltin(t)
	marker := fakeHostRuby(t)
	vf := writeVF(t, needsMore)
	_, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
	var e *Error
	if !errors.As(err, &e) || e.Kind != "builtin" || !strings.Contains(e.Message, "Marshal") {
		t.Fatalf("err = %v", err)
	}
	if exists(marker) {
		t.Error("the computer's Ruby ran")
	}
}

func TestMissingWithoutHostRuby(t *testing.T) {
	needBuiltin(t)
	noHostRuby(t)
	vf := writeVF(t, "puts 'before'\n"+needsMore)
	var out bytes.Buffer
	_, err := Load(context.Background(), Options{Path: vf, Out: &out, Interpreter: "builtin"})
	var e *Error
	if !errors.As(err, &e) || e.Kind != "builtin" {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"Marshal", "Install Ruby", EnvInterpreter + "=host"} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("message %q lacks %q", e.Message, want)
		}
	}
	if out.String() != "before\n" {
		t.Errorf("the output before the error is %q", out.String())
	}
}

// After the Vagrantfile has done something that can't be done twice, the computer's Ruby doesn't
// start over: the error says what is missing and how to use the computer's Ruby.
func TestNoFallbackAfterSideEffect(t *testing.T) {
	needBuiltin(t)
	tmp := filepath.Join(t.TempDir(), "made")
	cases := map[string]struct {
		src   string
		stdin string
	}{
		"command":    {"system('true')\n" + needsMore, ""},
		"backticks":  {"`true`\n" + needsMore, ""},
		"file write": {"File.write(" + quote(tmp) + ", 'x')\n" + needsMore, ""},
		"mkdir":      {"Dir.mkdir(" + quote(tmp+"d") + ")\n" + needsMore, ""},
		"stdin":      {"$stdin.gets\n" + needsMore, "line\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			marker := fakeHostRuby(t)
			vf := writeVF(t, "puts 'shown'\n"+c.src)
			var out bytes.Buffer
			_, err := Load(context.Background(), Options{Path: vf, Out: &out, Interpreter: "builtin", Stdin: strings.NewReader(c.stdin)})
			var e *Error
			if !errors.As(err, &e) || e.Kind != "builtin" {
				t.Fatalf("err = %v", err)
			}
			if !strings.Contains(e.Message, "can't be started again") || !strings.Contains(e.Message, EnvInterpreter+"=host") {
				t.Errorf("message = %q", e.Message)
			}
			if exists(marker) {
				t.Error("the computer's Ruby ran after a side effect")
			}
			if out.String() != "shown\n" {
				t.Errorf("output = %q, want it once", out.String())
			}
		})
	}
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `\'`) + "'" }

// Reading a file does not stop the fall back.
func TestReadingDoesNotCommit(t *testing.T) {
	needBuiltin(t)
	marker := fakeHostRuby(t)
	vf := writeVF(t, "File.read(__FILE__); Dir.glob('*'); ENV['HOME']; File.exist?('x')\n"+needsMore)
	cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin"})
	if err != nil || !exists(marker) || cfg.Machines[0].Box != "from-host" {
		t.Fatalf("err = %v", err)
	}
}

// A plain mistake is the Vagrantfile's, and the computer's Ruby would say the same.
func TestMistakeDoesNotFallBack(t *testing.T) {
	needBuiltin(t)
	for name, src := range map[string]string{
		"typo":  "Vagrant.configure('2') do |config|\n  confg.vm.box = 'x'\nend\n",
		"raise": "raise ArgumentError, 'mine'\n",
		"zero":  "1 / 0\n",
	} {
		t.Run(name, func(t *testing.T) {
			marker := fakeHostRuby(t)
			_, err := Load(context.Background(), Options{Path: writeVF(t, src), Interpreter: "builtin"})
			var e *Error
			if !errors.As(err, &e) || e.Kind != "exception" {
				t.Fatalf("err = %v", err)
			}
			if exists(marker) {
				t.Error("the computer's Ruby ran for a mistake in the Vagrantfile")
			}
		})
	}
}

// A syntax that mruby can't read: with Ruby installed, Ruby reads it; without, the error says so.
func TestUnreadableSyntax(t *testing.T) {
	needBuiltin(t)
	src := "x = 1\nputs(x in Integer => y)\ndef m(...) = other(...)\ncase 1\nin Integer | Float => n if n > 0 then 1\nend\n$[\n"
	t.Run("without ruby", func(t *testing.T) {
		noHostRuby(t)
		_, err := Load(context.Background(), Options{Path: writeVF(t, src), Interpreter: "builtin"})
		var e *Error
		if !errors.As(err, &e) || e.Kind != "syntax" || e.Line == 0 {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("with ruby", func(t *testing.T) {
		marker := fakeHostRuby(t)
		cfg, err := Load(context.Background(), Options{Path: writeVF(t, src), Interpreter: "builtin"})
		if err != nil || !exists(marker) || cfg.Machines[0].Box != "from-host" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestInterpreterChoice(t *testing.T) {
	needBuiltin(t)
	vf := writeVF(t, "Vagrant.configure('2') { |c| c.vm.box = 'from-builtin' }\n")
	marker := fakeHostRuby(t)

	box := func(o Options) string {
		t.Helper()
		o.Path = vf
		cfg, err := Load(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Machines[0].Box
	}
	if got := box(Options{}); got != "from-builtin" || exists(marker) {
		t.Errorf("default: box %q, host ran: %v", got, exists(marker))
	}
	t.Setenv(EnvInterpreter, "builtin")
	if got := box(Options{}); got != "from-builtin" {
		t.Errorf("builtin: box %q", got)
	}
	t.Setenv(EnvInterpreter, "host")
	if got := box(Options{}); got != "from-host" || !exists(marker) {
		t.Errorf("host: box %q", got)
	}
	// The option beats the environment; a path names the Ruby.
	if got := box(Options{Interpreter: "builtin"}); got != "from-builtin" {
		t.Errorf("option builtin: box %q", got)
	}
	os.Remove(marker)
	t.Setenv(EnvInterpreter, filepath.Join(filepath.Dir(marker), "ruby"))
	if got := box(Options{}); got != "from-host" || !exists(marker) {
		t.Errorf("path: box %q", got)
	}
	t.Setenv(EnvInterpreter, filepath.Join(t.TempDir(), "no-such-ruby"))
	if _, err := Load(context.Background(), Options{Path: vf}); !errors.Is(err, ErrNoRuby) {
		t.Errorf("a path that isn't a Ruby: %v", err)
	}
}

// A regular expression that mruby's engine can't read may be fine in Ruby, so it is the computer's
// Ruby that says whether it is a mistake.
func TestRegexpErrorGoesToHostRuby(t *testing.T) {
	needBuiltin(t)
	vf := writeVF(t, "Regexp.new('(')\n")
	t.Run("with ruby", func(t *testing.T) {
		marker := fakeHostRuby(t)
		if _, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin"}); err != nil || !exists(marker) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("without ruby", func(t *testing.T) {
		noHostRuby(t)
		_, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin"})
		var e *Error
		if !errors.As(err, &e) || e.Class != "RegexpError" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestBuiltinCancel(t *testing.T) {
	needBuiltin(t)
	noHostRuby(t)
	vf := writeVF(t, "puts 'start'\nloop { }\n")
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Load(ctx, Options{Path: vf, Interpreter: "builtin"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context's", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v to stop", d)
	}
}

func TestBuiltinEndlessRecursion(t *testing.T) {
	needBuiltin(t)
	noHostRuby(t)
	vf := writeVF(t, "def f(n) = f(n + 1) + 1\nVagrant.configure('2') { |c| f(0) }\n")
	_, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin"})
	var e *Error
	if !errors.As(err, &e) || e.Kind != "exception" || e.Class != "SystemStackError" || e.Line != 1 || e.Message != "stack level too deep" {
		t.Fatalf("err = %#v", err)
	}
}

func TestBuiltinMemoryLimit(t *testing.T) {
	needBuiltin(t)
	noHostRuby(t)
	vf := writeVF(t, "a = []\nloop { a << 'x' * 10_000_000 }\n")
	start := time.Now()
	_, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin"})
	if err == nil {
		t.Fatal("no error")
	}
	t.Logf("%v (%v)", err, time.Since(start))
	var e *Error
	if errors.As(err, &e) && e.Kind == "exception" {
		return // NoMemoryError, a Ruby exception
	}
	if !strings.Contains(err.Error(), "memory") {
		t.Errorf("the error doesn't say it is the memory: %v", err)
	}
}

func TestBuiltinBigFile(t *testing.T) {
	needBuiltin(t)
	noHostRuby(t)
	var b strings.Builder
	b.WriteString("n = 0\n")
	for i := 0; i < 40000; i++ {
		b.WriteString("n += 1 # a long line of a generated Vagrantfile, number ")
		b.WriteString(strings.Repeat("x", 20))
		b.WriteString("\n")
	}
	b.WriteString("Vagrant.configure('2') { |c| c.vm.box = n.to_s }\n")
	cfg, err := Load(context.Background(), Options{Path: writeVF(t, b.String()), Interpreter: "builtin"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Machines[0].Box != "40000" {
		t.Fatalf("box = %q", cfg.Machines[0].Box)
	}
}

func TestBuiltinStdin(t *testing.T) {
	needBuiltin(t)
	noHostRuby(t)
	vf := writeVF(t, "name = $stdin.gets.to_s.strip\nVagrant.configure('2') { |c| c.vm.box = name }\n")
	cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin", Stdin: strings.NewReader("from-stdin\n")})
	if err != nil || cfg.Machines[0].Box != "from-stdin" {
		t.Fatalf("err = %v", err)
	}
	// No stdin is an empty file, not a hang.
	cfg, err = Load(context.Background(), Options{Path: vf, Interpreter: "builtin"})
	if err != nil || cfg.Machines[0].Box != "" {
		t.Fatalf("no stdin: %v", err)
	}
}

func TestBuiltinBackgroundProcess(t *testing.T) {
	needBuiltin(t)
	noHostRuby(t)
	vf := writeVF(t, "Vagrant.configure('2') { |c| c.vm.box = 'x' }\nsystem('sleep 30 &')\n")
	start := time.Now()
	cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin"})
	if err != nil || cfg.Machines[0].Box != "x" {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v", d)
	}
}

// The Vagrantfile of two loads at once: no state leaks between them.
func TestBuiltinConcurrent(t *testing.T) {
	needBuiltin(t)
	noHostRuby(t)
	errc := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() {
			vf := writeVF(t, "$leak ||= 0\n$leak += 1\nVagrant.configure('2') { |c| c.vm.box = $leak.to_s }\n")
			cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin"})
			if err == nil && cfg.Machines[0].Box != "1" {
				err = errors.New("state of another Vagrantfile: " + cfg.Machines[0].Box)
			}
			errc <- err
		}()
	}
	for i := 0; i < 4; i++ {
		if err := <-errc; err != nil {
			t.Error(err)
		}
	}
}

// auto_sign_in of the provider block is read as a boolean, and anything else is a problem that names the setting.
func TestAutoSignInSetting(t *testing.T) {
	skipNoEngine(t)
	load := func(v string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.guest = :windows\n  c.vm.provider :incus do |i|\n    i.auto_sign_in = "+v+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if m := load("false").Machines[0]; m.AutoSignIn == nil || *m.AutoSignIn {
		t.Fatalf("%+v", m.AutoSignIn)
	}
	if m := load("true").Machines[0]; m.AutoSignIn == nil || !*m.AutoSignIn {
		t.Fatalf("%+v", m.AutoSignIn)
	}
	cfg := load(`"sometimes"`)
	if len(cfg.Problems) != 1 || cfg.Problems[0].Setting != "config.vm.provider incus auto_sign_in" {
		t.Fatalf("%+v", cfg.Problems)
	}
}

// agent_auto_update of the provider block is read as a boolean, and anything else is a problem that names the setting.
func TestAgentAutoUpdateSetting(t *testing.T) {
	skipNoEngine(t)
	load := func(v string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n    i.agent_auto_update = "+v+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if m := load("false").Machines[0]; m.AgentAutoUpdate == nil || *m.AgentAutoUpdate {
		t.Fatalf("%+v", m.AgentAutoUpdate)
	}
	if m := load("true").Machines[0]; m.AgentAutoUpdate == nil || !*m.AgentAutoUpdate {
		t.Fatalf("%+v", m.AgentAutoUpdate)
	}
	cfg := load(`"sometimes"`)
	if len(cfg.Problems) != 1 || cfg.Problems[0].Setting != "config.vm.provider incus agent_auto_update" {
		t.Fatalf("%+v", cfg.Problems)
	}
}
