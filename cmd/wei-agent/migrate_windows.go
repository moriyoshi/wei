//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

type realWinSys struct{}

func (realWinSys) serviceExists(name string) bool {
	m, err := mgr.Connect()
	if err != nil {
		return false
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return false
	}
	s.Close()
	return true
}

func (realWinSys) withService(name string, f func(*mgr.Service) error) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return err
	}
	defer s.Close()
	return f(s)
}

func (w realWinSys) stopService(name string) error {
	return w.withService(name, func(s *mgr.Service) error { return stopService(s, 30*time.Second) })
}

func (w realWinSys) startService(name string) error {
	return w.withService(name, func(s *mgr.Service) error {
		if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
			return err
		}
		return nil
	})
}

func (w realWinSys) deleteService(name string) error {
	return w.withService(name, func(s *mgr.Service) error {
		if err := s.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return err
		}
		return nil
	})
}

func (realWinSys) pathExists(path string) bool { _, err := os.Lstat(path); return err == nil }

func (realWinSys) isEmptyDir(path string) bool {
	ents, err := os.ReadDir(path)
	return err == nil && len(ents) == 0
}

func (realWinSys) rename(from, to string) error { return os.Rename(from, to) }
func (realWinSys) remove(path string) error     { return os.Remove(path) }

// removeTree deletes a folder; a file that is in use (a job still runs from it) is moved aside and
// left to Windows to delete at the next restart.
func (realWinSys) removeTree(path string) {
	_ = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if os.Remove(p) != nil {
				if pp, err := windows.UTF16PtrFromString(p); err == nil {
					_ = windows.MoveFileEx(pp, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
				}
			}
		}
		return nil
	})
	_ = os.RemoveAll(path)
}
