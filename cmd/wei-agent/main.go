// Command wei-agent is the guest agent of wei. It is
// a static binary the supervisor copies into every machine: a Linux
// executable for Linux guests and wei-agent.exe for Windows ones.
//
//	serve      run the agent on its local endpoint (on Windows, as a service)
//	connect    bridge stdin/stdout to the endpoint (used through `incus exec`)
//	mux        carry many streams over stdin/stdout (the host's session; see internal/agent/mux)
//	mcp        the machine's MCP endpoint on stdin/stdout, for an AI agent that runs in the machine
//	plugin     call a plugin of the machine's environment, or connect to one of its streams
//	gossip     set Git up for the environment's own repository, push to and fetch from it, and gather a tree and its notes into it
//	job        run a heavy command in its turn in the environment's job queue, under a memory and CPU cap; list the queue
//	cert       get, list or remove the machine's own certificates (made by the environment's `certs` plugin)
//	volume     mount, unmount or list the volumes this machine is a member of
//	install    install the binary, a service definition, and (re)start the agent
//	uninstall  Windows only: stop and remove the service and the installed files
//	version    print the version; --json prints a machine-readable form
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	args := os.Args[2:]
	var code int
	switch os.Args[1] {
	case "serve":
		code = cmdServe()
	case "connect":
		if len(args) > 0 {
			// `connect HOST PORT`: a connection to a destination through the machine's proxy, for ssh's ProxyCommand.
			code = guest.ProxyConnectMain(args, os.Stdin, os.Stdout, os.Stderr, os.Getenv)
		} else {
			code = cmdConnect() // the host's connection to the agent
		}
	case "mcp": // the machine's MCP endpoint for an AI agent that runs here (docs/introspection.md)
		code = guest.MCPMain(args, os.Stdin, os.Stdout, os.Stderr, os.Getenv)
	case "plugin": // call a plugin of the machine's environment, or connect to one of its streams (docs/plugins.md)
		code = guest.PluginMain(args, os.Stdin, os.Stdout, os.Stderr)
	case "gossip": // Git for the environment's own repository: setup, push, fetch, gather, status (docs/gossip.md)
		code = guest.GossipMain(args, os.Stdout, os.Stderr, guest.GossipOptions{})
	case "job": // the environment's job queue: run a heavy command in its turn under a cap, list the queue (docs/plugins.md, jobs)
		code = guest.JobMain(args, os.Stdout, os.Stderr, guest.JobOptions{})
	case "skills": // the skills that plugins give this machine's coding agents: list, link, unlink (docs/plugins.md)
		code = guest.SkillsMain(args, os.Stdout, os.Stderr, os.Getenv)
	case "cert": // the machine's own certificates: get, list, rm (docs/egress.md)
		code = guest.CertMain(args, os.Stdout, os.Stderr, guest.CertOptions{})
	case "volume": // mount, unmount or list the volumes this machine is a member of (docs/volumes.md)
		code = guest.VolumeMain(args, os.Stdout, os.Stderr, os.Getenv)
	case "mux": // the host's session: many streams over this one process's stdin and stdout
		code = cmdMux()
	case "install":
		code = cmdInstall()
	case "version", "--version", "-version":
		code = cmdVersion(args)
	case "run-job": // internal: the detached runner of one job
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "usage: run-job DIR")
			code = 2
		} else if err := guest.RunJob(args[0]); err != nil {
			fmt.Fprintln(os.Stderr, "run-job:", err)
			code = 1
		}
	case "shell": // Windows terminals: run a shell as the machine's user inside Incus's console
		code = guest.ShellMain(args, os.Stdin, os.Stdout, os.Stderr)
	case "uninstall":
		code = cmdUninstall(args)
	case "desktop":
		code = cmdDesktop(args)
	case "desktop-helper": // internal: Windows only; applications and windows of the signed-in session
		code = cmdDesktopHelper()
	case "input-helper": // internal: Windows only; the console's pointer, as SYSTEM in the console session
		code = cmdInputHelper()
	case "conpty-host": // internal: Windows only; the pseudo console of a terminal, made as the user
		code = cmdConPTYHost(args)
	case "unpack-files": // internal: tar extraction under the target user's identity
		code = guest.UnpackMain(args, os.Stdin, os.Stdout, os.Stderr)
	case "seal": // internal: run by the daemon in a temporary copy of a machine that is made a box: takes the machine's identity out of it
		code = cmdSeal(args)
	default:
		usage()
		code = 2
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: wei-agent serve | connect [HOST PORT] | volume mount|unmount|list | cert get|list|rm | job run|list | gossip setup|push|fetch|gather|status | skills list|link|unlink | install | uninstall | version [--json] | desktop run|connect|apps")
}

func cmdVersion(args []string) int {
	exe, _ := os.Executable()
	exe = strings.TrimSuffix(exe, " (deleted)")
	if len(args) > 0 && args[0] == "--json" {
		sum, err := guest.SelfHash(exe)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		_ = json.NewEncoder(os.Stdout).Encode(api.VersionInfo{Version: api.BuildVersion, APIVersion: api.APIVersion, SHA256: sum, Path: exe, Capabilities: guest.Capabilities()})
		return 0
	}
	fmt.Printf("wei-agent %s (api %d)\n", api.BuildVersion, api.APIVersion)
	return 0
}

// cmdMux runs the guest end of a session. Nothing but frames may go to
// stdout; messages go to stderr (the host keeps the tail of it for errors).
func cmdMux() int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	return guest.RunMux(ctx, os.Stdin, os.Stdout, guest.MuxOptions{
		Version: api.BuildVersion,
		Dial: func() (net.Conn, error) {
			c, err := dialOrStart()
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) },
	})
}

func cmdConnect() int {
	conn, err := dialOrStart()
	if err != nil {
		fmt.Fprintln(os.Stderr, "wei-agent connect:", err)
		return 1
	}
	defer func() { _ = conn.Close() }()

	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		_, _ = io.Copy(conn, os.Stdin)
		// Half-close: the agent still gets to finish and send its reply.
		_ = conn.CloseWrite()
	}()
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		_, _ = io.Copy(os.Stdout, conn)
	}()
	select {
	case <-outDone:
		// The agent closed the connection (or stdout is gone): nothing more can
		// be delivered, so do not wait on a stdin read that may never end.
	case <-stdinDone:
		// The caller is done sending. Allow a moment for the reply to drain.
		select {
		case <-outDone:
		case <-time.After(2 * time.Second):
		}
	}
	return 0
}
