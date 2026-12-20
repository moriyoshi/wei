package check

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/windows"
)

// Resolve only system DLL exports. Missing WSL support must produce a
// diagnostic on Windows installations without the optional component.
var api = windows.NewLazySystemDLL("wslapi.dll")

func bind(name string, fn any) error {
	proc := api.NewProc(name)
	if err := proc.Find(); err != nil {
		return fmt.Errorf("WSL API %s unavailable: %w", name, err)
	}
	purego.RegisterFunc(fn, proc.Addr())
	return nil
}

func IsRegistered(name string) (bool, error) {
	var registered func(*uint16) int32
	if err := bind("WslIsDistributionRegistered", &registered); err != nil {
		return false, err
	}
	distro, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return false, err
	}
	return registered(distro) != 0, nil
}

func Registered(name string) error {
	registered, err := IsRegistered(name)
	if err != nil {
		return err
	}
	if !registered {
		return fmt.Errorf("WSL distribution %q is not registered. Install it and complete first-run setup", name)
	}
	return nil
}

// WslLaunch uses the default account and its Linux home directory. Neither
// the shell command nor its arguments are constructed from guest output.
const command = "/usr/lib/wei/wait-ready 180 >/dev/null && printf R && exec /usr/bin/cat >/dev/null"

func Hold(ctx context.Context, name string, ready chan struct{}) error {
	if err := Registered(name); err != nil {
		return err
	}
	return supervise(ctx, ready, func(in, out *os.File) error {
		return run(name, command, in, out)
	})
}

func run(name, cmd string, in, out *os.File) error {
	var launch func(*uint16, *uint16, int32, uintptr, uintptr, uintptr, *windows.Handle) int32
	if err := bind("WslLaunch", &launch); err != nil {
		return err
	}
	distro, _ := windows.UTF16PtrFromString(name)
	program, _ := windows.UTF16PtrFromString(cmd)
	// WSL needs a pipe even for discarded stderr. Drain it so a verbose
	// startup failure cannot block the command or reach the host UI.
	drain, stderr, err := os.Pipe()
	if err != nil {
		return err
	}
	defer stderr.Close()
	if err := private(drain); err != nil {
		drain.Close()
		return err
	}
	go func() { defer drain.Close(); _, _ = io.Copy(io.Discard, drain) }()
	var process windows.Handle
	hr := launch(distro, program, 0, in.Fd(), out.Fd(), stderr.Fd(), &process)
	runtime.KeepAlive(in)
	runtime.KeepAlive(out)
	if hr < 0 {
		return fmt.Errorf("WslLaunch failed (HRESULT 0x%08X)", uint32(hr))
	}
	defer windows.CloseHandle(process)
	if _, err := windows.WaitForSingleObject(process, windows.INFINITE); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(process, &code); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("WSL session exited with code %d. Check first-run setup and Incus readiness", code)
	}
	return nil
}

// Never let a relay inherit the parent end and prevent EOF on Quit.
func private(f *os.File) error {
	return windows.SetHandleInformation(windows.Handle(f.Fd()), windows.HANDLE_FLAG_INHERIT, 0)
}

// ConfigureAccount runs only in a fresh import that defaults to root.
// Read the username and the hash from the same pipe, never shell source.
// WSL imports start with the SDK's three default flags (interop, PATH, mounts).
func ConfigureAccount(name, user string, hash []byte) error {
	var configure func(*uint16, uint32, uint32) int32
	if err := bind("WslConfigureDistribution", &configure); err != nil {
		return err
	}
	in, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer in.Close()
	defer writer.Close()
	if err := private(writer); err != nil {
		return err
	}
	// These bounded writes (32-byte name and 60-byte bcrypt hash) fit in
	// an empty pipe. EOF is required by oobe.sh's single-line check.
	if _, err := writer.WriteString(user + "\n"); err != nil {
		return err
	}
	if _, err := writer.Write(hash); err != nil {
		return err
	}
	if _, err := writer.WriteString("\n"); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	drain, out, err := os.Pipe()
	if err != nil {
		return err
	}
	defer out.Close()
	if err := private(drain); err != nil {
		drain.Close()
		return err
	}
	go func() { defer drain.Close(); _, _ = io.Copy(io.Discard, drain) }()
	const setup = `IFS= read -r username && exec /usr/lib/wei/oobe.sh --user "$username" --password-hash-stdin`
	if err := run(name, setup, in, out); err != nil {
		return fmt.Errorf("Could not create the Linux account. Check that the username is available and reopen wei to retry: %w", err)
	}
	distro, _ := windows.UTF16PtrFromString(name)
	const defaultFlags = 1 | 2 | 4
	const defaultUID = 10000 // UID_WANTED in oobe.sh
	if hr := configure(distro, defaultUID, defaultFlags); hr < 0 {
		return fmt.Errorf("Could not select the default Linux account (HRESULT 0x%08X)", uint32(hr))
	}
	return nil
}
