//go:build windows

package guest

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// ShellMain is `wei-agent shell [--user NAME] [-- PROGRAM ARGS...]`:
// it runs PROGRAM (PowerShell by default) as NAME on the console it was started
// in and returns its exit status.
//
// Incus's agent starts a terminal command as LocalSystem and ignores the user it
// was asked for. This command is that command: it runs inside the pseudo console
// Incus made, gets a token of the user (see token_windows.go), and starts the
// real shell with it on the same console, so a terminal of the machine's user
// is that user's and not SYSTEM's.
func ShellMain(args []string, _ io.Reader, _, stderr io.Writer) int {
	var user string
	for len(args) > 0 {
		switch {
		case args[0] == "--user" && len(args) >= 2:
			user, args = args[1], args[2:]
			continue
		case args[0] == "--":
			args = args[1:]
		}
		break
	}
	sys32, _ := windows.GetSystemDirectory()
	if sys32 == "" {
		sys32 = `C:\Windows\System32`
	}
	prog := append([]string{}, args...)
	if len(prog) == 0 {
		prog = []string{sys32 + `\WindowsPowerShell\v1.0\powershell.exe`, "-NoLogo"}
	}
	cmd := &exec.Cmd{Path: prog[0], Args: prog, Dir: `C:\`, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	if user != "" {
		id, err := openIdentity(user)
		if err != nil {
			fmt.Fprintln(stderr, "shell:", err)
			return 1
		}
		defer id.Close()
		cmd.Env = id.Env
		if id.Profile != "" {
			cmd.Dir = id.Profile
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(id.Token)}
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(stderr, "shell:", err)
		return 127
	}
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}
