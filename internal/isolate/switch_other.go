//go:build !linux

package isolate

import (
	"context"
	"errors"
)

// NetlinkSwitch is the Switch of the kernel; there is none off Linux, where the program does not run.
type NetlinkSwitch struct{}

var errNoSwitch = errors.New("a bridge's static switch is made by netlink, which is Linux's")

var _ Switch = NetlinkSwitch{}

// Pin implements Switch.
func (NetlinkSwitch) Pin(ctx context.Context, bridge, port, mac string) error { return errNoSwitch }

// Unpin implements Switch.
func (NetlinkSwitch) Unpin(ctx context.Context, bridge, port, mac string) error { return errNoSwitch }

// Pinned implements Switch.
func (NetlinkSwitch) Pinned(ctx context.Context, bridge, port, mac string) error { return errNoSwitch }
