package vagrantfile

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/mruby"
)

// TestCore runs the scripts of testdata/core with the built-in Ruby and with the computer's Ruby,
// and compares what they print with testdata/core/NAME.out. The .out files are made by Ruby 3.4
// (test/vagrantfile/run.sh --update); every Ruby that is supported must print the same, so that
// the built-in Ruby is held to what Ruby does. A script starts with `# ruby>=3.0` when older Rubies
// can't run it, and has `# ruby<4.0` on a line of its own when newer ones print something else. The file _helper.rb is put in front of every script.
func TestCore(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("testdata", "core", "*.rb"))
	helper, err := os.ReadFile(filepath.Join("testdata", "core", "_helper.rb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".rb")
		if strings.HasPrefix(name, "_") {
			continue
		}
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(helper) + "\n" + string(body)
		golden := strings.TrimSuffix(f, ".rb") + ".out"
		for _, interp := range []string{"host", "builtin-only"} {
			t.Run(interp+"/"+name, func(t *testing.T) {
				needInterp(t, interp)
				if *update && interp != "host" {
					t.Skip("the golden files are made by the computer's Ruby")
				}
				dir := t.TempDir()
				path := filepath.Join(dir, name+".rb")
				if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
					t.Fatal(err)
				}
				var got string
				if interp == "host" {
					var skip bool
					got, skip = runHostScript(t, path, string(body))
					if skip {
						t.Skip("this Ruby is too old for the script")
					}
				} else {
					got = runBuiltinScript(t, path, src)
				}
				if *update {
					if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
						t.Fatal(err)
					}
					return
				}
				want, err := os.ReadFile(golden)
				if err != nil {
					t.Fatalf("%v (run test/vagrantfile/run.sh --update to create it)", err)
				}
				if got != string(want) {
					t.Errorf("%s: output differs from %s:\n%s", interp, golden, lineDiff(string(want), got))
				}
			})
		}
	}
}

// belowVersion is `# ruby<4.0` on a line of its own near the top: the script is for older Rubies only.
var belowVersion = regexp.MustCompile(`(?m)^# ruby<(\d+\.\d+)$`)

var needVersion = regexp.MustCompile(`(?m)\A# ruby>=(\d+)\.(\d+)`)

// runHostScript runs the script with Ruby. skip is true when the script wants a newer Ruby.
func runHostScript(t *testing.T, path, body string) (out string, skip bool) {
	t.Helper()
	ruby, err := exec.LookPath("ruby")
	if err != nil {
		t.Skip("no Ruby")
	}
	vo, err := exec.Command(ruby, "-e", "print RUBY_VERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	if m := needVersion.FindStringSubmatch(body); m != nil {
		var maj, min int
		for i, c := range strings.Split(string(vo), ".")[:2] {
			n := 0
			for _, d := range c {
				n = n*10 + int(d-'0')
			}
			if i == 0 {
				maj = n
			} else {
				min = n
			}
		}
		wantMaj, wantMin := atoi(m[1]), atoi(m[2])
		if maj < wantMaj || maj == wantMaj && min < wantMin {
			return "", true
		}
	}
	if m := belowVersion.FindStringSubmatch(body); m != nil && !versionLess(strings.TrimSpace(string(vo)), m[1]) {
		return "", true // the script is for Rubies older than this one
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ruby, path)
	cmd.Env = append(os.Environ(), "LANG=C.UTF-8", "LC_ALL=C.UTF-8", "TZ=UTC")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ruby: %v\n%s", err, stderr.String())
	}
	return stdout.String(), false
}

func atoi(s string) int {
	n := 0
	for _, d := range s {
		n = n*10 + int(d-'0')
	}
	return n
}

// runBuiltinScript runs a script right after the prelude, without the Vagrantfile loader.
func runBuiltinScript(t *testing.T, path, src string) string {
	t.Helper()
	b := &builtinRun{ctx: context.Background(), path: path, dir: filepath.Dir(path), env: append(os.Environ(), "LANG=C.UTF-8", "LC_ALL=C.UTF-8", "TZ=UTC")}
	var out, errOut bytes.Buffer
	b.out = &heldWriter{out: &out}
	b.out.commit()
	b.errOut = &errOut
	fsys, err := mruby.HostFS("/")
	if err != nil {
		t.Fatal(err)
	}
	vm, err := mruby.New(mruby.Config{
		Units: []mruby.Unit{{Name: "<internal:prelude>", Source: preludeRB}, {Name: path, Source: src}},
		Host:  b.hostCall, Args: []string{path}, Env: b.env, FS: fsys, Stdout: &out, Stderr: &errOut,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := vm.Run(ctx); err != nil {
		t.Fatalf("built-in Ruby: %v\n%s", err, errOut.String())
	}
	return out.String()
}

// lineDiff shows the lines that differ.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var sb strings.Builder
	n := 0
	for i := 0; i < len(w) || i < len(g); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			sb.WriteString("line " + itoa(i+1) + ":\n  want " + a + "\n  got  " + b + "\n")
			if n++; n >= 25 {
				sb.WriteString("...\n")
				break
			}
		}
	}
	return sb.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var s []byte
	for ; n > 0; n /= 10 {
		s = append([]byte{byte('0' + n%10)}, s...)
	}
	return string(s)
}

// TestMissingIsDetected: what Ruby has and the built-in Ruby doesn't must be noticed (so that the
// computer's Ruby can be used), not answered with something else. Each line of testdata/missing.txt
// is a program that needs something the built-in Ruby lacks.
func TestMissingIsDetected(t *testing.T) {
	needInterp(t, "builtin-only")
	data, err := os.ReadFile(filepath.Join("testdata", "missing.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		t.Run(itoa(i+1), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "Vagrantfile")
			if err := os.WriteFile(path, []byte("Vagrant.configure('2') do |config|\n"+line+"\nend\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			res, err := runBuiltin(context.Background(), Options{Path: path, Out: &out}, path)
			if err != nil && res == nil {
				t.Fatal(err)
			}
			noted := len(res.missing) > 0
			if res.env != nil && res.env.Error != nil {
				k, c := res.env.Error.Kind, res.env.Error.Class
				noted = noted || k == "syntax" || c == "LoadError" || c == "RegexpError"
			}
			if !noted {
				t.Errorf("%q: nothing was noted as missing; it printed %q (%+v)", line, out.String(), res.env)
			}
		})
	}
}
