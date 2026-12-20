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

// isolation and egress of the provider block: the three levels are read (as symbols or strings), :none is the only way out
// this version has, and anything else is a problem that names the setting.
func TestIsolationAndEgressSettings(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	for in, want := range map[string]string{":peers": "peers", `"alone"`: "alone", ":none": "none"} {
		cfg := load("i.isolation = " + in)
		if len(cfg.Problems) != 0 || cfg.Machines[0].Isolation != want {
			t.Errorf("%s: %q %+v", in, cfg.Machines[0].Isolation, cfg.Problems)
		}
	}
	if m := load("").Machines[0]; m.Isolation != "" || m.Egress != "" {
		t.Errorf("unset says something: %+v", m)
	}
	if cfg := load("i.isolation = :peers\n    i.egress = :none"); len(cfg.Problems) != 0 || cfg.Machines[0].Egress != "none" {
		t.Errorf("%+v %q", cfg.Problems, cfg.Machines[0].Egress)
	}
	for body, setting := range map[string]string{
		"i.isolation = :sometimes": "config.vm.provider incus isolation",
		"i.isolation = 3":          "config.vm.provider incus isolation",
		"i.egress = :everything":   "config.vm.provider incus egress",
	} {
		cfg := load(body)
		if len(cfg.Problems) != 1 || cfg.Problems[0].Setting != setting {
			t.Errorf("%s: %+v", body, cfg.Problems)
		}
	}
	if cfg := load("i.isolation = :peers\n    i.egress = :transparent"); len(cfg.Problems) != 0 || cfg.Machines[0].Egress != "transparent" {
		t.Errorf("transparent: %+v %q", cfg.Problems, cfg.Machines[0].Egress)
	}
	if cfg := load("i.egress = :everything"); len(cfg.Problems) != 1 || !strings.Contains(cfg.Problems[0].Message, ":transparent") {
		t.Errorf("the message: %+v", cfg.Problems)
	}
	if cfg := load("i.isolation = :alone\n    i.egress = :proxy"); len(cfg.Problems) != 0 || cfg.Machines[0].Egress != "proxy" {
		t.Errorf("proxy: %+v %q", cfg.Problems, cfg.Machines[0].Egress)
	}
}

// peer_network of the provider block: the three levels are read, anything else is a problem naming the setting.
func TestPeerNetworkOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(v string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n    i.isolation = :peers\n    i.peer_network = "+v+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	for _, lv := range []string{"filtered", "open", "routed"} {
		if cfg := load(":" + lv); len(cfg.Problems) != 0 || cfg.Machines[0].PeerNetwork != lv {
			t.Errorf("%s: %+v %q", lv, cfg.Problems, cfg.Machines[0].PeerNetwork)
		}
	}
	for _, bad := range []string{":bridged", "true"} {
		cfg := load(bad)
		if len(cfg.Problems) == 0 || !strings.Contains(cfg.Problems[0].Setting, "peer_network") && !strings.Contains(cfg.Problems[0].Message, "peer_network") {
			t.Errorf("%s: %+v", bad, cfg.Problems)
		}
	}
}

