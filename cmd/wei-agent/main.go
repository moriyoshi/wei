// Command wei-agent is the guest agent of wei. It is
// a static binary the supervisor copies into every machine: a Linux
// executable for Linux guests and wei-agent.exe for Windows ones.
//
//	serve      run the agent on its local endpoint (on Windows, as a service)
//	connect    bridge stdin/stdout to the endpoint (used through `incus exec`)
//	mux        carry many streams over stdin/stdout (the host's session; see internal/agent/mux)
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
		code = cmdConnect()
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
	default:
		usage()
		code = 2
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: wei-agent serve | connect | install | uninstall | version [--json] | desktop run|connect|apps")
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
