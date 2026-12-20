// Command weid is the supervisor: it serves the provisioning API
// on a Unix socket and the web UI on a loopback port.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/daemon"
	"github.com/moriyoshi/wei/internal/isoinspect"
	"github.com/moriyoshi/wei/internal/mcpscript/worker"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/rest/osapi"
	"github.com/moriyoshi/wei/internal/sdnotify"
	"github.com/moriyoshi/wei/internal/tailnet"
	"github.com/moriyoshi/wei/internal/uicmd"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// commands are the commands that the help lists; the manual page is made from the same list.
var commands = []struct{ name, help string }{
	{"serve", "run the supervisor (normally started by systemd)"},
	{"ui", "get a one-time login link for the web UI, and open it with $BROWSER"},
	{"version", "print the version"},
	{"man", "print the manual page, in roff (the package installs it)"},
}

// usage is the help; %[1]s is the program's name.
var usage = func() string {
	var b strings.Builder
	b.WriteString("Usage: %[1]s <command> [flags]\n\nCommands:\n")
	for _, c := range commands {
		fmt.Fprintf(&b, "  %-9s %s\n", c.name, c.help)
	}
	b.WriteString("\nRun \"%[1]s <command> -h\" for a command's flags.\n")
	return b.String()
}()

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runWith(ctx, args, stdout, stderr, uicmd.RealEnv())
}

func runWith(ctx context.Context, args []string, stdout, stderr io.Writer, env uicmd.Env) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, usage, product.DaemonName)
		return 2
	}
	switch args[0] {
	case "serve":
		return serve(ctx, args[1:], stderr)
	case "script-worker":
		// Not for people: the daemon starts itself like this to run one
		// script of an AI client in a process of its own.
		if os.Getenv(worker.Env) != "1" {
			fmt.Fprintf(stderr, "script-worker is started by the daemon\n")
			return 2
		}
		return worker.Main()
	case "inspect-iso":
		// Not for people: the daemon starts itself like this to read one
		// uploaded installation ISO in a process of its own, with limits.
		return isoinspect.Main(args[1:], stdout, stderr)
	case "script-worker-probe":
		// For the tests of the script worker's confinement: tries what an
		// escaped worker would try, and says what each attempt did. With
		// --no-filter it is the control run. It changes nothing but the
		// files it is told to create in --dir and to remove in --victim.
		return scriptWorkerProbe(args[1:], stdout, stderr)
	case "ui":
		return uicmd.Run(ctx, args[1:], stdout, stderr, env)
	case "man":
		return manCmd(stdout, stderr)
	case "version", "--version", "-version":
		fmt.Fprintf(stdout, "%s %s\n", product.DaemonName, product.Version)
		return 0
	case "help", "-h", "--help", "-help":
		fmt.Fprintf(stdout, usage, product.DaemonName)
		return 0
	}
	fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
	fmt.Fprintf(stderr, usage, product.DaemonName)
	return 2
}

// serveFlags are the variables of the flags of serve.
type serveFlags struct {
	socket, stateDir, cfgPath, group, mode, uiListen, incusSocket, osSocket, markerRoot, hostRoot *string
	catalogDir                                                                                    *string
	fake                                                                                          *bool
	fakeDelay                                                                                     *time.Duration
}

// defineServeFlags defines the flags of serve; the manual page reads them from a set made the same way.
func defineServeFlags(flags *flag.FlagSet) serveFlags {
	var v serveFlags
	v.socket = flags.String("socket", product.SocketPath, "path of the API socket")
	v.stateDir = flags.String("state-dir", product.StateDir, "directory for specs, uploads and operation logs")
	v.cfgPath = flags.String("config", product.ConfigPath, "path of the YAML configuration (a missing default file means defaults)")
	v.group = flags.String("socket-group", product.SocketGroup, "group that owns the socket (empty: leave unchanged)")
	v.mode = flags.String("socket-mode", "0660", "socket permissions, octal")
	v.uiListen = flags.String("ui-listen", "", "override ui.listen (loopback IP:port, or empty to turn the UI off)")
	v.incusSocket = flags.String("incus-socket", "", "Incus's Unix socket (default: $INCUS_SOCKET, $INCUS_DIR, then the usual paths)")
	v.osSocket = flags.String("osapi-socket", "", "socket of the IncusOS-compatible API (default "+osapi.DefaultSocket+"); with incusos_api only")
	v.markerRoot = flags.String("marker-root", "", "filesystem prefix of /var/lib/incus-os, for running unprivileged in tests (default /)")
	v.hostRoot = flags.String("host-root", "", "filesystem prefix of the host facts the IncusOS API reports (default /)")
	v.catalogDir = flags.String("catalog-dir", product.CatalogDir, "directory of the administrator's own catalog entries, read at start (a missing directory means none; empty: not read)")
	v.fake = flags.Bool("fake-engine", false, "DEVELOPER ONLY: use an in-memory engine that manages no machines, so the web UI can be built without Incus")
	v.fakeDelay = flags.Duration("fake-delay", 400*time.Millisecond, "with --fake-engine: how long each simulated step takes")
	return v
}