// peer_default and peer_rules of the provider block: strings and hashes are carried as written, and what is not a rule is a problem naming the setting.
func TestPeerRulesOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n    i.isolation = :peers\n    i.peer_network = :routed\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load(`    i.peer_default = :deny
    i.peer_rules = [
      "web -> db:5432",
      "* -> icmp://*",
      { from: "web", to: "cache", ports: [6379, "7000-7010"], action: :allow },
      { from: "scan", to: "*", action: :deny },
    ]`)
	if len(cfg.Problems) != 0 {
		t.Fatalf("%+v", cfg.Problems)
	}
	m := cfg.Machines[0]
	if m.PeerDefault != "deny" || len(m.PeerRules) != 4 {
		t.Fatalf("%q %+v", m.PeerDefault, m.PeerRules)
	}
	if r := m.PeerRules[0]; r.Rule != "web -> db:5432" || r.Action != "allow" || r.Line == 0 {
		t.Errorf("a string: %+v", r)
	}
	if r := m.PeerRules[2]; r.From != "web" || r.To != "cache" || strings.Join(r.Ports, ",") != "6379,7000-7010" || r.Action != "allow" {
		t.Errorf("a hash: %+v", r)
	}
	if r := m.PeerRules[3]; r.From != "scan" || r.To != "*" || r.Action != "deny" {
		t.Errorf("a deny: %+v", r)
	}
	for body, setting := range map[string]string{
		"    i.peer_default = :maybe":                                 "peer_default",
		"    i.peer_rules = [42]":                                     "peer_rules",
		"    i.peer_rules = [{ from: 'a', to: 'b', bogus: 1 }]":       "bogus",
		"    i.peer_rules = [{ to: 'b' }]":                            "from",
		"    i.peer_rules = [{ from: 'a', to: 'b', action: :maybe }]": "action",
		"    i.peer_rules = [{ from: 'a', to: 'b', ports: [true] }]":  "ports",
	} {
		c := load(body)
		if len(c.Problems) == 0 || !strings.Contains(c.Problems[0].Setting, setting) && !strings.Contains(c.Problems[0].Message, setting) {
			t.Errorf("%s: %+v", body, c.Problems)
		}
	}
}

// The proxy's settings and the rules of the provider block: allow and deny, with their options, as methods and as a list.
func TestEgressRulesOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n    i.isolation = :alone\n    i.egress = :proxy\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load(`    i.egress_proxy_port = 3129
    i.egress_bytes_per_second = 5_000_000
    i.egress_ask = false
    i.egress_allow "pypi.org", ports: [443], protocol: :tls
    i.egress_allow "files.pythonhosted.org"
    i.egress_deny "*.ads.example", ports: 80
    i.egress_allow "deb.debian.org", port: 80, methods: ["get"], paths: ["/debian/"], during: :provision`)
	if len(cfg.Problems) != 0 {
		t.Fatalf("%+v", cfg.Problems)
	}
	m := cfg.Machines[0]
	if m.EgressBytesPerSecond == nil || *m.EgressBytesPerSecond != 5000000 {
		t.Errorf("egress_bytes_per_second: %+v", m.EgressBytesPerSecond)
	}
	if m.EgressProxyPort == nil || *m.EgressProxyPort != 3129 || m.EgressAsk == nil || *m.EgressAsk || len(m.EgressRules) != 4 {
		t.Fatalf("%+v", m)
	}
	r := m.EgressRules
	if r[0].Host != "pypi.org" || r[0].Action != "allow" || len(r[0].Ports) != 1 || r[0].Ports[0] != 443 || r[0].Protocol != "tls" {
		t.Errorf("rule 0: %+v", r[0])
	}
	if r[2].Action != "deny" || len(r[2].Ports) != 1 || r[2].Ports[0] != 80 {
		t.Errorf("rule 2: %+v", r[2])
	}
	if r[3].Methods[0] != "GET" || r[3].PathPrefixes[0] != "/debian/" || r[3].During != "provision" {
		t.Errorf("rule 3: %+v", r[3])
	}
	if cfg := load(`    i.egress_allow = ["a.example", { host: "b.example", ports: [8080] }]`); len(cfg.Problems) != 0 || len(cfg.Machines[0].EgressRules) != 2 || cfg.Machines[0].EgressRules[1].Ports[0] != 8080 {
		t.Errorf("list: %+v %+v", cfg.Problems, cfg.Machines[0].EgressRules)
	}
	for body, setting := range map[string]string{
		"i.egress_allow":                           "config.vm.provider incus egress_allow",
		`i.egress_allow "x.example", prots: [1]`:   "config.vm.provider incus egress_allow x.example prots",
		`i.egress_allow "x.example", ports: ["a"]`: "config.vm.provider incus egress_allow x.example ports",
		"i.egress_proxy_port = 80":                 "config.vm.provider incus egress_proxy_port",
		"i.egress_bytes_per_second = 100":          "config.vm.provider incus egress_bytes_per_second",
		`i.egress_bytes_per_second = "fast"`:       "config.vm.provider incus egress_bytes_per_second",
		`i.egress_ask = "no"`:                      "config.vm.provider incus egress_ask",
	} {
		cfg := load(body)
		if len(cfg.Problems) == 0 || cfg.Problems[0].Setting != setting {
			t.Errorf("%s: %+v", body, cfg.Problems)
		}
	}
}

