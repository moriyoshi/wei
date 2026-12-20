//go:build !linux

package imagecheck

// RaiseLoopback does nothing off Linux: a plugin's container is a Linux container.
func RaiseLoopback() {}
