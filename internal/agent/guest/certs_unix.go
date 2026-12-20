//go:build !windows

package guest

import (
	"os"
	"path/filepath"
	"syscall"
)

// certsSupported: a Unix guest has the relay's socket.
const certsSupported = true

// lockCerts takes the lock that the agent and `wei-agent cert` share while they change the records, and returns what releases it.
func lockCerts(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