// A rule may name the client certificate that the host presents upstream, and never carries a certificate or a key, nor a credential.
func TestEgressRuleNamesAClientCertificateAndNeverCarriesOne(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n    i.isolation = :alone\n    i.egress = :proxy\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load(`    i.egress_allow "registry.corp.example", ports: [443], inspect: true, client_cert: "corp-registry"`)
	if len(cfg.Problems) != 0 || len(cfg.Machines[0].EgressRules) != 1 || cfg.Machines[0].EgressRules[0].ClientCert != "corp-registry" || !cfg.Machines[0].EgressRules[0].Inspect {
		t.Fatalf("%+v %+v", cfg.Problems, cfg.Machines[0].EgressRules)
	}
	for _, key := range []string{"key", "pem", "pkcs12", "p12", "private_key", "certificate", "cert", "client_key", "passphrase", "token", "headers"} {
		cfg := load(`    i.egress_allow "registry.corp.example", inspect: true, client_cert: "corp", ` + key + `: "x"`)
		want := "config.vm.provider incus egress_allow registry.corp.example " + key
		if len(cfg.Problems) != 1 || cfg.Problems[0].Setting != want {
			t.Errorf("%s: %+v", key, cfg.Problems)
		}
		if len(cfg.Problems) > 0 && !strings.Contains(cfg.Problems[0].Message, "does not carry") {
			t.Errorf("%s: %q", key, cfg.Problems[0].Message)
		}
	}
	for _, name := range []string{`"/etc/ssl/client.pem"`, `"has space"`, `"../x"`, `7`} {
		cfg := load(`    i.egress_allow "registry.corp.example", inspect: true, client_cert: ` + name)
		if len(cfg.Problems) != 1 || cfg.Problems[0].Setting != "config.vm.provider incus egress_allow registry.corp.example client_cert" {
			t.Errorf("%s: %+v", name, cfg.Problems)
		}
	}
}

// `mcp` and `introspection` of the provider block: requests, as strings and as hashes.
func TestIntrospectionRequestsOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load(`    i.mcp = true
    i.introspection = ["observe", "screen-view@environment", { tool: "usage_get", scope: :machines, machines: ["db"] }]`)
	if len(cfg.Problems) != 0 {
		t.Fatalf("%+v", cfg.Problems)
	}
	m := cfg.Machines[0]
	if m.MCP == nil || !*m.MCP || len(m.Introspection) != 3 {
		t.Fatalf("%+v", m)
	}
	if r := m.Introspection[0]; r.Tool != "observe" || r.Scope != "" {
		t.Errorf("%+v", r)
	}
	if r := m.Introspection[1]; r.Tool != "screen-view" || r.Scope != "environment" {
		t.Errorf("%+v", r)
	}
	if r := m.Introspection[2]; r.Tool != "usage_get" || r.Scope != "machines" || len(r.Machines) != 1 || r.Machines[0] != "db" {
		t.Errorf("%+v", r)
	}
	if cfg := load(`    i.mcp = false`); len(cfg.Problems) != 0 || cfg.Machines[0].MCP == nil || *cfg.Machines[0].MCP {
		t.Errorf("%+v", cfg.Problems)
	}
	if cfg := load(`    i.introspection = "logs_search"`); len(cfg.Problems) != 0 || len(cfg.Machines[0].Introspection) != 1 {
		t.Errorf("%+v", cfg.Problems)
	}
	for body, setting := range map[string]string{
		`i.mcp = "yes"`:                                  "config.vm.provider incus mcp",
		`i.introspection = [{ scope: :self }]`:           "config.vm.provider incus introspection tool",
		`i.introspection = [{ tool: "x", tols: ["y"] }]`: "config.vm.provider incus introspection tols",
		`i.introspection = [5]`:                          "config.vm.provider incus introspection",
	} {
		cfg := load(body)
		if len(cfg.Problems) == 0 || cfg.Problems[0].Setting != setting {
			t.Errorf("%s: %+v", body, cfg.Problems)
		}
	}
}

