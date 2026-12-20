//go:build windows

package guest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

const (
	defaultStateDir   = api.WindowsStateDir
	defaultSocketPath = api.WindowsSocketPath
)

// onlyAdminsSDDL is a protected DACL (nothing is inherited from the parent
// directory) that gives full control to LocalSystem and the Administrators
// group, and to nobody else. It is inherited by what is created inside.
const onlyAdminsSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// lockDown makes dir private to SYSTEM and Administrators.
func lockDown(dir string) error {
	sd, err := windows.SecurityDescriptorFromString(onlyAdminsSDDL)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// defaultSelfCmd runs the agent's own file again. The runner of a job and the
// helpers are processes of this very program.
func defaultSelfCmd(args ...string) *exec.Cmd {
	exe := selfExe()
	if exe == "" {
		exe = api.WindowsInstallPath
	}
	if _, err := os.Stat(exe); err != nil {
		exe = api.WindowsInstallPath // this file was replaced by an upgrade
	}
	return exec.Command(exe, args...)
}

// Serve listens on the local endpoint until ctx ends. Running jobs are
// separate processes and are unaffected by it returning.
//
// The endpoint is a Unix-domain socket (Windows 10 1803 and Windows Server 2019
// or later have them) in a directory only SYSTEM and Administrators can open,
// not a TCP port and not a named pipe, which Go has no listener for.
func (s *Server) Serve(ctx context.Context) error {
	runDir := filepath.Dir(s.opts.SocketPath)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	for _, d := range []string{s.opts.StateDir, runDir} {
		if err := lockDown(d); err != nil {
			return fmt.Errorf("restrict %s to administrators: %w", d, err)
		}
	}
	// A named mutex does what flock does on Linux: only one agent at a time,
	// for as long as the process lives.
	name, _ := windows.UTF16PtrFromString(`Global\wei-agent`)
	mu, err := windows.CreateMutex(nil, false, name)
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(mu)
		return ErrAlreadyRunning
	}
	defer windows.CloseHandle(mu)

	_ = os.Remove(s.opts.SocketPath)
	ln, err := net.Listen("unix", s.opts.SocketPath)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.opts.SocketPath, err)
	}
	defer os.Remove(s.opts.SocketPath)
	return s.serveOn(ctx, ln)
}
