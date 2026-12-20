// Command wei-e2e runs the end-to-end scenarios (e2e/scenarios/*.star)
// against weid. It is a test tool: nothing in the product imports it.
//
//	wei-e2e --check                      check every scenario, run nothing
//	wei-e2e --target fake                run the scenarios meant for the fake engine
//	wei-e2e --target podman              run them in the podman test environment
//	wei-e2e --target host --allow-host   run them against this machine's daemon and Incus
//
// See .agents/docs/testing.md.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/e2e"
)

// skipFlag implements --require-no-skip and --require-no-skip=vm,btrfs.
type skipFlag struct {
	all  bool
	caps []string
}

func (f *skipFlag) String() string {
	if f.all {
		return "true"
	}
	return strings.Join(f.caps, ",")
}
func (f *skipFlag) IsBoolFlag() bool { return true }
func (f *skipFlag) Set(v string) error {
	switch v {
	case "true", "":
		f.all = true
	case "false":
		f.all, f.caps = false, nil
	default:
		for _, c := range strings.Split(v, ",") {
			c = strings.TrimSpace(c)
			found := false
			for _, k := range e2e.KnownCaps {
				found = found || k == c
			}
			if !found {
				return fmt.Errorf("unknown capability %q (known: %s)", c, strings.Join(e2e.KnownCaps, ", "))
			}
			f.caps = append(f.caps, c)
		}
	}
	return nil
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "tailnet-sim" {
		return tailnetSim(args[1:], stderr)
	}
	fs := flag.NewFlagSet("wei-e2e", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, `usage: wei-e2e [flags] [scenario ...]

Runs the Starlark scenarios in --scenarios. Scenario arguments select by name
(exact, substring or glob). Exit status: 0 all passed, 1 a scenario failed or
a skip was not allowed, 2 usage or setup error.

`)
		fs.PrintDefaults()
	}
	var (
		target      = fs.String("target", "fake", "where to run: fake, host or podman")
		scenarios   = fs.String("scenarios", "e2e/scenarios", "directory of *.star scenarios (or one file)")
		check       = fs.Bool("check", false, "parse, resolve and validate every scenario; run nothing")
		preflight   = fs.Bool("preflight", false, "report what the target needs and has; run nothing")
		builtins    = fs.Bool("builtins", false, "print the reference of the scenario builtins as Markdown")
		updDocs     = fs.String("update-docs", "", "rewrite the generated builtins block of this Markdown file (.agents/docs/testing.md)")
		list        = fs.Bool("list", false, "list the scenarios with their targets and requirements")
		timeout     = fs.Duration("scenario-timeout", 10*time.Minute, "time limit of one scenario (cleanup excluded)")
		keep        = fs.Bool("keep", false, "leave things for inspection: the target (podman: the container) keeps running, and a failed scenario's objects are not removed")
		repeat      = fs.Int("repeat", 1, "run the selection this many times, to find flaky scenarios")
		out         = fs.String("out", "", "directory for logs and reports (default build/e2e/<target>)")
		daemon      = fs.String("daemon", "", "fake: the weid-fake binary, which has the fake engine (default bin/weid-fake, or the PATH; make daemon-fake builds it)")
		allowHost   = fs.Bool("allow-host", false, "host: this machine may be used for tests (or "+"WEI_E2E_ALLOW_HOST=1)")
		allowCtl    = fs.Bool("allow-daemon-control", false, "host: the daemon of this machine may be restarted and killed")
		cli         = fs.String("cli", "", "the wei command line that scenarios run with cli() (default bin/wei, or the PATH)")
		cliLinux    = fs.String("cli-linux", "build/e2e/wei-linux", "podman: the static command line binary to copy into the container")
		runner      = fs.String("runner", "build/e2e/wei-e2e-linux", "podman: the static runner binary to copy into the container")
		pullBrowser = fs.Bool("pull-browser-image", false, "download the browser's base image ("+e2e.BrowserBaseImageSize+") if it is missing; without it the scenarios that need a browser are skipped, with the reason")
		reuse       = fs.Bool("reuse", false, "podman: use the container an earlier --keep run left")
		runID       = fs.String("run-id", "", "text that names this run's objects (default random)")
		noSkip      skipFlag
	)
	fs.Var(&noSkip, "require-no-skip", "fail the run if a scenario is skipped; --require-no-skip=vm,btrfs only for skips caused by those capabilities")
	// Flags and scenario names may be mixed: the flag package stops at the
	// first name, so parse again after each one.
	var filters []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		filters = append(filters, rest[0])
		rest = rest[1:]
	}
	if *repeat < 1 {
		fmt.Fprintln(stderr, "--repeat must be at least 1")
		return 2
	}

	if *builtins {
		fmt.Fprint(stdout, e2e.BuiltinsMarkdown())
		return 0
	}
	if *updDocs != "" {
		if err := e2e.UpdateDocs(*updDocs); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return 0
	}

	files, err := e2e.Discover([]string{*scenarios})
	if err != nil {
		fmt.Fprintf(stderr, "scenarios: %v\n", err)
		return 2
	}
	if len(files) == 0 {
		fmt.Fprintf(stderr, "no *.star files in %s\n", *scenarios)
		return 2
	}
	all, errs := e2e.CheckAll(files)
	if *check {
		for _, sc := range all {
			fmt.Fprintf(stdout, "ok    %-34s targets=%s requires=%s\n", sc.Name, strings.Join(sc.Meta.Targets, ","), strings.Join(sc.Meta.Requires, ","))
		}
		for _, e := range errs {
			fmt.Fprintf(stdout, "FAIL  %v\n", e)
		}
		fmt.Fprintf(stdout, "%d scenarios checked, %d with errors\n", len(files), len(errs))
		if len(errs) > 0 {
			return 1
		}
		return 0
	}
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintf(stderr, "%v\n", e)
		}
		fmt.Fprintln(stderr, "fix the scenarios first (wei-e2e --check shows them all)")
		return 2
	}
	selected, err := e2e.Select(all, filters)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if *list {
		for _, sc := range selected {
			fmt.Fprintf(stdout, "%-34s targets=%-18s requires=%-22s %s\n", sc.Name, strings.Join(sc.Meta.Targets, ","), strings.Join(sc.Meta.Requires, ","), sc.Meta.Summary)
		}
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := repoRoot()
	outDir := *out
	if outDir == "" {
		outDir = filepath.Join(root, "build", "e2e", *target)
	}

	if *target == "podman" {
		return runPodman(ctx, stdout, stderr, root, *scenarios, *runner, *cliLinux, outDir, *keep, *reuse, *preflight, e2e.NeedsBrowser(selected, "podman"), *pullBrowser, *runID, func() []string {
			a := []string{"--scenario-timeout", timeout.String(), "--repeat", strconv.Itoa(*repeat), "--cli", e2e.PodmanCLIPath}
			if *keep {
				a = append(a, "--keep")
			}
			if noSkip.all {
				a = append(a, "--require-no-skip")
			} else if len(noSkip.caps) > 0 {
				a = append(a, "--require-no-skip="+strings.Join(noSkip.caps, ","))
			}
			if *runID != "" {
				a = append(a, "--run-id", *runID)
			}
			return append(a, filters...)
		}())
	}

	var tgt e2e.Target
	switch *target {
	case "fake":
		bin := *daemon
		if bin == "" {
			bin = findDaemon(root)
		}
		tgt = e2e.NewFake(e2e.FakeOptions{Daemon: bin, Keep: *keep, UI: e2e.NeedsBrowser(selected, "fake")})
	case "host":
		tgt = e2e.NewHost(e2e.HostOptions{Allow: *allowHost, AllowDaemonControl: *allowCtl})
	default:
		fmt.Fprintf(stderr, "unknown target %q (fake, host, podman)\n", *target)
		return 2
	}

	if *preflight {
		ok := true
		checks := tgt.Preflight(ctx)
		if e2e.NeedsBrowser(selected, tgt.Kinds()...) {
			bh := e2e.NewBrowserHost(e2e.BrowserHostOptions{Root: root, Network: "host", RunID: "preflight", Pull: *pullBrowser})
			checks = append(checks, bh.Preflight(ctx)...)
		}
		for _, c := range checks {
			mark := "ok  "
			if !c.OK {
				mark, ok = "FAIL", false
			}
			fmt.Fprintf(stdout, "%s  %-44s %s\n", mark, c.Name, c.Detail)
		}
		if !ok {
			return 1
		}
		return 0
	}
	for _, c := range tgt.Preflight(ctx) {
		if !c.OK {
			fmt.Fprintf(stderr, "preflight: %s: %s\n(run with --preflight to see everything)\n", c.Name, c.Detail)
			return 2
		}
	}
	if err := tgt.Setup(ctx); err != nil {
		fmt.Fprintf(stderr, "setup of the %s target failed: %v\n", tgt.Name(), err)
		_ = tgt.Teardown(context.WithoutCancel(ctx))
		return 2
	}
	defer func() {
		if err := tgt.Teardown(context.WithoutCancel(ctx)); err != nil {
			fmt.Fprintf(stderr, "teardown: %v\n", err)
		}
	}()

	id := *runID
	if id == "" {
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		id = hex.EncodeToString(b)
	}
	// The browser, for the scenarios that need one: handed over by the outer runner (the podman
	// target), or a container of its own on this machine's network.
	var browser *e2e.BrowserEndpoint
	var browserMissing string
	if e2e.NeedsBrowser(selected, tgt.Kinds()...) {
		browser, browserMissing = e2e.BrowserFromEnv()
		if browser == nil && browserMissing == "" {
			bh := e2e.NewBrowserHost(e2e.BrowserHostOptions{Root: root, Network: "host", RunID: id, Pull: *pullBrowser, Err: stderr})
			if browserMissing = bh.Available(ctx); browserMissing == "" {
				ep, err := bh.Start(ctx)
				if err != nil {
					browserMissing = "the browser could not be started: " + err.Error()
				} else {
					browser = ep
				}
			}
			defer func() { _ = bh.Stop(context.WithoutCancel(ctx)) }()
		}
		if browser != nil {
			// A browser is no use where there is no web UI to open: not a failing page, a missing capability.
			if why := e2e.CheckWebUI(ctx, tgt); why != "" {
				browser, browserMissing = nil, why
			}
		}
		if browser == nil {
			fmt.Fprintf(stderr, "no browser: %s\n", browserMissing)
		}
	}
	cliPath := *cli
	if cliPath == "" {
		cliPath = findCLI(root)
	}
	if cliPath != "" && !filepath.IsAbs(cliPath) {
		// scenarios run it from other folders
		if abs, err := filepath.Abs(cliPath); err == nil {
			cliPath = abs
		}
	}
	cfg := &e2e.Config{Target: tgt, OutDir: outDir, Timeout: *timeout, Keep: *keep, Out: stdout, RunID: id, CLI: cliPath, Browser: browser, BrowserMissing: browserMissing}
	fmt.Fprintf(stdout, "== target %s, run %s, %d scenarios, logs in %s\n", tgt.Name(), id, len(selected), outDir)
	rep := e2e.RunSuite(ctx, cfg, selected, e2e.SuiteOptions{
		Repeat: *repeat, RequireNoSkip: noSkip.all || len(noSkip.caps) > 0, RequireNoSkipOn: noSkip.caps,
	})
	rep.Summary(stdout)
	if err := rep.WriteReports(outDir); err != nil {
		fmt.Fprintf(stderr, "writing the reports: %v\n", err)
	} else {
		fmt.Fprintf(stdout, "reports: %s/report.json, %s/junit.xml\n", outDir, outDir)
	}
	if !rep.OK() {
		_ = tgt.CollectLogs(context.WithoutCancel(ctx), filepath.Join(outDir, "target-logs"))
		return 1
	}
	return 0
}