// `certificates` of the provider block: a request for the machine's own names (true) or its own and more (a name or a list); false and unset
// ask for nothing; anything else is refused naming the setting.
func TestCertificatesRequestOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if cfg := load(`    i.certificates = ["api", "db.lab.wei.internal"]`); len(cfg.Problems) != 0 || cfg.Machines[0].Certificates == nil || len(cfg.Machines[0].Certificates.Names) != 2 || cfg.Machines[0].Certificates.Names[1] != "db.lab.wei.internal" {
		t.Errorf("%+v %+v", cfg.Problems, cfg.Machines[0].Certificates)
	}
	if cfg := load(`    i.certificates = true`); len(cfg.Problems) != 0 || cfg.Machines[0].Certificates == nil || len(cfg.Machines[0].Certificates.Names) != 0 {
		t.Errorf("%+v %+v", cfg.Problems, cfg.Machines[0].Certificates)
	}
	if cfg := load(`    i.certificates = "api"`); len(cfg.Problems) != 0 || cfg.Machines[0].Certificates == nil || len(cfg.Machines[0].Certificates.Names) != 1 {
		t.Errorf("%+v", cfg.Problems)
	}
	for _, body := range []string{`    i.certificates = false`, `    i.cpus = 1`} {
		if cfg := load(body); len(cfg.Problems) != 0 || cfg.Machines[0].Certificates != nil {
			t.Errorf("%s: %+v %+v", body, cfg.Problems, cfg.Machines[0].Certificates)
		}
	}
	if cfg := load(`    i.certificates = [5]`); len(cfg.Problems) == 0 || cfg.Problems[0].Setting != "config.vm.provider incus certificates" {
		t.Errorf("%+v", cfg.Problems)
	}
}

// `gossip` of the provider block: the transport a machine asks for, as a name or a hash; anything else is refused naming the setting.
func TestGossipTransportOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	for _, body := range []string{`    i.gossip = :mount`, `    i.gossip = "mount"`, `    i.gossip = { transport: :mount }`} {
		if cfg := load(body); len(cfg.Problems) != 0 || cfg.Machines[0].Gossip == nil || cfg.Machines[0].Gossip.Transport != "mount" {
			t.Errorf("%s: %+v %+v", body, cfg.Problems, cfg.Machines[0].Gossip)
		}
	}
	if cfg := load(`    i.gossip = :https`); len(cfg.Problems) != 0 || cfg.Machines[0].Gossip == nil || cfg.Machines[0].Gossip.Transport != "https" {
		t.Errorf("%+v", cfg.Problems)
	}
	if cfg := load(`    i.cpus = 1`); len(cfg.Problems) != 0 || cfg.Machines[0].Gossip != nil {
		t.Errorf("%+v %+v", cfg.Problems, cfg.Machines[0].Gossip)
	}
	for _, body := range []string{`    i.gossip = :ssh`, `    i.gossip = 5`, `    i.gossip = { transport: :mount, port: 1 }`, `    i.gossip = {}`} {
		if cfg := load(body); len(cfg.Problems) == 0 || !strings.HasPrefix(cfg.Problems[0].Setting, "config.vm.provider incus gossip") {
			t.Errorf("%s: %+v", body, cfg.Problems)
		}
	}
}

