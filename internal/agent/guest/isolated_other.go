//go:build windows

package guest

// initIsolated: a Windows agent has no wait-online service of ours to hold the boot: `isolated` is accepted and does nothing.
func (n *netManager) initIsolated() {}
