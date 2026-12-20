package vagrantfile

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeRuby writes a shell script that stands in for ruby, so that the plumbing
// of Load is tested without Ruby: how the process is started, what it
// receives on file descriptors 0 to 4 and how its answers are read.
func fakeRuby(t *testing.T, body string) (ruby, vagrantfile string) {
	t.Helper()
	dir := t.TempDir()
	ruby = filepath.Join(dir, "ruby")
	if err := os.WriteFile(ruby, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	vagrantfile = filepath.Join(dir, "Vagrantfile")
	if err := os.WriteFile(vagrantfile, []byte("# fake\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return ruby, vagrantfile
}

func TestFakePlumbing(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "loader.rb")
	ruby, vf := fakeRuby(t, `
cat <&4 > "`+dump+`"
pwd >&2
echo "argv: $*" >&2
echo "to stdout"
echo '{"ok":true,"config":{"machines":[{"name":"default","autostart":true,"cpus":2}]}}' >&3
`)
	var out bytes.Buffer
	cfg, err := Load(context.Background(), Options{Path: vf, Args: []string{"up", "--no-provision"}, Ruby: ruby, Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Machines) != 1 || cfg.Machines[0].CPUs == nil || *cfg.Machines[0].CPUs != 2 {
		t.Fatalf("config = %+v", cfg)
	}
	got, _ := os.ReadFile(dump)
	if string(got) != loaderRB || len(got) == 0 {
		t.Errorf("the loader sent on fd 4 is %d bytes, want %d", len(got), len(loaderRB))
	}
	o := out.String()
	if !strings.Contains(o, "to stdout") {
		t.Errorf("output %q misses the Vagrantfile's stdout", o)
	}
	if !strings.Contains(o, filepath.Dir(vf)) {
		t.Errorf("the working directory is not the Vagrantfile's: %q", o)
	}
	if !strings.Contains(o, vf+" up --no-provision") {
		t.Errorf("arguments not passed after the path: %q", o)
	}
	if strings.Contains(o, `"ok"`) {
		t.Errorf("the result leaked into the output: %q", o)
	}
}

func TestFakeEnv(t *testing.T) {
	ruby, vf := fakeRuby(t, `
echo "{\"ok\":true,\"config\":{\"machines\":[{\"name\":\"$GREETING\"}]}}" >&3
`)
	cfg, err := Load(context.Background(), Options{Path: vf, Ruby: ruby, Env: []string{"GREETING=hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Machines[0].Name != "hi" {
		t.Fatalf("name = %q", cfg.Machines[0].Name)
	}
}

func TestFakeNoRuby(t *testing.T) {
	_, vf := fakeRuby(t, "")
	_, err := Load(context.Background(), Options{Path: vf, Ruby: "/nonexistent/ruby"})
	if !errors.Is(err, ErrNoRuby) {
		t.Fatalf("err = %v", err)
	}
}

func TestFakeTooOld(t *testing.T) {
	ruby, vf := fakeRuby(t, `printf 2.5.9 >&3; exit 87`)
	_, err := Load(context.Background(), Options{Path: vf, Ruby: ruby})
	if !errors.Is(err, ErrNoRuby) || !strings.Contains(err.Error(), "2.5.9") {
		t.Fatalf("err = %v", err)
	}
}

func TestFakeError(t *testing.T) {
	ruby, vf := fakeRuby(t, `
echo '{"ok":false,"error":{"kind":"exception","class":"KeyError","file":"/x/Vagrantfile","line":7,"message":"nope","backtrace":["/x/Vagrantfile:7:in x"]}}' >&3
`)
	_, err := Load(context.Background(), Options{Path: vf, Ruby: ruby})
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v", err)
	}
	if e.Line != 7 || e.File != "/x/Vagrantfile" || e.Message != "nope" || len(e.Backtrace) != 1 {
		t.Fatalf("error = %+v", e)
	}
	if got, want := e.Error(), "/x/Vagrantfile:7: nope (KeyError)"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestFakeNoResult(t *testing.T) {
	ruby, vf := fakeRuby(t, `echo boom >&2; exit 3`)
	var out bytes.Buffer
	_, err := Load(context.Background(), Options{Path: vf, Ruby: ruby, Out: &out})
	if err == nil || !strings.Contains(err.Error(), "without a result") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out.String(), "boom") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestFakeUnknownField(t *testing.T) {
	ruby, vf := fakeRuby(t, `echo '{"ok":true,"config":{"machines":[],"surprise":1}}' >&3`)
	_, err := Load(context.Background(), Options{Path: vf, Ruby: ruby})
	if err == nil {
		t.Fatal("a field that Go doesn't know was accepted")
	}
}

func TestFakeCancel(t *testing.T) {
	ruby, vf := fakeRuby(t, `exec sleep 60`)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Load(ctx, Options{Path: vf, Ruby: ruby})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestMissingVagrantfile(t *testing.T) {
	_, err := Load(context.Background(), Options{Path: filepath.Join(t.TempDir(), "Vagrantfile")})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
}