// `volume` of the provider block: a member of the environment's volume of that name, with its options; what a Vagrantfile must not
// carry (the contents) and what is wrong are refused naming the setting.
func TestVolumesOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load(`    i.volume "data", size: "2GiB", path: "/srv/data", access: :ro
    i.volume "cache", mount: :on_demand
    i.volume :scratch`)
	if len(cfg.Problems) != 0 {
		t.Fatalf("%+v", cfg.Problems)
	}
	v := cfg.Machines[0].Volumes
	if len(v) != 3 || v[0].Name != "data" || v[0].Size != 2<<30 || v[0].Path != "/srv/data" || v[0].Access != "ro" ||
		v[1].Mount != "on_demand" || v[2].Name != "scratch" || v[0].Line == 0 {
		t.Fatalf("%+v", v)
	}
	// A config volume names project files, never carries contents; owner and mode go to the member.
	cfg = load(`    i.volume "app", kind: :config, path: "/srv/app", owner: "www", mode: 0o440, files: { "app.yml" => "config/app.yml", "b.txt" => "b.txt" }`)
	if len(cfg.Problems) != 0 {
		t.Fatalf("%+v", cfg.Problems)
	}
	if v := cfg.Machines[0].Volumes[0]; v.Kind != "config" || v.Owner != "www" || v.Mode != "0440" || v.Files["app.yml"] != "config/app.yml" || len(v.Files) != 2 {
		t.Fatalf("%+v", v)
	}
	for body, setting := range map[string]string{
		`i.volume "tok", value: "hunter2"`:    "config.vm.provider incus volume tok value",
		`i.volume "tok", password: "hunter2"`: "config.vm.provider incus volume tok password",
		`i.volume "tok", token: "hunter2"`:    "config.vm.provider incus volume tok token",
		`i.volume "d", size: "1KiB"`:          "config.vm.provider incus volume d size",
		`i.volume "d", size: "lots"`:          "config.vm.provider incus volume d size",
		`i.volume "d", colour: "red"`:         "config.vm.provider incus volume d colour",
		`i.volume "d", files: ["a"]`:          "config.vm.provider incus volume d files",
		`i.volume "d", files: { "a" => 1 }`:   "config.vm.provider incus volume d files",
		`i.volume`:                            "config.vm.provider incus volume",
	} {
		cfg := load(body)
		if len(cfg.Problems) == 0 || cfg.Problems[0].Setting != setting {
			t.Errorf("%s: %+v", body, cfg.Problems)
			continue
		}
		for _, p := range cfg.Problems {
			if strings.Contains(p.Message, "hunter2") {
				t.Errorf("%s: the value was repeated: %s", body, p.Message)
			}
		}
	}
}

