package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/client"
)

// The fake target starts weid-fake (the daemon built with the
// fakeengine tag) with --fake-engine on temporary
// paths: no Incus, no podman, ready in a moment. It checks the provisioning
// API's contract (requests, errors, operations, events) and the harness
// itself. It says NOTHING about Incus: the fake engine is a model that the
// real one is compared against, and passing against it proves only that the
// model and the scenario agree.

// FakeOptions configures the fake target.
type FakeOptions struct {
	// Daemon is the weid-fake binary: the shipped daemon has no
	// fake engine.
	Daemon string
	// StepDelay is how long each simulated step takes (default 20ms).
	StepDelay time.Duration
	// UI turns the web UI on (a loopback port the daemon picks), for scenarios
	// that drive a browser.
	UI bool
	// Keep leaves the temporary directory (and the daemon, if it still runs) alone at teardown.
	Keep bool
}

type fakeTarget struct {
	o    FakeOptions
	dir  string
	sock string
	log  *lineLog
	sb   *sandbox

	mu     sync.Mutex
	cmd    *exec.Cmd
	exited chan struct{}
	config string // path of the YAML file given as --config, "" for none
}

// NewFake returns the fake target.
func NewFake(o FakeOptions) Target {
	if o.StepDelay == 0 {
		o.StepDelay = 20 * time.Millisecond
	}
	return &fakeTarget{o: o, log: &lineLog{}, sb: &sandbox{}}
}

// egressCap2: the fake daemon is built with the seam (make daemon-fake); the program in the machine is python3.
func egressCap2() Cap {
	if _, err := exec.LookPath("python3"); err != nil {
		return Cap{Reason: "python3 is not installed (it plays the program in the machine)"}
	}
	return Cap{OK: true}
}

// EgressPaths implements egressPaths: where the fake daemon reads its origins, and where its engine says where the proxies are.
func (f *fakeTarget) EgressPaths() (string, string) {
	return filepath.Join(f.dir, "egress-origins"), filepath.Join(f.dir, "egress-proxies")
}

// MCPDir implements mcpPaths: where the fake engine says where each machine's MCP socket is.
func (f *fakeTarget) MCPDir() string { return filepath.Join(f.dir, "mcp-sockets") }

// PluginDir implements pluginPaths: where the fake engine says where each relay of a plugin is in a machine.
func (f *fakeTarget) PluginDir() string { return filepath.Join(f.dir, "plugin-sockets") }

// OTLPDir implements otlpPaths: where a scenario drops the requests an application in a machine sends (the fake engine takes them from there).
func (f *fakeTarget) OTLPDir() string { return filepath.Join(f.dir, "otlp-drops") }

// USBFile implements usbPaths: the JSON file the fake engine reads the host's USB devices from.
func (f *fakeTarget) USBFile() string { return filepath.Join(f.dir, "usb-host.json") }

// CatalogDir implements catalogPaths: the folder of the administrator's catalog entries (/etc/wei/catalogs on a real machine) that the
// fake daemon reads when it starts. It is always given to the daemon, so that the machine's own folder is never read by a test.
func (f *fakeTarget) CatalogDir() string { return filepath.Join(f.dir, "catalogs") }

// VolumesDir implements volumePaths: where the fake engine keeps each machine's file system and the socket of its guest agent's volumes.
func (f *fakeTarget) VolumesDir() string { return filepath.Join(f.dir, "vfs") }

func (f *fakeTarget) Name() string        { return "fake" }
func (f *fakeTarget) Kinds() []string     { return []string{"fake"} }
func (f *fakeTarget) Socket() string      { return f.sock }
func (f *fakeTarget) IncusSocket() string { return "" }

func (f *fakeTarget) Caps() Caps {
	no := func(why string) Cap { return Cap{Reason: why} }
	const fake = "the fake engine has no Incus"
	return Caps{
		CapIncus:         no(fake),
		CapUnprivileged:  no(fake),
		CapVM:            no(fake),
		CapBtrfs:         no(fake),
		CapCPUSet:        no(fake),
		CapInternet:      no(fake),
		CapReset:         no(fake),
		CapOSAPI:         no(fake),
		CapWindowsImage:  no(fake),
		CapTailnet:       no(fake),
		CapTailnetReal:   no(fake),
		CapEgress:        egressCap2(),
		CapSSHAgent:      sshAgentCap(),
		CapWindowsISO:    no(fake),
		CapDaemonControl: {OK: true},
		CapDaemonConfig:  {OK: true},
	}
}

func (f *fakeTarget) Preflight(ctx context.Context) []Check {
	var out []Check
	st, err := os.Stat(f.o.Daemon)
	switch {
	case f.o.Daemon == "":
		out = append(out, Check{Name: "weid binary", Detail: "not found: build it with `make daemon-fake` or pass --daemon"})
	case err != nil:
		out = append(out, Check{Name: "weid binary", Detail: err.Error()})
	case st.Mode()&0o111 == 0:
		out = append(out, Check{Name: "weid binary", Detail: f.o.Daemon + " is not executable"})
	default:
		res, _ := runLocal(ctx, nil, shJoin([]string{f.o.Daemon, "version"}))
		out = append(out, Check{Name: "weid binary", OK: res.Code == 0, Detail: strings.TrimSpace(res.Output) + " (" + f.o.Daemon + ")"})
	}
	return out
}

