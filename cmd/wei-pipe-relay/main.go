// Command wei-pipe-relay connects its standard input and output to a Windows named pipe. wei uses it in the WSL distribution to
// reach the OpenSSH Authentication Agent of Windows (\\.\pipe\openssh-ssh-agent): the daemon's `ssh_agent.command` starts it for each
// connection and speaks the ssh-agent protocol with it. It is a Windows program (WSL's interop runs it) and does nothing else:
// bytes in, bytes out, no interpretation, so the daemon's filter and policy stay the only place that reads the protocol.
//
//	wei-pipe-relay [PIPE]          relay (default \\.\pipe\openssh-ssh-agent)
//	wei-pipe-relay --check [PIPE]  say whether the pipe can be opened, and nothing more
//
// When the pipe is missing (the service is not running) or can't be opened, it says why on standard error and exits at once with
// status 1; the daemon shows that text as the reason the agent is down.
package main

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// DefaultPipe is where the Windows OpenSSH agent listens.
const DefaultPipe = `\\.\pipe\openssh-ssh-agent`

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, in io.Reader, out, errw io.Writer) int {
	check := false
	pipe := DefaultPipe
	rest := args
	if len(rest) > 0 && rest[0] == "--check" {
		check, rest = true, rest[1:]
	}
	if len(rest) > 1 {
		fmt.Fprintln(errw, "usage: wei-pipe-relay [--check] [PIPE]")
		return 2
	}
	if len(rest) == 1 {
		pipe = rest[0]
	}
	if err := validPipe(pipe); err != nil {
		fmt.Fprintln(errw, "wei-pipe-relay:", err)
		return 2
	}
	conn, err := dial(pipe)
	if err != nil {
		fmt.Fprintln(errw, explain(pipe, err))
		return 1
	}
	defer conn.Close()
	if check {
		fmt.Fprintf(out, "ok: %s can be opened\n", pipe)
		return 0
	}
	if err := relay(conn, in, out); err != nil {
		fmt.Fprintln(errw, "wei-pipe-relay:", err)
		return 1
	}
	return 0
}

// validPipe accepts only the local pipe namespace: a name that is `\\.\pipe\` and something, with no further path.
func validPipe(p string) error {
	const prefix = `\\.\pipe\`
	if !strings.HasPrefix(p, prefix) || len(p) == len(prefix) || strings.ContainsAny(p[len(prefix):], `\/`) {
		return fmt.Errorf("%q is not a local named pipe (expected %sNAME)", p, prefix)
	}
	return nil
}

// relay copies in to conn and conn to out until either side ends. The end of in (the daemon closed the connection) closes the pipe
// and is not an error; the end of the pipe (the agent hung up) ends the relay too, which the daemon sees as the end of the stream.
func relay(conn io.ReadWriteCloser, in io.Reader, out io.Writer) error {
	errc := make(chan error, 2)
	go func() { _, err := io.Copy(conn, in); errc <- err }()
	go func() { _, err := io.Copy(out, conn); errc <- err }()
	err := <-errc
	conn.Close()
	if err != nil && !isClosed(err) {
		return err
	}
	return nil
}