func runPodman(ctx context.Context, stdout, stderr io.Writer, root, scenarios, runner, cliLinux, outDir string, keep, reuse, preflight, needBrowser, pullBrowser bool, runID string, inner []string) int {
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(root, p)
	}
	if !filepath.IsAbs(scenarios) {
		if wd, err := os.Getwd(); err == nil {
			scenarios = filepath.Join(wd, scenarios)
		}
	}
	cliBin := abs(cliLinux)
	if !fileExists(cliBin) {
		cliBin = "" // scenarios that run the command line say what is missing
	}
	if runID == "" {
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		runID = hex.EncodeToString(b)
	}
	opts := e2e.PodmanOptions{Root: root, Runner: abs(runner), CLI: cliBin, Scenarios: scenarios, OutDir: outDir, Keep: keep, Reuse: reuse, Out: stdout, Err: stderr}
	var bh *e2e.BrowserHost
	if needBrowser {
		bh = e2e.NewBrowserHost(e2e.BrowserHostOptions{Root: root, Network: "container:" + e2e.PodmanContainer, RunID: runID, Pull: pullBrowser, Trace: true, Err: stderr})
	}
	p := e2e.NewPodman(opts)
	ok := true
	for _, c := range p.Preflight(ctx) {
		mark := "ok  "
		if !c.OK {
			mark, ok = "FAIL", false
		}
		fmt.Fprintf(stdout, "%s  %-44s %s\n", mark, c.Name, c.Detail)
	}
	if bh != nil {
		// Not a failure: the scenarios that need a browser are skipped, with the reason.
		for _, c := range bh.Preflight(ctx) {
			mark := "ok  "
			if !c.OK {
				mark = "warn"
			}
			fmt.Fprintf(stdout, "%s  %-44s %s\n", mark, c.Name, c.Detail)
		}
	}
	if !ok {
		return 2
	}
	if preflight {
		return 0
	}
	if err := p.Up(ctx); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		_ = p.Down(context.WithoutCancel(ctx))
		return 2
	}
	if bh != nil {
		// Removed whatever happens next: after the run, a failure, Ctrl-C.
		defer func() { _ = bh.Stop(context.WithoutCancel(ctx)) }()
		if why := bh.Available(ctx); why != "" {
			opts.BrowserMissing = why
		} else if ep, err := bh.Start(ctx); err != nil {
			opts.BrowserMissing = "the browser could not be started: " + err.Error()
		} else {
			opts.Browser = ep
		}
		if opts.Browser == nil {
			fmt.Fprintf(stderr, "no browser: %s\n", opts.BrowserMissing)
		}
		p = e2e.NewPodman(opts)
	}
	code, err := p.Run(ctx, inner)
	if err != nil {
		fmt.Fprintf(stderr, "running inside the environment: %v\n", err)
		code = 2
	}
	if err := p.Collect(context.WithoutCancel(ctx)); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
	} else {
		fmt.Fprintf(stdout, "reports and logs copied to %s\n", outDir)
	}
	_ = p.Down(context.WithoutCancel(ctx))
	return code
}

// repoRoot finds the repository by looking for go.mod upwards from the
// working directory, then from the binary; "." if neither is inside it.
func repoRoot() string {
	var starts []string
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	for _, d := range starts {
		for {
			if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
				return d
			}
			parent := filepath.Dir(d)
			if parent == d {
				break
			}
			d = parent
		}
	}
	return "."
}

func findCLI(root string) string {
	if v := os.Getenv("WEI_CLI"); v != "" {
		return v
	}
	if p := filepath.Join(root, "bin", "wei"); fileExists(p) {
		return p
	}
	return ""
}

func findDaemon(root string) string {
	if v := os.Getenv("WEID"); v != "" {
		return v
	}
	// Not the shipped daemon: it has no fake engine, by design.
	if p := filepath.Join(root, "bin", "weid-fake"); fileExists(p) {
		return p
	}
	if p, err := exec.LookPath("weid-fake"); err == nil {
		return p
	}
	return ""
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
