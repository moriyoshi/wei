package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The podman target is not run in this process. The environment in test/incus
// is a rootless podman container with systemd, a real Incus and the
// wei package; scenarios run INSIDE it, by this same program with
// --target host (which, seeing the environment's marker file, calls itself
// "podman"). This file is the outside half: it brings the container up, copies
// the runner and the scenarios in, runs it, brings the reports back and
// stops the container.
//
// It only ever names the objects the test environment owns, by exact name,
// and never runs podman commands that act on anything else.

// Names of the objects of the test environment (see test/incus/run.sh).
const (
	PodmanContainer = "wei-test-env"
	PodmanImage     = "localhost/wei-test-env:latest"
	PodmanVolume    = "wei-test-images"

	podmanGuestDir = "/opt/incus-test"
	// PodmanCLIPath is where the command line is copied to inside the container.
	PodmanCLIPath = podmanGuestDir + "/wei"
	podmanOutDir  = "/var/log/incus-test/e2e"
)

// CmdRunner runs a command; tests replace it to see what would run.
type CmdRunner func(ctx context.Context, env []string, stdout, stderr io.Writer, name string, args ...string) (int, error)

// PodmanOptions configures the delegate.
type PodmanOptions struct {
	Root      string // the repository
	Runner    string // static linux binary of wei-e2e to run inside
	CLI       string // static linux binary of the wei command line ("" for none)
	Scenarios string // the scenarios directory to copy in
	OutDir    string // where the reports go on this machine
	// Browser is the driver of the browser container this runner started, handed
	// to the inner runner; BrowserMissing says why there is none.
	Browser        *BrowserEndpoint
	BrowserMissing string
	Keep           bool // leave the container running afterwards
	Reuse          bool // use the container a --keep run left
	Out            io.Writer
	Err            io.Writer
	Run            CmdRunner
}

// Podman is the outside half of the podman target.
type Podman struct{ o PodmanOptions }

// NewPodman returns the delegate.
func NewPodman(o PodmanOptions) *Podman {
	if o.Run == nil {
		o.Run = execRunner
	}
	if o.Out == nil {
		o.Out = os.Stdout
	}
	if o.Err == nil {
		o.Err = os.Stderr
	}
	return &Podman{o: o}
}

func execRunner(ctx context.Context, env []string, stdout, stderr io.Writer, name string, args ...string) (int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Stdin = nil
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), nil
	}
	return 0, err
}

// Preflight says what the outside half needs.
func (p *Podman) Preflight(ctx context.Context) []Check {
	var out []Check
	add := func(n string, ok bool, d string) { out = append(out, Check{Name: n, OK: ok, Detail: d}) }
	_, err := exec.LookPath("podman")
	add("podman", err == nil, errDetail(err, "found"))
	st, err := os.Stat(p.o.Runner)
	add("runner binary for the container", err == nil && st.Mode()&0o111 != 0, errDetail(err, p.o.Runner+" (build it with make e2e-bin)"))
	_, err = os.Stat(p.o.Scenarios)
	add("scenarios", err == nil, errDetail(err, p.o.Scenarios))
	add("wei package", p.deb() != "" || p.o.Reuse, "build/e2e/pkg/*.deb (make e2e-pkg)")
	if p.o.Reuse {
		code, _ := p.o.Run(ctx, nil, io.Discard, io.Discard, "podman", "container", "exists", PodmanContainer)
		add("the kept environment", code == 0, PodmanContainer+" must be running (start one with --keep)")
	}
	return out
}

// deb is the newest package that make e2e-pkg built, or "".
func (p *Podman) deb() string {
	debs, _ := filepath.Glob(filepath.Join(p.o.Root, "build/e2e/pkg/wei_*_amd64.deb"))
	var best string
	var when time.Time
	for _, d := range debs {
		if st, err := os.Stat(d); err == nil && st.ModTime().After(when) {
			best, when = d, st.ModTime()
		}
	}
	return best
}

// obiDeb is the newest optional package wei-obi (OBI and its helper) in the folder of the wei package, or "": make e2e-pkg builds it beside it, and
// run.sh installs it in the image when it is there.
func obiDeb(deb string) string {
	debs, _ := filepath.Glob(filepath.Join(filepath.Dir(deb), "wei-obi_*_amd64.deb"))
	var best string
	var when time.Time
	for _, d := range debs {
		if st, err := os.Stat(d); err == nil && st.ModTime().After(when) {
			best, when = d, st.ModTime()
		}
	}
	return best
}

