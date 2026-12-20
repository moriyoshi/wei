//go:build !linux

package isolate

import (
	"context"
	"errors"
	"net/netip"
)

// NetlinkConntrack is the Conntrack of the kernel; there is none off Linux, where the program does not run.
type NetlinkConntrack struct{}

var errNoConntrack = errors.New("the tracked connections are read by netlink, which is Linux's")

var _ Conntrack = NetlinkConntrack{}

// Cut implements Conntrack.
func (NetlinkConntrack) Cut(ctx context.Context, prefix netip.Prefix, keep func(Flow) bool) (int, error) {
	return 0, errNoConntrack
}

// Available implements Conntrack.
func (NetlinkConntrack) Available() error { return errNoConntrack }
