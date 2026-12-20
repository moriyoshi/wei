package main

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tailscale.com/tsnet"
)

// retryLogouts finishes what remove could not: a device whose keys are kept
// because the control server could not be reached is logged out now, and its
// directory deleted. One attempt at a time, for each directory that has the
// marker and is not the directory of a live device.
func (s *supervisor) retryLogouts(ctx context.Context) {
	ents, err := os.ReadDir(s.o.StateDir)
	if err != nil {
		return
	}
	s.mu.Lock()
	live := map[string]bool{}
	for _, n := range s.nodes {
		live[n.dir] = true
	}
	for d := range s.removing {
		live[d] = true
	}
	reconciled := s.reconciled
	s.mu.Unlock()
	for _, e := range ents {
		dir := filepath.Join(s.o.StateDir, e.Name())
		if !e.IsDir() || live[dir] || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, pendingMarker)); err != nil {
			// Keys of a device that nobody is running: its machine was destroyed (or disabled) while
			// this program was not running or could not finish. Once the list of machines has been read
			// and says the machine is not there, the device is logged out like any other.
			if !reconciled {
				continue
			}
			_ = os.WriteFile(filepath.Join(dir, pendingMarker), nil, 0o600)
			s.o.Log.Warn("keys of a device that no machine uses; it is logged out and they are deleted", "dir", e.Name())
		}
		if ctx.Err() != nil {
			return
		}
		if s.logoutOnce(ctx, dir, e.Name()) {
			_ = os.RemoveAll(dir)
			base, _, _ := strings.Cut(e.Name(), ".")
			s.o.Log.Info("device logged out; its keys are deleted", "node", base)
		}
	}
}

// logoutOnce starts the device from its kept keys, logs it out and stops it.
func (s *supervisor) logoutOnce(ctx context.Context, dir, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(s.o.LogoutTimeout, 20*time.Second))
	defer cancel()
	srv := &tsnet.Server{Dir: dir, Hostname: name, ControlURL: s.o.ControlURL, AuthKey: s.o.AuthKey, Ephemeral: s.o.Ephemeral,
		UserLogf: func(string, ...any) {}}
	defer func() { _ = srv.Close() }()
	if _, err := srv.Up(ctx); err != nil {
		return false
	}
	lc, err := srv.LocalClient()
	if err != nil {
		return false
	}
	return lc.Logout(ctx) == nil
}