// debSum is the sha256 of the package, and the key run.sh gives the image made from it (the package, the optional
// package wei-obi beside it, and the Containerfile together, in that order).
func (p *Podman) debSum(deb string) (sum, key string, err error) {
	if deb == "" {
		return "", "", nil
	}
	b, err := os.ReadFile(deb)
	if err != nil {
		return "", "", err
	}
	all := append([]byte{}, b...)
	if obi := obiDeb(deb); obi != "" {
		ob, err := os.ReadFile(obi)
		if err != nil {
			return "", "", err
		}
		all = append(all, ob...)
	}
	cf, err := os.ReadFile(filepath.Join(p.o.Root, "test/incus/Containerfile"))
	if err != nil {
		return "", "", err
	}
	h := sha256.Sum256(b)
	k := sha256.Sum256(append(all, cf...))
	return hex.EncodeToString(h[:]), hex.EncodeToString(k[:]), nil
}

func (p *Podman) podman(ctx context.Context, args ...string) (int, error) {
	return p.o.Run(ctx, nil, p.o.Out, p.o.Err, "podman", args...)
}

// Up builds the image if needed and starts the environment (or checks the kept
// one is running), then copies the runner and scenarios in.
func (p *Podman) Up(ctx context.Context) error {
	if !p.o.Reuse {
		// test/incus/run.sh owns the image and the container; --boot starts
		// them, installs its scripts and runs no tests. Its logs go beside
		// ours, and the package is the one `make e2e-pkg` built.
		env := []string{"OUT=" + filepath.Join(p.o.OutDir, "env")}
		deb := p.deb()
		if deb != "" {
			env = append(env, "DEB="+deb)
		}
		// Which package this run tests: it is the first thing in the log, because a package that was replaced by
		// another one while a run was queued is otherwise found only by its behaviour.
		sum, key, err := p.debSum(deb)
		if err != nil {
			return err
		}
		if deb != "" {
			st, _ := os.Stat(deb)
			fmt.Fprintf(p.o.Out, "== package %s sha256 %s, %d bytes, built %s\n", deb, sum, st.Size(), st.ModTime().Format("2006-01-02 15:04:05 MST"))
			if obi := obiDeb(deb); obi != "" {
				fmt.Fprintf(p.o.Out, "== and the optional package %s\n", obi)
			}
		}
		code, err := p.o.Run(ctx, env, p.o.Out, p.o.Err, filepath.Join(p.o.Root, "test/incus/run.sh"), "--boot")
		if err != nil || code != 0 {
			return fmt.Errorf("starting the environment failed (test/incus/run.sh exit %d): %v", code, err)
		}
		// The image says which package it was made from (a label, which run.sh sets from the package and the
		// Containerfile); a different one means this run would test another package than the one logged above.
		if key != "" {
			var label bytes.Buffer
			if code, err := p.o.Run(ctx, nil, &label, io.Discard, "podman", "image", "inspect", "-f", `{{index .Labels "wei-test.deb"}}`, PodmanImage); err != nil || code != 0 {
				return fmt.Errorf("reading the label of %s: exit %d: %v", PodmanImage, code, err)
			}
			if got := strings.TrimSpace(label.String()); got != key {
				return fmt.Errorf("the environment's image was made from another package than %s (label %.12s, expected %.12s): rebuild it by running again after the package is final", deb, got, key)
			}
			fmt.Fprintf(p.o.Out, "== the environment's image is made from that package (label %.12s)\n", key)
		}
	}
	for _, a := range [][]string{
		{"exec", PodmanContainer, "mkdir", "-p", podmanGuestDir},
		{"exec", PodmanContainer, "rm", "-rf", podmanGuestDir + "/scenarios", podmanOutDir},
		{"cp", p.o.Runner, PodmanContainer + ":" + podmanGuestDir + "/wei-e2e"},
		{"cp", p.o.Scenarios, PodmanContainer + ":" + podmanGuestDir + "/scenarios"},
		{"exec", PodmanContainer, "chmod", "+x", podmanGuestDir + "/wei-e2e"},
	} {
		if code, err := p.podman(ctx, a...); err != nil || code != 0 {
			return fmt.Errorf("podman %s: exit %d: %v", strings.Join(a, " "), code, err)
		}
	}
	// The host program of the tailnet scenarios, if the runner's folder has one (make e2e-runner builds it).
	if prog := filepath.Join(filepath.Dir(p.o.Runner), "wei-tailscale"); regularFile(prog) {
		for _, a := range [][]string{
			{"cp", prog, PodmanContainer + ":" + podmanGuestDir + "/wei-tailscale"},
			{"exec", PodmanContainer, "chmod", "+x", podmanGuestDir + "/wei-tailscale"},
		} {
			if code, err := p.podman(ctx, a...); err != nil || code != 0 {
				return fmt.Errorf("podman %s: exit %d: %v", strings.Join(a, " "), code, err)
			}
		}
	}
	// The static program of the test build, which a third-party package for a real Incus carries (plugin_pack(program=True)).
	if regularFile(pluginProgramPath) {
		for _, a := range [][]string{
			{"cp", pluginProgramPath, PodmanContainer + ":" + podmanGuestDir + "/wei-plugin-test"},
			{"exec", PodmanContainer, "chmod", "+x", podmanGuestDir + "/wei-plugin-test"},
		} {
			if code, err := p.podman(ctx, a...); err != nil || code != 0 {
				return fmt.Errorf("podman %s: exit %d: %v", strings.Join(a, " "), code, err)
			}
		}
	}
	if p.o.CLI != "" {
		for _, a := range [][]string{
			{"cp", p.o.CLI, PodmanContainer + ":" + PodmanCLIPath},
			{"exec", PodmanContainer, "chmod", "+x", PodmanCLIPath},
		} {
			if code, err := p.podman(ctx, a...); err != nil || code != 0 {
				return fmt.Errorf("podman %s: exit %d: %v", strings.Join(a, " "), code, err)
			}
		}
	}
	return nil
}

