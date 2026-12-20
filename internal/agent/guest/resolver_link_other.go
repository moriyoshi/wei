//go:build !linux && !windows

package guest

// Only Linux has the link (a dummy interface made through netlink); elsewhere the machine gets the hosts fallback.
func newZoneLinker() zoneLinker { return nil }