// `parameter` of the provider block: the answers for what a box of the catalog asks for, as text, from the environment or from a file; what is
// wrong is refused naming the setting, and a value is never repeated in the message. `service_option` is gone, with no alias.
func TestParametersOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'wei/postgres'\n  c.vm.provider :incus do |i|\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load(`    i.parameter "database", "shop"
    i.parameter :user, :web
    i.parameter "max_connections", 50
    i.parameter "password", "dev-password-1"
    i.parameter "licence", from_env: "SHOP_LICENCE"
    i.parameter "store", from_file: "secrets/store.p12", encoding: "base64"
    i.parameter "motd", from_file: "motd.txt"
    i.parameter "empty", ""`)
	if len(cfg.Problems) != 0 {
		t.Fatalf("%+v", cfg.Problems)
	}
	got := cfg.Machines[0].Parameters
	str := func(p Parameter) string {
		if p.Value == nil {
			return "<none>"
		}
		return *p.Value
	}
	if len(got) != 8 || got[0].Name != "database" || str(got[0]) != "shop" || got[1].Name != "user" || str(got[1]) != "web" || str(got[2]) != "50" || str(got[3]) != "dev-password-1" {
		t.Fatalf("%+v", got)
	}
	if got[4].FromEnv != "SHOP_LICENCE" || got[4].Value != nil || got[5].FromFile != "secrets/store.p12" || got[5].Encoding != "base64" || got[6].FromFile != "motd.txt" || got[6].Encoding != "" {
		t.Fatalf("%+v", got[4:])
	}
	if got[7].Value == nil || *got[7].Value != "" {
		t.Fatalf("an empty text is an answer: %+v", got[7])
	}
	if got[0].Line == 0 || got[0].Line == got[1].Line {
		t.Fatalf("each answer has its own line: %d %d", got[0].Line, got[1].Line)
	}
	for body, setting := range map[string]string{
		`i.parameter`:                                        "config.vm.provider incus parameter",
		`i.parameter "database"`:                             "config.vm.provider incus parameter database",
		`i.parameter "database", ["a"]`:                      "config.vm.provider incus parameter database",
		`i.parameter "a", "1"; i.parameter "a", "2"`:         "config.vm.provider incus parameter a",
		`i.parameter "a", from_env: "X", from_file: "f"`:     "config.vm.provider incus parameter a",
		`i.parameter "a", {}`:                                "config.vm.provider incus parameter a",
		`i.parameter "a", from_env: "not a name"`:            "config.vm.provider incus parameter a from_env",
		`i.parameter "a", from_env: "X", encoding: "base64"`: "config.vm.provider incus parameter a encoding",
		`i.parameter "a", from_file: "f", encoding: "rot13"`: "config.vm.provider incus parameter a encoding",
		`i.parameter "a", from_file: ""`:                     "config.vm.provider incus parameter a from_file",
		`i.parameter "a", from_file: "f", color: "red"`:      "config.vm.provider incus parameter a color",
		`i.service_option "database", "shop"`:                "",
	} {
		cfg := load(body)
		if len(cfg.Problems) == 0 || (setting != "" && cfg.Problems[0].Setting != setting) {
			t.Errorf("%s: %+v", body, cfg.Problems)
			continue
		}
		for _, p := range cfg.Problems {
			if strings.Contains(p.Message, "hunter2") {
				t.Errorf("%s: the value was repeated: %s", body, p.Message)
			}
		}
	}
	// A Vagrantfile with no parameter has none.
	if cfg := load(`    i.cpus = 1`); cfg.Machines[0].Parameters != nil {
		t.Errorf("%+v", cfg.Machines[0].Parameters)
	}
}

// The strings that ENV gives are marked: `ENV["X"]` as an answer is `from_env: "X"`, and any string made from it is text.
func TestAnEnvStringAsAnAnswerIsFromEnv(t *testing.T) {
	skipNoEngine(t)
	vf := writeVF(t, `Vagrant.configure('2') do |c|
  c.vm.box = 'wei/postgres'
  c.vm.provider :incus do |i|
    i.parameter "a", ENV["WEI_TEST_A"]
    i.parameter "b", ENV.fetch("WEI_TEST_B")
    i.parameter "c", ENV.fetch("WEI_TEST_NOPE", "fallback")
    i.parameter "d", "#{ENV["WEI_TEST_A"]}"
    i.parameter "e", ENV["WEI_TEST_A"] + "x"
    i.parameter "f", ENV["WEI_TEST_A"].dup
    i.parameter "g", ENV["WEI_TEST_NOPE"] || "dflt"
  end
end
`)
	cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only", Env: []string{"WEI_TEST_A=one", "WEI_TEST_B=two", "HOME=/root"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Problems) != 0 {
		t.Fatalf("%+v", cfg.Problems)
	}
	ps := cfg.Machines[0].Parameters
	if len(ps) != 7 {
		t.Fatalf("%+v", ps)
	}
	if ps[0].FromEnv != "WEI_TEST_A" || ps[0].Value != nil || ps[1].FromEnv != "WEI_TEST_B" {
		t.Errorf("a string straight from ENV is from_env: %+v %+v", ps[0], ps[1])
	}
	for i, want := range map[int]string{2: "fallback", 3: "one", 4: "onex", 5: "one", 6: "dflt"} {
		if ps[i].FromEnv != "" || ps[i].Value == nil || *ps[i].Value != want {
			t.Errorf("%d: a string made from ENV is text: %+v", i, ps[i])
		}
	}
}

