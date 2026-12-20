//go:build !windows

package guest

// newShareSys: only the Windows agent mounts the shares of the host; Incus's
// own agent does it on every other system.
func newShareSys() shareSys { return nil }
