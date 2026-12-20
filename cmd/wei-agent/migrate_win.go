package main

import (
	"errors"
	"fmt"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The move from the Windows agent of the name before wei (service and folders
// named incus-provision-agent) to this one: the same sequence as
// migrate_unix.go, with Windows services. It has no build tag so that the
// order of its steps is tested everywhere with a fake system.

// winSys is what the move asks of Windows.
type winSys interface {
	serviceExists(name string) bool
	stopService(name string) error
	startService(name string) error
	deleteService(name string) error
	pathExists(path string) bool
	// isEmptyDir is true for a folder that holds nothing.
	isEmptyDir(path string) bool
	rename(from, to string) error
	remove(path string) error
	// removeTree deletes a folder; what is in use is left for the next restart.
	removeTree(path string)
}

type winMover struct {
	sys        winSys
	moved      bool
	movedState bool
}

func (m *winMover) present() bool {
	return m.sys.serviceExists(api.LegacyServiceName) || m.sys.pathExists(api.LegacyWindowsInstallPath) || m.sys.pathExists(api.LegacyWindowsStateDir)
}

// begin stops the old service (jobs are processes of their own and keep running; the caller defers an update while there are any) and moves the state folder.
func (m *winMover) begin() error {
	m.moved = true
	if m.sys.serviceExists(api.LegacyServiceName) {
		if err := m.sys.stopService(api.LegacyServiceName); err != nil {
			return fmt.Errorf("stop the old agent: %w", err)
		}
	}
	if !m.sys.pathExists(api.LegacyWindowsStateDir) {
		return nil
	}
	if m.sys.pathExists(api.WindowsStateDir) {
		if !m.sys.isEmptyDir(api.WindowsStateDir) {
			return fmt.Errorf("both %s and %s hold data; not moving one over the other", api.LegacyWindowsStateDir, api.WindowsStateDir)
		}
		if err := m.sys.remove(api.WindowsStateDir); err != nil {
			return err
		}
	}
	if err := m.sys.rename(api.LegacyWindowsStateDir, api.WindowsStateDir); err != nil {
		return fmt.Errorf("move the state of the old agent: %w", err)
	}
	m.movedState = true
	return nil
}

// undo takes the new service away, puts the state back and starts the old agent.
func (m *winMover) undo() error {
	if !m.moved {
		return nil
	}
	var errs []error
	if m.sys.serviceExists(api.ServiceName) {
		_ = m.sys.stopService(api.ServiceName)
		if err := m.sys.deleteService(api.ServiceName); err != nil {
			errs = append(errs, err)
		}
	}
	if m.movedState {
		if err := m.sys.rename(api.WindowsStateDir, api.LegacyWindowsStateDir); err != nil {
			errs = append(errs, fmt.Errorf("move the state back: %w", err))
		} else {
			m.movedState = false
		}
	}
	m.sys.removeTree(api.WindowsInstallDir)
	if m.sys.serviceExists(api.LegacyServiceName) {
		if err := m.sys.startService(api.LegacyServiceName); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// finish removes the old service and its files once the new agent answers.
func (m *winMover) finish() {
	if m.sys.serviceExists(api.LegacyServiceName) {
		_ = m.sys.deleteService(api.LegacyServiceName)
	}
	m.sys.removeTree(api.LegacyWindowsInstallDir)
}
