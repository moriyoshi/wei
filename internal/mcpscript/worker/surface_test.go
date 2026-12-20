package worker_test

import (
	"bytes"
	"context"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/mcpscript/worker"
	"github.com/moriyoshi/wei/internal/mruby"
)

var update = flag.Bool("update", false, "rewrite testdata/surface.txt from what a script can reach")

// surfaceRuby lists everything a script can reach, as lines of text: every
// constant (and, in classes and modules, the constants below them), the
// methods each has (its own singleton methods, instance methods and private
// instance methods), the global functions, the global variables, and the class
// of every global variable's object.
const surfaceRuby = `
seen = {}
lines = []
walk = nil
describe = lambda do |mod, name|
  lines << "class #{name}" + (mod.is_a?(Class) && mod.superclass ? " < #{mod.superclass}" : "")
  lines << "  includes #{(mod.included_modules - [Kernel]).map { |m| m.to_s }.sort.join(' ')}" unless (mod.included_modules - [Kernel]).empty?
  # A method that was undefined is still named by these lists, but can't be
  # called: only what answers is listed.
  mod.singleton_methods(false).sort.each { |m| lines << "  .#{m}" if mod.respond_to?(m, true) }
  mod.instance_methods(false).sort.each { |m| lines << "  ##{m}" if mod.method_defined?(m) }
  (mod.private_instance_methods(false) - mod.instance_methods(false)).sort.each { |m| lines << "  private ##{m}" }
end
walk = lambda do |mod, name|
  return if seen[mod.object_id]
  seen[mod.object_id] = true
  describe.call(mod, name)
  mod.constants.sort.each do |c|
    v = begin; mod.const_get(c); rescue NameError; next; end
    if v.is_a?(Module)
      walk.call(v, name == "Object" ? c.to_s : "#{name}::#{c}")
    else
      lines << "const #{name == 'Object' ? '' : name + '::'}#{c} = #{v.class}"
    end
  end
end
walk.call(Object, "Object")
walk.call(Kernel, "Kernel")
walk.call(BasicObject, "BasicObject")
# Classes of objects that can be reached without a constant.
[$stdout, $stderr, OBJ].each { |o| walk.call(o.class, o.class.to_s) }
[$stdout, $stderr].each { |o| lines << "singleton of #{o.class}: #{o.singleton_methods.sort.join(' ')}" }
global_variables.sort.each { |g| lines << "global #{g}" }
lines << "object $stdout = #{$stdout.class}"
lines << "object $stderr = #{$stderr.class}"
lines << "object $stdin = #{$stdin.class}"
lines << "object ARGV = #{ARGV.class}"
lines << "object OBJ = #{OBJ.class}"
puts lines.join("\n")
`

// surface runs the prelude and then surfaceRuby, and returns what it printed.
func surface(t *testing.T, mode string) string {
	t.Helper()
	if !mruby.Available {
		if os.Getenv("WEI_REQUIRE_BUILTIN") == "1" {
			t.Fatal("WEI_REQUIRE_BUILTIN=1, but this build has no mruby engine")
		}
		t.Skip("the mruby engine is not compiled into race-detector builds; run go test without -race")
	}
	var out bytes.Buffer
	vm, err := mruby.New(mruby.Config{
		Units:  []mruby.Unit{{Name: "prelude.rb", Source: worker.Prelude(mode)}, {Name: "surface", Source: strings.ReplaceAll(surfaceRuby, "OBJ", map[string]string{"terminal": "term", "screen": "screen"}[mode])}},
		Host:   func(op string, in []byte) ([]byte, error) { return []byte("0"), nil },
		Stdout: &out, Stderr: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := vm.Run(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	return out.String()
}

func TestSurfaceIsExactlyTheList(t *testing.T) {
	for _, mode := range []string{"terminal", "screen"} {
		t.Run(mode, func(t *testing.T) { surfaceIs(t, mode) })
	}
}

func surfaceIs(t *testing.T, mode string) {
	golden := map[string]string{"terminal": "testdata/surface.txt", "screen": "testdata/surface_screen.txt"}[mode]
	got := surface(t, mode)
	t.Logf("%d lines", strings.Count(got, "\n"))
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		gl, wl := set(got), set(string(want))
		for l := range gl {
			if !wl[l] {
				t.Errorf("a script can now reach %q, which is not on the list", l)
			}
		}
		for l := range wl {
			if !gl[l] {
				t.Errorf("%q is on the list but a script can no longer reach it", l)
			}
		}
		t.Log("if the change is meant, review it and run: go test ./internal/mcpscript/worker -run Surface -update")
	}
}

func set(s string) map[string]bool {
	m := map[string]bool{}
	for _, l := range strings.Split(s, "\n") {
		m[l] = true
	}
	return m
}

// Whatever the list says, these are never reachable: a failure here is not
// fixed by updating the list.
func TestNothingThatTouchesTheMachineIsReachable(t *testing.T) {
	for _, mode := range []string{"terminal", "screen"} {
		t.Run(mode, func(t *testing.T) { nothingReachable(t, surface(t, mode)) })
	}
}

func nothingReachable(t *testing.T, got string) {
	for _, bad := range []string{
		"class File", "class Dir", "class FileTest", "class ENV", "class ObjectSpace", "class GC", "class Process", "class Binding",
		"class Host", "class Socket", "class Errno", "class Signal", "class Open3", "class Etc", "const ENV", "const STDIN", "const STDOUT", "const STDERR",
		"const Host", "const File", "const Dir", "const IO ",
		".popen", ".sysopen", ".for_fd", ".pipe", "#fileno", "#binding", "#instance_variable_get", "#instance_variable_set",
		"#system", "#exec", "#fork", "#spawn", "#require", "#require_relative", "#load", "#trap", "#syscall", "#exit!", "#`", "#open", "#gets", "#readline",
		"#eval", "global $stdin = ", "global $PROGRAM_NAME",
	} {
		for _, l := range strings.Split(got, "\n") {
			if strings.Contains(l, bad) && !strings.HasPrefix(l, "object ") {
				t.Errorf("a script can reach %q: line %q", bad, l)
			}
		}
	}
	if !(strings.Contains(got, "class Term") || strings.Contains(got, "class Screen")) || !strings.Contains(got, "object $stdin = NilClass") {
		t.Error("the list lacks the terminal or screen, or $stdin is not nil")
	}
}