func serve(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	v := defineServeFlags(flags)
	socket, stateDir, cfgPath, group, mode := v.socket, v.stateDir, v.cfgPath, v.group, v.mode
	uiListen, incusSocket, osSocket, markerRoot, hostRoot := v.uiListen, v.incusSocket, v.osSocket, v.markerRoot, v.hostRoot
	fake, fakeDelay := v.fake, v.fakeDelay
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })

	log := slog.New(slog.NewTextHandler(stderr, nil))
	fail := func(err error) int {
		log.Error(err.Error())
		return 1
	}

	cfg, err := loadConfig(*cfgPath, set["config"])
	if err != nil {
		return fail(err)
	}
	if set["ui-listen"] {
		if err := config.ValidateListen(*uiListen); err != nil {
			return fail(fmt.Errorf("--ui-listen: %w", err))
		}
		cfg.UI.Listen = *uiListen
	}
	perm, err := strconv.ParseUint(*mode, 8, 32)
	if err != nil || perm > 0o777 {
		return fail(fmt.Errorf("--socket-mode %q is not an octal file mode", *mode))
	}

	// The host program of the Tailscale feature is a systemd service that the daemon starts while the feature is on: only when
	// systemd runs this computer, and the configuration does not say otherwise (tailscale.manage_service).
	var units tailnet.Units
	if cfg.Tailscale.Manages() && !*fake && tailnet.SystemdRuns() {
		units = tailnet.Systemctl{}
	}
	d, err := daemon.Start(ctx, daemon.Options{
		SocketPath: *socket, StateDir: *stateDir, Config: cfg, TailnetUnits: units,
		SocketGroup: *group, SocketGroupExplicit: set["socket-group"], SocketMode: fs.FileMode(perm),
		FakeEngine: *fake, FakeStepDelay: *fakeDelay, Logger: log,
		IncusSocket: *incusSocket, OSAPISocket: *osSocket, MarkerRoot: *markerRoot, HostRoot: *hostRoot, CatalogDir: *v.catalogDir,
	})
	if err != nil {
		return fail(err)
	}
	if err := sdnotify.Notify(sdnotify.Ready); err != nil {
		log.Warn("could not notify systemd", "error", err)
	}

	select {
	case <-ctx.Done():
	case <-d.Done():
	}
	_ = sdnotify.Notify(sdnotify.Stopping)
	log.Info("shutting down")
	// Operations that resume at the next start are interrupted at once; the
	// others get a few seconds to finish and are failed at the next start if
	// they don't.
	sctx, cancel := context.WithTimeout(context.Background(), daemon.ShutdownTimeout)
	defer cancel()
	if err := d.Shutdown(sctx); err != nil {
		log.Warn("shutdown was not clean", "error", err)
	}
	if err := d.Wait(); err != nil {
		return fail(err)
	}
	return 0
}

func loadConfig(path string, explicit bool) (config.Config, error) {
	if path == "" {
		return config.Default(), nil // "--config " means no file at all
	}
	if explicit {
		if _, err := os.Stat(path); err != nil {
			return config.Config{}, fmt.Errorf("--config: %w", err)
		}
	}
	return config.Load(path)
}

func scriptWorkerProbe(args []string, stdout, stderr io.Writer) int {
	var a worker.ProbeArgs
	a.Filtered = true
	for i := 0; i < len(args); i++ {
		next := func() string {
			i++
			if i >= len(args) {
				return ""
			}
			return args[i]
		}
		switch args[i] {
		case "--no-filter":
			a.Filtered = false
		case "--skip-x32":
			a.SkipX32 = true
		case "--x32-only":
			a.X32Only = true
		case "--read":
			a.Reads = append(a.Reads, next())
		case "--dir":
			a.Dir = next()
		case "--victim":
			a.Victim = next()
		case "--pid":
			a.Pid, _ = strconv.Atoi(next())
		default:
			fmt.Fprintf(stderr, "script-worker-probe: unknown option %q\n", args[i])
			return 2
		}
	}
	return worker.Probe(a, stdout)
}