func (f *fakeTarget) Setup(ctx context.Context) error {
	if f.o.Daemon == "" {
		return errors.New("no weid-fake binary: build it (make daemon-fake) or pass --daemon")
	}
	dir, err := f.sb.mkdir("", "fake")
	if err != nil {
		return err
	}
	f.dir = dir
	// Unix socket paths are short: keep the socket directly under the directory.
	f.sock = filepath.Join(dir, "api.sock")
	return f.start(ctx)
}

func (f *fakeTarget) start(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg := f.config
	ui := ""
	if f.o.UI {
		ui = "127.0.0.1:0"
	}
	args := []string{
		"serve", "--fake-engine", "--fake-delay", f.o.StepDelay.String(),
		"--socket", f.sock, "--state-dir", filepath.Join(f.dir, "state"),
		"--socket-group", "", "--ui-listen", ui,
		"--config", cfg, "--catalog-dir", f.CatalogDir(),
	}
	cmd := exec.Command(f.o.Daemon, args...)
	origins, proxies := f.EgressPaths()
	cmd.Env = append(os.Environ(), "WEI_EGRESS_TEST_ORIGINS_FILE="+origins, "WEI_FAKE_EGRESS_DIR="+proxies, "WEI_FAKE_MCP_DIR="+f.MCPDir(), "WEI_FAKE_PLUGIN_DIR="+f.PluginDir(), "WEI_FAKE_VOLUMES_DIR="+f.VolumesDir(), "WEI_FAKE_USB_FILE="+f.USBFile(), "WEI_FAKE_OTLP_DIR="+f.OTLPDir())
	cmd.Stdout, cmd.Stderr = f.log, f.log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	fmt.Fprintf(f.log, "--- starting %s %s\n", f.o.Daemon, strings.Join(args, " "))
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		fmt.Fprintf(f.log, "--- the daemon exited: %v\n", err)
		close(exited)
	}()
	f.cmd, f.exited = cmd, exited
	return f.waitAnswer(ctx, exited)
}

func (f *fakeTarget) waitAnswer(ctx context.Context, exited chan struct{}) error {
	c := client.NewUnix(f.sock)
	deadline := time.Now().Add(30 * time.Second)
	for {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := c.Server(cctx)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-exited:
			return fmt.Errorf("the daemon exited at start; its last lines: %s", lastLines(f.log.since(time.Time{}), 3))
		default:
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the daemon does not answer on %s: %v", f.sock, err)
		}
		if err := sleepCtx(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

// stop ends the daemon: SIGTERM and a wait, or SIGKILL at once.
func (f *fakeTarget) stop(sig syscall.Signal) {
	f.mu.Lock()
	cmd, exited := f.cmd, f.exited
	f.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	select {
	case <-exited:
		return
	default:
	}
	_ = syscall.Kill(-cmd.Process.Pid, sig)
	select {
	case <-exited:
	case <-time.After(35 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-exited
	}
}

func (f *fakeTarget) Teardown(ctx context.Context) error {
	f.stop(syscall.SIGTERM)
	if f.o.Keep {
		return nil
	}
	return f.sb.removeAll()
}

func (f *fakeTarget) RunHost(ctx context.Context, script string) (HostResult, error) {
	return runLocal(ctx, nil, script)
}

func (f *fakeTarget) DaemonRestart(ctx context.Context) error {
	f.stop(syscall.SIGTERM)
	return f.start(ctx)
}

// DaemonKill kills the daemon and starts it again, as systemd does for the
// real one. A fake daemon keeps nothing on disk, so nothing survives it.
func (f *fakeTarget) DaemonKill(ctx context.Context) error {
	f.stop(syscall.SIGKILL)
	return f.start(ctx)
}

func (f *fakeTarget) DaemonStop(ctx context.Context) error {
	f.stop(syscall.SIGTERM)
	return nil
}

func (f *fakeTarget) DaemonStart(ctx context.Context) error { return f.start(ctx) }

func (f *fakeTarget) DaemonPID(ctx context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cmd == nil || f.cmd.Process == nil {
		return 0, errors.New("the daemon is not running")
	}
	return f.cmd.Process.Pid, nil
}

func (f *fakeTarget) DaemonConfig(ctx context.Context, yaml string) error {
	if yaml == "" {
		f.config = ""
		return f.DaemonRestart(ctx)
	}
	p := filepath.Join(f.dir, "config.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
		return err
	}
	f.config = p
	return f.DaemonRestart(ctx)
}

func (f *fakeTarget) DaemonLog(ctx context.Context, since time.Time) (string, error) {
	return f.log.since(since), nil
}

func (f *fakeTarget) Reset(ctx context.Context, o ResetOptions) error {
	return errors.New("the fake target has nothing to reset")
}

func (f *fakeTarget) CollectLogs(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "daemon.log"), []byte(f.log.since(time.Time{})), 0o644)
}

// lastLines is the last n non-empty lines of text, joined, for one-line errors.
func lastLines(text string, n int) string {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "--- ") {
			lines = append(lines, strings.TrimSpace(l))
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}
