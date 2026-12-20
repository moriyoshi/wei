// Command wei-plugin is the one static program of the first-party plugins' images (.agents/docs/design/plugins.md, "The image"). The image
// has it twice: as /sbin/init, which is the container's first process (it mounts /run, brings the loopback up and reaps what is orphaned),
// and as /usr/lib/wei-plugin/<name>, the plugin itself. It does what its own name says.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/certs"
	"github.com/moriyoshi/wei/internal/plugin/gossip"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
	"github.com/moriyoshi/wei/internal/plugin/jobs"
)

// defaultDataDir is where a plugin's volume is in its container.
const defaultDataDir = "/var/lib/wei-plugin/data"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--selftest" {
		os.Exit(runSelftest(filepath.Base(os.Args[0]), os.Args[2:]))
	}
	if code, ok := testChild(os.Args[1:]); ok {
		os.Exit(code)
	}
	switch name := filepath.Base(os.Args[0]); name {
	case "init":
		runInit()
	case "shim":
		os.Exit(runShim(os.Args[1:]))
	case gossip.Name:
		os.Exit(runPlugin(gossip.Serve, gossip.Port, gossip.StreamPort))
	case certs.Name:
		os.Exit(runPlugin(certs.Serve, certs.Port, 0))
	case jobs.Name:
		os.Exit(runPlugin(jobs.Serve, jobs.Port, 0))
	default:
		if serve, port, streamPort, ok := extraPlugin(name); ok {
			os.Exit(runPlugin(serve, port, streamPort))
		}
		fmt.Fprintf(os.Stderr, "wei-plugin: %q is not init and not a plugin of this build\n", name)
		os.Exit(2)
	}
}

// runSelftest is what the daemon runs in a box image's container before it trusts the box: `<program> --selftest [--need git>=2.39]...`. It
// prints one JSON object of what it finds (the account, the init, the interfaces, the programs it was asked for) and decides nothing: the daemon
// checks the facts against its requirements (imagecheck.Verify).
func runSelftest(name string, args []string) int {
	var needs []imagecheck.Need
	for i := 0; i < len(args); i++ {
		if args[i] != "--need" || i+1 >= len(args) {
			fmt.Fprintf(os.Stderr, "wei-plugin: --selftest takes --need NAME[>=VERSION] pairs, and not %q\n", args[i])
			return 2
		}
		n, err := imagecheck.ParseNeed(args[i+1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "wei-plugin:", err)
			return 2
		}
		needs = append(needs, n)
		i++
	}
	if err := json.NewEncoder(os.Stdout).Encode(imagecheck.Run(name, needs)); err != nil {
		fmt.Fprintln(os.Stderr, "wei-plugin:", err)
		return 1
	}
	return 0
}

// runPlugin serves a plugin on the loopback of its container: the HTTP API on WEI_PLUGIN_LISTEN (default 127.0.0.1:port), the stream port
// next to it, the data where WEI_PLUGIN_DATA says.
func runPlugin(serve func(context.Context, net.Listener, plugin.ServeEnv) error, port, streamPort int) int {
	// The daemon reaches the plugin through the agent, on the container's loopback; whatever init the image has, the loopback is up when the
	// plugin listens.
	imagecheck.RaiseLoopback()
	addr := os.Getenv("WEI_PLUGIN_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:" + strconv.Itoa(port)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "wei-plugin:", err)
		return 1
	}
	env := plugin.ServeEnv{CallbackSocket: os.Getenv("WEI_PLUGIN_CALLBACK"), DataDir: os.Getenv("WEI_PLUGIN_DATA"), Environment: os.Getenv("WEI_PLUGIN_ENV"), Proxy: os.Getenv("WEI_PLUGIN_PROXY")}
	if n, err := strconv.ParseInt(os.Getenv("WEI_HOST_MEMORY_MIB"), 10, 64); err == nil && n > 0 {
		env.HostMiB = n // the daemon's word on how much memory this computer has (a plugin that sizes something from it)
	}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "WEI_SETTING_") {
			if env.Settings == nil {
				env.Settings = map[string]string{}
			}
			env.Settings[strings.ToLower(strings.TrimPrefix(k, "WEI_SETTING_"))] = v
		}
	}
	if sp := os.Getenv("WEI_PLUGIN_STREAM_PORT"); sp != "" {
		streamPort, _ = strconv.Atoi(sp)
	}
	if streamPort > 0 {
		sl, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(streamPort))
		if err != nil {
			fmt.Fprintln(os.Stderr, "wei-plugin:", err)
			return 1
		}
		env.StreamListener = sl
	}
	// The listeners are open (they may be on low ports, and are made by root); what comes next is the plugin's own code, and a plugin that serves
	// guests' bytes to Git does it as its own account.
	dataDir := env.DataDir
	if dataDir == "" {
		dataDir = defaultDataDir
	}
	if err := dropPrivileges(dataDir); err != nil {
		fmt.Fprintln(os.Stderr, "wei-plugin:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := serve(ctx, ln, env); err != nil {
		fmt.Fprintln(os.Stderr, "wei-plugin:", err)
		return 1
	}
	return 0
}
