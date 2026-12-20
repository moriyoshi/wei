// Command wei-tailscale puts the machines that the daemon's narrow
// socket enables on a Tailscale network, one device each, named
// <machine>-<environment>. Nothing is installed in a machine: SSH sessions
// become shells and commands through the daemon, and enabled ports become
// connections to the machine's loopback through the daemon's agent.
//
// It uses tsnet, which runs the whole client in this process in user space:
// no tun device, no route, no firewall rule, no change to any interface.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/logtail"
	"tailscale.com/net/netns"

	"github.com/moriyoshi/wei/internal/product"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	fl := flag.NewFlagSet("wei-tailscale", flag.ContinueOnError)
	socket := fl.String("socket", "/run/wei/narrow.sock", "the daemon's narrow socket")
	state := fl.String("state", "", "directory for the devices' state (mode 0700; one folder per device)")
	control := fl.String("control-url", "", "the coordination server (default: Tailscale's)")
	keyFile := fl.String("authkey-file", "", "file that holds the auth key (read once per new device; never a command-line argument). Default: the file \"authkey\" in $CREDENTIALS_DIRECTORY or $RUNTIME_DIRECTORY, which is where the service puts the key. No key is not an error")
	poll := fl.Duration("poll", 2*time.Second, "how often the list of machines is read")
	retry := fl.Duration("logout-retry", 30*time.Second, "how often a device that could not be logged out (the control server was away) is tried again")
	ephemeral := fl.Bool("ephemeral", false, "register the devices as ephemeral (they go when offline)")
	funnelConns := fl.Int("funnel-max-conns", 64, "the most connections one Funnel rule carries at once")
	funnelFirst := fl.Duration("funnel-first-byte", 15*time.Second, "how long a visitor of a Funnel rule may take to send its first byte before it is dropped")
	debug := fl.Bool("debug", false, "log tsnet's own messages too")
	version := fl.Bool("version", false, "print the version and exit")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *version {
		fmt.Printf("wei-tailscale %s\n", product.Version)
		return 0
	}
	lvl := slog.LevelInfo
	if *debug {
		lvl = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
	if *state == "" {
		log.Error("--state is required")
		return 2
	}
	if err := os.MkdirAll(*state, 0o700); err != nil {
		log.Error("state folder", "error", err)
		return 1
	}
	_ = os.Chmod(*state, 0o700)
	if *keyFile == "" {
		// Started by systemd: the unit copies the host-wide key, when there is one, into the service's own runtime folder
		// ($RUNTIME_DIRECTORY, readable by this service alone and removed when it stops), or loads it as a credential. Without
		// a key the program still runs: environments with a key of their own join, and the others say that no key is there.
		for _, v := range []string{"CREDENTIALS_DIRECTORY", "RUNTIME_DIRECTORY"} {
			if dir := os.Getenv(v); dir != "" {
				if _, err := os.Stat(filepath.Join(dir, "authkey")); err == nil {
					*keyFile = filepath.Join(dir, "authkey")
					break
				}
			}
		}
	}
	key := ""
	if *keyFile != "" {
		b, err := os.ReadFile(*keyFile)
		if err != nil {
			log.Error("auth key file", "error", err)
			return 1
		}
		key = strings.TrimSpace(string(b))
	}
	if key == "" {
		log.Info("no host-wide auth key: only the environments that have a key of their own can join")
	}

	// tsnet uploads its logs to log.tailscale.com unless the build leaves
	// logtail out (tag ts_omit_logtail). This is the run-time switch: the
	// process-wide kill switch that the control server's own "disable" uses.
	if os.Getenv("WEI_TS_TRIAL_KEEP_LOGTAIL") == "" { // the trial turns it back on to see what it does
		logtail.Disable()
	}
	// Port mapping (UPnP, NAT-PMP, PCP) asks the user's router to open a port for
	// the device. That is a change to a device that is not ours, and the
	// devices here are reached by relay anyway when no direct path is found:
	// it is off, and only a person can turn it on.
	if os.Getenv("WEI_TS_PORTMAPPER") == "" {
		envknob.Setenv("TS_DISABLE_PORTMAPPER", "1")
	}
	if os.Getenv("WEI_TS_TRIAL") != "" {
		netns.SetEnabled(false) // as Tailscale's own tests do, against a local control server
	}

	var sup *supervisor
	if os.Getenv("WEI_TS_TRIAL") != "" { // the trial reads its own numbers
		usr := make(chan os.Signal, 1)
		signal.Notify(usr, syscall.SIGUSR1)
		go func() {
			for range usr {
				if sup != nil {
					sup.logStats()
				}
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				log.Info("stats", "goroutines", runtime.NumGoroutine(), "heap_alloc_mb", m.HeapAlloc>>20, "heap_sys_mb", m.HeapSys>>20, "sys_mb", m.Sys>>20)
			}
		}()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	s := newSupervisor(supervisorOptions{
		Socket: *socket, StateDir: *state, ControlURL: *control, AuthKey: key,
		Poll: *poll, LogoutRetry: *retry, Ephemeral: *ephemeral, Debug: *debug, Log: log,
		Funnel: funnelLimits{MaxConns: *funnelConns, FirstByte: *funnelFirst},
	})
	sup = s
	if err := s.run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
