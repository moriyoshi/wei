package mruby

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func needEngine(t *testing.T) {
	t.Helper()
	if !Available && os.Getenv("WEI_REQUIRE_BUILTIN") == "1" {
		t.Fatal("WEI_REQUIRE_BUILTIN=1, but this build has no mruby engine (race detector?)")
	}
	if !Available {
		t.Skip("the mruby engine is not compiled into race-detector builds (see engine_race.go); run go test without -race")
	}
}

func run(t *testing.T, cfg Config) (string, error) {
	t.Helper()
	needEngine(t)
	var out bytes.Buffer
	if cfg.Stdout == nil {
		cfg.Stdout = &out
	}
	if cfg.Stderr == nil {
		cfg.Stderr = &out
	}
	v, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	err = v.Run(context.Background())
	return out.String(), err
}

func TestHello(t *testing.T) {
	out, err := run(t, Config{Units: []Unit{{"hello.rb", `puts "hello #{1 + 2}"`}}})
	if err != nil || out != "hello 3\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestHostCall(t *testing.T) {
	var got []string
	out, err := run(t, Config{
		Units: []Unit{{"a.rb", `
puts Host.call("echo", "abc")
big = Host.call("big", "")
puts big.size
begin
  Host.call("fail", "")
rescue => e
  puts "failed: #{e.message}"
end`}},
		Host: func(op string, in []byte) ([]byte, error) {
			got = append(got, op)
			switch op {
			case "echo":
				return append([]byte("echo:"), in...), nil
			case "big":
				return bytes.Repeat([]byte("x"), 100000), nil
			}
			return nil, errors.New("nope")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "echo:abc\n100000\nfailed: nope\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUncaught(t *testing.T) {
	_, err := run(t, Config{Units: []Unit{{"boom.rb", `raise "bad thing"`}}})
	var f *FatalError
	if !errors.As(err, &f) || !strings.Contains(f.Message, "bad thing") {
		t.Fatalf("err=%v", err)
	}
}

func TestStepLimit(t *testing.T) {
	_, err := run(t, Config{StepLimit: 5_000_000, Units: []Unit{{"loop.rb", `loop { }`}}})
	if !errors.Is(err, ErrStepLimit) {
		t.Fatalf("err=%v", err)
	}
}

func TestInterrupt(t *testing.T) {
	needEngine(t)
	v, _ := New(Config{Units: []Unit{{"loop.rb", `i = 0; loop { i += 1 }`}}})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := v.Run(ctx)
	if !errors.Is(err, ErrInterrupted) {
		t.Fatalf("err=%v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestMemoryLimit(t *testing.T) {
	out, err := run(t, Config{MemoryLimit: 64 << 20, Units: []Unit{{"mem.rb", `
begin
  a = []
  100.times { a << ("x" * 1_000_000) }
  puts "no limit"
rescue NoMemoryError => e
  puts "NoMemoryError"
end`}}})
	if err != nil || out != "NoMemoryError\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestDeepRecursion(t *testing.T) {
	out, err := run(t, Config{Units: []Unit{{"rec.rb", `
def f(n); f(n + 1); end
begin
  f(0)
rescue SystemStackError => e
  puts "stack: #{e.class}"
end`}}})
	if err != nil || out != "stack: SystemStackError\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestNothingByDefault(t *testing.T) {
	out, err := run(t, Config{Units: []Unit{{"x.rb", `
puts ENV["HOME"].inspect
puts (File.exist?("/etc/passwd") rescue "error")
puts ARGV.inspect
puts $stdin.read.inspect`}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(out)
}
