package vagrantfile

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A Vagrantfile that uses something that Ruby has and the built-in Ruby has not must give the
// computer's Ruby a second chance, not fail with an error that looks like a mistake, and not take
// another way silently (respond_to?, method_defined?, const_defined?, method).
func TestMissingRubyFeatureIsAReasonForAnotherRuby(t *testing.T) {
	needBuiltin(t)
	for name, src := range map[string]string{
		"refine":         "module R; refine(String) { def hi = 'hi' }; end\nusing R\nputs 'x'.hi\n",
		"using":          "module R; end\nusing R\n",
		"respond_to":     "puts 'a'.respond_to?(:ractor_zzz) || 'a'.respond_to?(:unpack1x) || [].respond_to?(:product_zzz)\nputs 1.respond_to?(:ceildiv) && Integer.method_defined?(:bit_zzz)\nputs ObjectSpace.respond_to?(:garbage_collect)\nputs Kernel.respond_to?(:trace_var)\n",
		"method_defined": "puts Module.method_defined?(:refinements)\n",
		"const_defined":  "puts Object.const_defined?(:Ractor)\n",
		"constant":       "puts Process::CLOCK_BOOTTIME\n",
		"method":         "m = Module.instance_method(:refine)\n",
	} {
		t.Run(name, func(t *testing.T) {
			vf := writeVF(t, src)
			_, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
			var e *Error
			if !errors.As(err, &e) || e.Kind != "builtin" || !strings.Contains(e.Message, "needs more than the built-in Ruby") {
				t.Fatalf("err = %v", err)
			}
		})
	}
	t.Run("fallback", func(t *testing.T) {
		marker := fakeHostRuby(t)
		vf := writeVF(t, "module R; refine(String) { def hi = 'hi' }; end\nusing R\nVagrant.configure('2') { |c| c.vm.box = 'x'.hi }\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin"})
		if err != nil || !exists(marker) || cfg.Machines[0].Box != "from-host" {
			t.Fatalf("err = %v, ran = %v", err, exists(marker))
		}
	})
	// A name that Ruby doesn't have either is a mistake in the Vagrantfile: no other Ruby.
	t.Run("typo", func(t *testing.T) {
		marker := fakeHostRuby(t)
		vf := writeVF(t, "puts 'a'.respond_to?(:zzzz_nothing)\nputs Object.const_defined?(:ZzzzNothing)\nputs String.method_defined?(:zzzz_nothing)\n")
		var out strings.Builder
		_, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin", Out: &out})
		if err != nil || exists(marker) || out.String() != "false\nfalse\nfalse\n" {
			t.Fatalf("err = %v, ran = %v, out = %q", err, exists(marker), out.String())
		}
	})
}

// case/in in mruby 4.1.1 gives wrong answers (the subject is overwritten, a value without
// #deconstruct raises, variables bound in a block are lost): codegen_pattern was replaced. These are
// the cases that failed.
func TestPatternMatchingRegression(t *testing.T) {
	needBuiltin(t)
	vf := writeVF(t, `
def a(h); case h; in { r: String => x } then x; end; end
puts a({ r: "a" })
def b(h)
  case h
  in { r: "a", s: 9 } then 1
  in { r: } then r
  end
end
puts b({ r: "a" })
def c(v)
  case v
  in [] then :e
  in [x] then :one
  in Integer | Float then :num
  in nil then :nil
  else :else
  end
end
puts [c(1), c(2.5), c(nil), c([]), c([1]), c("s")].inspect
x = { n: { m: 5 } }
x => { n: { m: } }
puts m == 5
puts (x in { n: Hash })
[[1, [2, 3]]].each { |q| q => [a1, [b1, *c1]]; puts [a1, b1, c1].inspect }
begin
  case [1, 2]
  in [Integer => i] then 1
  end
rescue NoMatchingPatternError => e
  puts e.message
end
begin
  { a: 1 } => { b: }
rescue NoMatchingPatternKeyError => e
  puts e.message, e.key.inspect
end
Vagrant.configure('2') { |c| c.vm.box = 'b' }
`)
	var out strings.Builder
	_, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only", Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	want := "a\na\n[:num, :num, :nil, :e, :one, :else]\ntrue\ntrue\n[1, 2, [3]]\n" +
		"[1, 2]: [1, 2] length mismatch (given 2, expected 1)\n{a: 1}: key not found: :b\n:b\n"
	if out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}

// Wrong answers of mruby that were found by comparing with Ruby (see test/vagrantfile/syntax): each
// of these gave another result without an error.
func TestMrubyWrongAnswersFixed(t *testing.T) {
	needBuiltin(t)
	vf := writeVF(t, `
class P1; def hi(k: 1); k; end; end
class P2 < P1; def hi(k: 2); super; end; end
puts P2.new.hi(k: 3)
begin; raise 'a'; rescue; begin; raise 'b'; rescue => e; puts e.cause.message; end; end
begin; raise 'x'; rescue; end
p $!
def f; begin; raise 'z'; rescue; return 1; end; end
f; p $!
o = Object.new; def o.to_ary; [7, 8]; end
a, b = o; p [a, b]
def g; :ok; end; e = {}; p g(**e), g(**nil)
p defined?(nil), defined?(::String), defined?(a && b)
p(nil&.x ||= 5)
p Hash[:"a b", 1, :c, 2]
p({a: 1}.to_h { |k, v| [v, k] })
p [1, 2, 3].pop(2), (1..3.5).to_a
p SystemCallError.new(2).class, Errno::EACCES::Errno
`)
	var out strings.Builder
	if _, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only", Out: &out}); err != nil {
		t.Fatal(err)
	}
	want := "3\na\nnil\nnil\n[7, 8]\n:ok\n:ok\n\"nil\"\n\"constant\"\n\"expression\"\nnil\n" +
		"{\"a b\": 1, c: 2}\n{1 => :a}\n[2, 3]\n[1, 2, 3]\nErrno::ENOENT\n13\n"
	if out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	// defined? of what the compiler can't answer is not answered with nil: another Ruby does it
	vf2 := writeVF(t, "p defined?(String.new)\n")
	_, err := Load(context.Background(), Options{Path: vf2, Interpreter: "builtin-only"})
	if err == nil {
		t.Error("defined?(String.new) was answered")
	}
}
