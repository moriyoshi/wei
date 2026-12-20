//go:build windows

package guest

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

// winShareSys is the system for the shares of the host on Windows.
// UNPROVEN: it has not run on Windows.
type winShareSys struct{ job *jobObject }

func newShareSys() shareSys { return &winShareSys{} }

func (w *winShareSys) Locate() (string, error) {
	var binary string
	if m, err := mgr.Connect(); err == nil {
		defer m.Disconnect()
		if s, err := m.OpenService(virtiofsServiceName); err == nil {
			defer s.Close()
			if c, err := s.Config(); err == nil {
				binary = c.BinaryPathName
			}
		}
	}
	return findVirtiofs(binary, func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.Mode().IsRegular()
	})
}

type winProc struct {
	cmd *exec.Cmd
}

func (p *winProc) Wait() error { return p.cmd.Wait() }
func (p *winProc) Kill() error { return p.cmd.Process.Kill() }

// Start runs virtiofs.exe in a job that ends with the agent: a program left
// over would keep the device, and the next agent could not mount it.
func (w *winShareSys) Start(exe string, args []string, out io.Writer) (shareProc, error) {
	if w.job == nil {
		j, err := newKillOnCloseJob()
		if err != nil {
			return nil, err
		}
		w.job = j
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if err := w.job.add(cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	return &winProc{cmd}, nil
}

func (w *winShareSys) Exists(p string) bool { _, err := os.Stat(p); return err == nil }

func (w *winShareSys) Empty(p string) bool {
	es, err := os.ReadDir(p)
	return err == nil && len(es) == 0
}

func (w *winShareSys) MkdirAll(p string) error { return os.MkdirAll(p, 0o755) }
func (w *winShareSys) Mkdir(p string) error    { return os.Mkdir(p, 0o755) }

// Remove deletes an empty folder and nothing else: os.Remove fails on a folder
// that has files, which is what we want.
func (w *winShareSys) Remove(p string) error { return os.Remove(p) }

// Stale: a reparse point (WinFsp makes its mount point one) that can't be read
// is a mount whose program is gone and whose volume does not exist any more.
// It is looked at without following it, which is what Exists can't do.
func (w *winShareSys) Stale(p string) bool {
	u, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return false
	}
	attrs, err := windows.GetFileAttributes(u)
	if err != nil || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return false
	}
	_, err = os.ReadDir(p)
	return err != nil
}

func (w *winShareSys) Visible(mp string) bool {
	root := mp
	if len(mp) == 2 {
		root = mp + `\`
	}
	if _, err := os.Stat(root); err != nil {
		return false
	}
	if len(mp) == 2 {
		mask, err := windows.GetLogicalDrives()
		return err == nil && mask&(1<<(mp[0]-'A')) != 0
	}
	return true
}

var _ = errors.New
