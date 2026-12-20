//go:build linux

// Command wei-obi runs OpenTelemetry eBPF Instrumentation (OBI) for the containers of wei, on the host (.agents/docs/design/obi.md). The daemon tells it, over a
// root-only socket, which containers to trace: the name of an instance of ours, the PID of its init process from Incus's state, a token and the daemon's
// listener. For each it starts one OBI inside the container's PID namespace as an unprivileged user with six capabilities and nothing else, keeps it
// running with a backoff, holds it to a memory limit, and stops it when the container goes, the daemon stops asking, or the helper stops.
// It runs in a unit of its own (wei-obi.service) so that the daemon, which reads what guests write, needs none of that privilege.
// OBI is a separate program: nothing of it is linked into this one.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/alecthomas/kong"

	"github.com/moriyoshi/wei/internal/obi"
	"github.com/moriyoshi/wei/internal/obihost"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/sdnotify"
)

type cli struct {
	Socket  string           `help:"where the daemon asks" default:"/run/wei-obi/obi.sock"`
	Program string           `help:"the OBI program" default:"/usr/libexec/wei/obi"`
	User    string           `help:"the unprivileged user OBI runs as" default:"wei-obi"`
	Version kong.VersionFlag `help:"print the version and exit"`
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	var c cli
	parser, err := kong.New(&c, kong.Name("wei-obi"), kong.Vars{"version": "wei-obi " + product.Version + " (OBI " + obi.Version + ")"},
		kong.Description("Runs OpenTelemetry eBPF Instrumentation for the containers of wei."))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if _, err := parser.Parse(args); err != nil {
		parser.FatalIfErrorf(err)
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dir := filepath.Dir(c.Socket)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Error("socket folder", "error", err)
		return 1
	}
	// The one configuration file of every OBI (obi.ConfigYAML): readable by the unprivileged user, in a folder only this program writes.
	cfg := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(cfg, []byte(obi.ConfigYAML()), 0o644); err != nil {
		log.Error("the OBI configuration file", "error", err)
		return 1
	}
	command := func(in obihost.Instance) (*exec.Cmd, error) {
		tools, err := obihost.FindTools()
		if err != nil {
			return nil, err
		}
		u, err := user.Lookup(c.User)
		if err != nil {
			return nil, fmt.Errorf("the user %s: %w", c.User, err)
		}
		uid, err1 := strconv.Atoi(u.Uid)
		gid, err2 := strconv.Atoi(u.Gid)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("the user %s has no numeric id", c.User)
		}
		l := obihost.Launch{Tools: tools, Program: c.Program, Config: cfg, UID: uid, GID: gid}
		argv := l.Argv(in.Pid)
		cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // the arguments are ours: tool paths, a validated PID, the package's OBI
		cmd.Env = obi.Env(obi.Settings{Endpoint: "http://127.0.0.1:" + strconv.Itoa(in.Port), Token: in.Token, ConfigPath: cfg})
		cmd.Dir = "/"
		return cmd, nil
	}
	sup := obihost.NewSupervisor(ctx, obihost.Config{Command: command, Logf: func(f string, a ...any) { log.Info(fmt.Sprintf(f, a...)) }})
	go sup.Watch(ctx)

	_ = os.Remove(c.Socket)
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", c.Socket)
	syscall.Umask(old)
	if err != nil {
		log.Error("listen", "error", err)
		return 1
	}
	_ = os.Chmod(c.Socket, 0o600)
	log.Info("running OBI for containers", "socket", c.Socket, "program", c.Program, "obi", obi.Version)
	_ = sdnotify.Notify(sdnotify.Ready)
	err = obihost.Serve(ctx, ln, obihost.Backend{Sup: sup, Version: obi.Version, Support: func() string { return obihost.HostSupport(c.Program, c.User) }})
	_ = sdnotify.Notify(sdnotify.Stopping)
	sup.StopAll()
	sup.Wait()
	if err != nil {
		log.Error("serve", "error", err)
		return 1
	}
	return 0
}
