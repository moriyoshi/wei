package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type recordedCmd struct {
	env  []string
	name string
	args []string
}

// TestPodmanOnlyNamesItsOwnObjects: whatever the delegate does with podman, it
// is to the environment's own container, and never anything that could reach the
// user's other containers, images or volumes.
func TestPodmanOnlyNamesItsOwnObjects(t *testing.T) {
	var cmds []recordedCmd
	p := NewPodman(PodmanOptions{
		Root: "/repo", Runner: "/repo/build/e2e/runner", Scenarios: "/repo/e2e/scenarios", OutDir: t.TempDir(),
		Out: io.Discard, Err: io.Discard,
		Run: func(_ context.Context, env []string, _, _ io.Writer, name string, args ...string) (int, error) {
			cmds = append(cmds, recordedCmd{env, name, args})
			return 0, nil
		},
	})
	ctx := context.Background()
	if err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, []string{"--repeat", "2", "api_lifecycle"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Down(ctx); err != nil {
		t.Fatal(err)
	}

	forbidden := map[string]bool{"system": true, "prune": true, "rm": true, "rmi": true, "kill": true, "volume": true,
		"image": true, "network": true, "pod": true, "machine": true, "run": true, "create": true, "build": true, "pull": true}
	var sawBoot bool
	for _, c := range cmds {
		line := c.name + " " + strings.Join(c.args, " ")
		switch {
		case strings.HasSuffix(c.name, "run.sh"):
			sawBoot = true
			if strings.Contains(strings.Join(c.env, " "), "TEST_BIN") || line != "--boot" && !strings.HasSuffix(line, " --boot") {
				t.Errorf("the boot script must only boot, with no test binary: %s %v", line, c.env)
			}
		case c.name == "podman":
			if len(c.args) == 0 || forbidden[c.args[0]] {
				t.Errorf("podman verb %q is not allowed: %s", c.args, line)
			}
			if !strings.Contains(line, PodmanContainer) {
				t.Errorf("a podman command that does not name the test environment's container: %s", line)
			}
			for _, a := range c.args {
				if strings.Contains(a, "kenall") || a == "--all" || a == "-a" {
					t.Errorf("suspicious argument %q in %s", a, line)
				}
			}
		default:
			t.Errorf("unexpected command %s", line)
		}
	}
	if !sawBoot {
		t.Error("the environment was never started")
	}
	// The inner run uses the host target inside the container, with the passed-through arguments.
	var inner string
	for _, c := range cmds {
		if c.name == "podman" && c.args[0] == "exec" && strings.Contains(strings.Join(c.args, " "), "wei-e2e") && strings.Contains(strings.Join(c.args, " "), "--target") {
			inner = strings.Join(c.args, " ")
		}
	}
	for _, want := range []string{"--target host", "--scenarios " + podmanGuestDir + "/scenarios", "--repeat 2", "api_lifecycle"} {
		if !strings.Contains(inner, want) {
			t.Errorf("the inner command lacks %q: %s", want, inner)
		}
	}
	last := cmds[len(cmds)-1]
	if strings.Join(last.args, " ") != "stop -t 20 "+PodmanContainer {
		t.Errorf("the environment is stopped with: %v", last.args)
	}
}

func TestPodmanKeepLeavesTheContainer(t *testing.T) {
	var cmds []recordedCmd
	p := NewPodman(PodmanOptions{Keep: true, Out: io.Discard, Err: io.Discard,
		Run: func(_ context.Context, env []string, _, _ io.Writer, name string, args ...string) (int, error) {
			cmds = append(cmds, recordedCmd{env, name, args})
			return 0, nil
		}})
	if err := p.Down(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 0 {
		t.Errorf("--keep must not stop anything: %v", cmds)
	}
}

// TestBootScriptImageKeyAndMounts runs test/incus/run.sh with a podman that only
// writes down what it is asked. The image is rebuilt when the Containerfile
// changes, not only when the package does (a tool added to the image was
// ignored for a whole run before), and the Incus volume is mounted with suid,
// because sudo, a setuid program, does not work in a machine on a nosuid mount
// as it does on an ordinary Incus.
func TestBootScriptImageKeyAndMounts(t *testing.T) {
	root := t.TempDir()
	mk := func(rel, content string, mode os.FileMode) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	src := func(rel string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	mk("test/incus/run.sh", src("test/incus/run.sh"), 0o755)
	mk("test/incus/Containerfile", "FROM scratch\n# one\n", 0o644)
	mk("packaging/wsl/Containerfile", "ARG ZABBLY_KEY_URL=https://example.invalid/key\nARG ZABBLY_KEY_FPR=ABCD\n", 0o644)
	mk("packaging/wsl/incus-version.txt", "1:1.0\n", 0o644)
	mk("pkg/wei.deb", "package bytes", 0o644)
	state := filepath.Join(root, "state")
	log := filepath.Join(root, "podman.log")
	mk("bin/podman", `#!/bin/bash
echo "$*" >> "$PODMAN_LOG"
case "$1 $2" in
  "image inspect") cat "$PODMAN_STATE/label" 2>/dev/null; exit 0 ;;
  "container exists") exit 1 ;;
  "inspect -f") echo true; exit 0 ;;
  "exec wei-test-env") case "$*" in *is-system-running*) echo running ;; esac; exit 0 ;;
esac
if [ "$1" = build ]; then
  for a in "$@"; do case $a in wei-test.deb=*) echo "${a#*=}" > "$PODMAN_STATE/label" ;; esac; done
fi
exit 0
`, 0o755)
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	boot := func() string {
		os.Remove(log)
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", filepath.Join(root, "test/incus/run.sh"), "--boot")
		cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"), "PODMAN_LOG="+log, "PODMAN_STATE="+state,
			"DEB="+filepath.Join(root, "pkg/wei.deb"), "OUT="+filepath.Join(root, "out"))
		cmd.Run() // what happens after the container starts is not what is tested
		b, _ := os.ReadFile(log)
		return string(b)
	}
	built := func(calls string) bool { return strings.Contains(calls, "build ") }

	if calls := boot(); !built(calls) {
		t.Fatalf("the first boot didn't build the image:\n%s", calls)
	} else if !strings.Contains(calls, "--mount type=volume,destination=/var/lib/incus,suid") {
		t.Errorf("the Incus volume is not mounted with suid:\n%s", calls)
	}
	if calls := boot(); built(calls) {
		t.Errorf("nothing changed, and the image was built again:\n%s", calls)
	}
	mk("test/incus/Containerfile", "FROM scratch\n# one\nRUN true\n", 0o644)
	if calls := boot(); !built(calls) {
		t.Errorf("the Containerfile changed, and the image was not built:\n%s", calls)
	}
	mk("pkg/wei.deb", "other package bytes", 0o644)
	if calls := boot(); !built(calls) {
		t.Errorf("the package changed, and the image was not built:\n%s", calls)
	}
}

// A run says which package it tests (its checksum and build time), and refuses to go on when the image the
// environment was made from carries the label of another one: a package replaced while a run was queued.
func TestPodmanLogsThePackageAndChecksTheImageIsMadeFromIt(t *testing.T) {
	root := t.TempDir()
	for rel, content := range map[string]string{
		"build/e2e/pkg/wei_0~dev_amd64.deb": "package bytes",
		"test/incus/Containerfile":          "FROM scratch\n",
	} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pkgSum := sha256.Sum256([]byte("package bytes"))
	key := sha256.Sum256([]byte("package bytesFROM scratch\n"))
	up := func(label string) (string, error) {
		var out bytes.Buffer
		p := NewPodman(PodmanOptions{
			Root: root, Runner: "/r", Scenarios: "/s", OutDir: t.TempDir(), Out: &out, Err: io.Discard,
			Run: func(_ context.Context, _ []string, stdout, _ io.Writer, name string, args ...string) (int, error) {
				if name == "podman" && len(args) > 1 && args[0] == "image" && args[1] == "inspect" {
					io.WriteString(stdout, label+"\n")
				}
				return 0, nil
			},
		})
		err := p.Up(context.Background())
		return out.String(), err
	}
	out, err := up(hex.EncodeToString(key[:]))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "sha256 "+hex.EncodeToString(pkgSum[:])) || !strings.Contains(out, "built 20") {
		t.Errorf("the log does not say which package is tested:\n%s", out)
	}
	if _, err := up("0123456789abcdef"); err == nil || !strings.Contains(err.Error(), "another package") {
		t.Errorf("an image made from another package was accepted: %v", err)
	}
}
