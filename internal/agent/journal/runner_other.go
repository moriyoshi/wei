//go:build !linux

package journal

import (
	"context"
	"errors"
)

// ExecRunner is the runner of a system with no systemd journal (Windows: the
// event log is not read yet).
type ExecRunner struct {
	Journalctl string
	Dirs       []string
}

var errUnsupported = errors.New("not supported on this system")

func (r *ExecRunner) Unavailable() string {
	return "this system has no systemd journal; its own log (on Windows the event log) is not read yet"
}
func (r *ExecRunner) BootID() string { return "" }
func (r *ExecRunner) Follow(context.Context, Args) (Proc, error) {
	return nil, errUnsupported
}
func (r *ExecRunner) Tail(context.Context) (*Entry, error) { return nil, errUnsupported }