// Run runs the runner inside with the arguments (which must not name a target
// or an output folder: Run adds them) and returns its exit code.
func (p *Podman) Run(ctx context.Context, args []string) (int, error) {
	inner := []string{
		"exec", "-e", "INCUS_SOCKET=/var/lib/incus/unix.socket", "-e", "INCUS_TEST_CAPS=/run/incus-test/caps.json",
		PodmanContainer, podmanGuestDir + "/wei-e2e",
		"--target", "host", "--scenarios", podmanGuestDir + "/scenarios", "--out", podmanOutDir,
	}
	var env []string
	if p.o.Browser != nil {
		// The secret is passed by name: it is in this process's environment, not on a command line.
		extra, e := p.o.Browser.EnvForInner()
		inner = append(append(inner[:1:1], extra...), inner[1:]...)
		env = e
	} else if p.o.BrowserMissing != "" {
		inner = append(append(inner[:1:1], "-e", browserMissingEnv+"="+p.o.BrowserMissing), inner[1:]...)
	}
	return p.o.Run(ctx, env, p.o.Out, p.o.Err, "podman", append(inner, args...)...)
}

// Collect copies the reports out, and caches the images Incus downloaded.
func (p *Podman) Collect(ctx context.Context) error {
	_, _ = p.podman(ctx, "exec", PodmanContainer, podmanGuestDir+"/envctl", "save-images")
	if err := os.MkdirAll(p.o.OutDir, 0o755); err != nil {
		return err
	}
	if code, _ := p.o.Run(ctx, nil, io.Discard, io.Discard, "podman", "exec", PodmanContainer, "test", "-d", podmanOutDir); code != 0 {
		return nil // the run stopped before it wrote anything
	}
	var errb bytes.Buffer
	code, err := p.o.Run(ctx, nil, io.Discard, &errb, "podman", "cp", PodmanContainer+":"+podmanOutDir+"/.", p.o.OutDir)
	if err != nil || code != 0 {
		return fmt.Errorf("copying the reports out: exit %d: %v %s", code, err, strings.TrimSpace(errb.String()))
	}
	return nil
}

// Down stops the environment unless --keep.
func (p *Podman) Down(ctx context.Context) error {
	if p.o.Keep {
		fmt.Fprintf(p.o.Err, "environment kept: podman exec -it -e INCUS_SOCKET=/var/lib/incus/unix.socket %s bash   (remove it: test/incus/run.sh --down)\n", PodmanContainer)
		return nil
	}
	_, err := p.podman(ctx, "stop", "-t", "20", PodmanContainer)
	return err
}

func regularFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}