// `config.volume` of the whole Vagrantfile: a volume for the machines it names; the same checks as the provider block's volume, and
// refused where it can't be.
func TestEnvironmentVolumes(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n"+body+"\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load(`  c.volume "data", size: "2GiB", path: "/srv/data", access: :ro, members: ["web", "worker-*"]
  c.volume "spare"
  c.volume "one", members: "db"`)
	if len(cfg.Problems) != 0 {
		t.Fatalf("%+v", cfg.Problems)
	}
	v := cfg.Volumes
	if len(v) != 3 || v[0].Name != "data" || v[0].Size != 2<<30 || len(v[0].Members) != 2 || v[0].Members[1] != "worker-*" || v[0].Line == 0 ||
		v[1].Name != "spare" || len(v[1].Members) != 0 || len(v[2].Members) != 1 || v[2].Members[0] != "db" {
		t.Fatalf("%+v", v)
	}
	if len(cfg.Machines[0].Volumes) != 0 {
		t.Errorf("the machine got the environment's volume: %+v", cfg.Machines[0].Volumes)
	}
	for body, setting := range map[string]string{
		`c.volume "tok", value: "hunter2"`:                           "config.volume tok value",
		`c.volume "d", size: "1KiB"`:                                 "config.volume d size",
		`c.volume "d", colour: "red"`:                                "config.volume d colour",
		`c.volume "d", members: []`:                                  "config.volume d members",
		`c.volume "d", members: [1]`:                                 "config.volume d members",
		`c.volume`:                                                   "config.volume",
		`c.vm.define("a") { |m| m.volume "d" }`:                      "config.volume",
		`c.vm.provider(:incus) { |i| i.volume "d", members: ["a"] }`: "config.vm.provider incus volume d members",
	} {
		cfg := load("  " + body)
		found := false
		for _, p := range cfg.Problems {
			if strings.Contains(p.Setting, setting) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no problem about %q: %+v", body, setting, cfg.Problems)
		}
	}
}

// `tailnet_funnel` of the provider block: an ask for a public port of Tailscale Funnel, which only a person allows; a port number is the machine
// port behind public port 443, a hash names both; what Funnel does not serve is refused naming the setting.
func TestTailnetFunnelRequestOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load(`    i.tailnet_funnel = [8080, { port: 3000, public: 8443 }, { "port" => 22, "public" => 10000 }]`)
	if len(cfg.Problems) != 0 || len(cfg.Machines[0].TailnetFunnel) != 3 {
		t.Fatalf("%+v %+v", cfg.Problems, cfg.Machines[0].TailnetFunnel)
	}
	for i, want := range []TailnetFunnelRequest{{443, 8080}, {8443, 3000}, {10000, 22}} {
		if got := cfg.Machines[0].TailnetFunnel[i]; got != want {
			t.Errorf("%d: %+v, want %+v", i, got, want)
		}
	}
	if cfg = load(`    i.tailnet_funnel = 3000`); len(cfg.Problems) != 0 || len(cfg.Machines[0].TailnetFunnel) != 1 || cfg.Machines[0].TailnetFunnel[0] != (TailnetFunnelRequest{443, 3000}) {
		t.Errorf("%+v %+v", cfg.Problems, cfg.Machines[0].TailnetFunnel)
	}
	for _, body := range []string{`    i.tailnet_funnel = false`, `    i.cpus = 1`} {
		if cfg := load(body); len(cfg.Problems) != 0 || cfg.Machines[0].TailnetFunnel != nil {
			t.Errorf("%s: %+v %+v", body, cfg.Problems, cfg.Machines[0].TailnetFunnel)
		}
	}
	for body, setting := range map[string]string{
		`    i.tailnet_funnel = { port: 80, public: 80 }`:                         "config.vm.provider incus tailnet_funnel public",
		`    i.tailnet_funnel = { public: 443 }`:                                  "config.vm.provider incus tailnet_funnel port",
		`    i.tailnet_funnel = 70000`:                                            "config.vm.provider incus tailnet_funnel port",
		`    i.tailnet_funnel = "web"`:                                            "config.vm.provider incus tailnet_funnel",
		`    i.tailnet_funnel = [8080, { port: 9090 }]`:                           "config.vm.provider incus tailnet_funnel public",
		`    i.tailnet_funnel = { port: 8080, confirm_url: "https://x.ts.net/" }`: "config.vm.provider incus tailnet_funnel confirm_url",
	} {
		if cfg := load(body); len(cfg.Problems) == 0 || cfg.Problems[0].Setting != setting {
			t.Errorf("%s: %+v", body, cfg.Problems)
		}
	}
}

