package e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/daemon"
	_ "github.com/moriyoshi/wei/internal/daemon/fakeengine" // the in-memory engine
)

// inproc is a Target whose daemon runs in the test process with the fake
// engine: the harness is tested without building or starting anything.
type inproc struct {
	t    *testing.T
	dir  string
	sock string

	mu      sync.Mutex
	d       *daemon.Daemon
	log     *lineLog
	starts  int
	caps    Caps
	kinds   []string
	ranHost []string
}

func newInproc(t *testing.T) *inproc {
	t.Helper()
	dir, err := os.MkdirTemp("", "e2e-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := &inproc{t: t, dir: dir, sock: filepath.Join(dir, "a.sock"), log: &lineLog{}, kinds: []string{"fake"}}
	p.caps = (&fakeTarget{}).Caps()
	return p
}

func (p *inproc) Name() string        { return "fake" }
func (p *inproc) Kinds() []string     { return p.kinds }
func (p *inproc) Caps() Caps          { return p.caps }
func (p *inproc) Socket() string      { return p.sock }
func (p *inproc) IncusSocket() string { return "" }
func (p *inproc) Preflight(context.Context) []Check {
	return []Check{{Name: "in process", OK: true}}
}

func (p *inproc) start() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	cfg := config.Default()
	cfg.UI.Listen = "" // no web UI: several daemons may run in one test binary
	d, err := daemon.Start(context.Background(), daemon.Options{
		SocketPath: p.sock, StateDir: filepath.Join(p.dir, "state"), Config: cfg,
		FakeEngine: true, FakeStepDelay: 5 * time.Millisecond,
	})
	if err != nil {
		return err
	}
	p.d = d
	p.starts++
	fmt.Fprintf(p.log, "daemon started (%d)\n", p.starts)
	return nil
}

func (p *inproc) stop() {
	p.mu.Lock()
	d := p.d
	p.d = nil
	p.mu.Unlock()
	if d != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = d.Shutdown(ctx)
		_ = d.Wait()
	}
}

func (p *inproc) Setup(context.Context) error {
	if err := p.start(); err != nil {
		return err
	}
	p.t.Cleanup(p.stop)
	return nil
}
func (p *inproc) Teardown(context.Context) error { p.stop(); return nil }
func (p *inproc) RunHost(ctx context.Context, script string) (HostResult, error) {
	p.mu.Lock()
	p.ranHost = append(p.ranHost, script)
	p.mu.Unlock()
	return runLocal(ctx, nil, script)
}
func (p *inproc) DaemonRestart(context.Context) error { p.stop(); return p.start() }
func (p *inproc) DaemonStop(context.Context) error    { p.stop(); return nil }
func (p *inproc) DaemonStart(context.Context) error   { return p.start() }
func (p *inproc) DaemonKill(context.Context) error    { p.stop(); return p.start() }
func (p *inproc) DaemonPID(context.Context) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return 1000 + p.starts, nil
}
func (p *inproc) DaemonConfig(ctx context.Context, yaml string) error { return p.DaemonRestart(ctx) }
func (p *inproc) DaemonLog(_ context.Context, since time.Time) (string, error) {
	return p.log.since(since), nil
}
func (p *inproc) Reset(context.Context, ResetOptions) error { return fmt.Errorf("no reset") }
func (p *inproc) CollectLogs(context.Context, string) error { return nil }

// scenarioFile writes a scenario with the declarations most tests share and
// loads it.
func scenarioFile(t *testing.T, name, body string) *Scenario {
	t.Helper()
	dir := t.TempDir()
	return scenarioIn(t, dir, name, body)
}

func scenarioIn(t *testing.T, dir, name, body string) *Scenario {
	t.Helper()
	src := body
	if !strings.Contains(body, "describe(") {
		src = "describe(\"test scenario\")\ntargets(\"fake\")\n" + body
	}
	path := filepath.Join(dir, name+".star")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	sc, err := Load(path)
	if err != nil {
		t.Fatalf("loading %s: %v", name, err)
	}
	return sc
}

func testConfig(t *testing.T, tgt Target) *Config {
	t.Helper()
	return &Config{Target: tgt, OutDir: t.TempDir(), Timeout: time.Minute, CleanupTimeout: 20 * time.Second, RunID: "t1", Out: &bytes.Buffer{}}
}

// runScenario sets the target up, runs one scenario and tears down.
func runScenario(t *testing.T, tgt *inproc, cfg *Config, sc *Scenario) Result {
	t.Helper()
	if err := tgt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	return RunScenario(context.Background(), cfg, sc)
}
