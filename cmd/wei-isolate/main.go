// Command wei-isolate keeps the host's firewall table that makes the isolated networks of wei isolated: nothing that comes in
// from one of their bridges reaches the host, and nothing is forwarded to or from them (internal/isolate). It runs in a unit of
// its own that has CAP_NET_ADMIN and nothing else, so that the daemon, which reads what guests write, does not need the
// capability. It touches one table, named wei_isolate, and takes only names of the shape of an isolated network's bridge.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/alecthomas/kong"

	"github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/sdnotify"
)

type cli struct {
	Socket  string           `help:"where the daemon asks" default:"/run/wei-isolate/isolate.sock"`
	State   string           `help:"folder that keeps the list of isolated bridges, so that the table is made again at boot" default:"/var/lib/wei-isolate"`
	Version kong.VersionFlag `help:"print the version and exit"`
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	var c cli
	parser, err := kong.New(&c, kong.Name("wei-isolate"), kong.Vars{"version": "wei-isolate " + product.Version},
		kong.Description("Keeps the firewall table of the isolated networks of wei."))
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

	if err := os.MkdirAll(c.State, 0o700); err != nil {
		log.Error("state folder", "error", err)
		return 1
	}
	srv := &isolate.Server{NFT: isolate.ExecNFT{}, StateDir: c.State, Log: log, Watch: isolate.WatchLinks, Switch: isolate.NetlinkSwitch{}, Forwarding: isolate.ProcForwarding{},
		Conntrack: isolate.NetlinkConntrack{}, Tables: isolate.WatchTables}
	if err := srv.Start(ctx); err != nil {
		log.Error("installing the table failed", "error", err)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(c.Socket), 0o755); err != nil {
		log.Error("socket folder", "error", err)
		return 1
	}
	_ = os.Remove(c.Socket)
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", c.Socket)
	syscall.Umask(old)
	if err != nil {
		log.Error("listen", "error", err)
		return 1
	}
	_ = os.Chmod(c.Socket, 0o600)
	log.Info("isolating networks", "socket", c.Socket)
	_ = sdnotify.Notify(sdnotify.Ready)
	if err := srv.Serve(ctx, ln); err != nil {
		log.Error("serve", "error", err)
		return 1
	}
	_ = sdnotify.Notify(sdnotify.Stopping)
	return 0
}