// `gossip` as a hash with what to gather: the trees, the notes sources and when; what is wrong is refused naming the setting.
func TestGossipGatherOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load(`    i.gossip = { gather: :interval, interval: 120, paths: ["/srv/app", { path: "/srv/api", name: "api", notes: [:memory], private: [:memory] }],
      notes: [{ path: "/home/dev/diary", name: "diary", private: true }, { path: "/home/dev/CLAUDE.md", name: "rules" }] }`)
	if len(cfg.Problems) != 0 || cfg.Machines[0].Gossip == nil {
		t.Fatalf("%+v", cfg.Problems)
	}
	g := cfg.Machines[0].Gossip
	if g.Transport != "" || g.Gather != "interval" || g.Interval != 120 || len(g.Paths) != 2 || g.Paths[0].Path != "/srv/app" || g.Paths[1].Name != "api" ||
		len(g.Paths[1].Notes) != 1 || g.Paths[1].Notes[0] != "memory" || len(g.Paths[1].Private) != 1 || len(g.Notes) != 2 || !g.Notes[0].Private || g.Notes[1].Private || g.Notes[1].Name != "rules" {
		t.Errorf("%+v", g)
	}
	if cfg := load(`    i.gossip = { transport: :mount, gather: :manual, paths: "/srv/app" }`); len(cfg.Problems) != 0 || cfg.Machines[0].Gossip.Transport != "mount" || len(cfg.Machines[0].Gossip.Paths) != 1 {
		t.Errorf("%+v", cfg.Problems)
	}
	for body, setting := range map[string]string{
		`    i.gossip = { gather: :provision }`:                                 "gossip gather",
		`    i.gossip = { gather: :hourly }`:                                    "gossip gather",
		`    i.gossip = { interval: "soon" }`:                                   "gossip interval",
		`    i.gossip = { paths: [{ name: "x" }] }`:                             "gossip paths[0] path",
		`    i.gossip = { paths: [{ path: "/a", colour: 1 }] }`:                 "gossip paths[0] colour",
		`    i.gossip = { notes: ["/a"] }`:                                      "gossip notes[0]",
		`    i.gossip = { notes: [{ path: "/a" }] }`:                            "gossip notes[0] name",
		`    i.gossip = { notes: [{ path: "/a", name: "n", private: "yes" }] }`: "gossip notes[0] private",
	} {
		cfg := load(body)
		hit := false
		for _, p := range cfg.Problems {
			if strings.HasPrefix(p.Setting, "config.vm.provider incus "+setting) {
				hit = true
			}
		}
		if !hit {
			t.Errorf("%s: %+v", body, cfg.Problems)
		}
	}
}

// telemetry_ebpf of the provider block is read as a boolean, and anything else is a problem that names the setting.
func TestTelemetryEbpfSetting(t *testing.T) {
	skipNoEngine(t)
	load := func(v string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n    i.telemetry = true\n    i.telemetry_ebpf = "+v+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if m := load("true").Machines[0]; m.TelemetryEbpf == nil || !*m.TelemetryEbpf || m.Telemetry == nil || !*m.Telemetry {
		t.Fatalf("%+v %+v", m.TelemetryEbpf, m.Telemetry)
	}
	if m := load("false").Machines[0]; m.TelemetryEbpf == nil || *m.TelemetryEbpf {
		t.Fatalf("%+v", m.TelemetryEbpf)
	}
	cfg := load(`"sometimes"`)
	if len(cfg.Problems) != 1 || cfg.Problems[0].Setting != "config.vm.provider incus telemetry_ebpf" {
		t.Fatalf("%+v", cfg.Problems)
	}
}
