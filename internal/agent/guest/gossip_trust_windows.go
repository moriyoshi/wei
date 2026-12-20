//go:build windows

package guest

// envCAInSystemTrust: a Windows machine has no relay to the plugin (certsSupported), so `wei-agent gossip` never gets as far as asking.
func envCAInSystemTrust(root, rootPEM string) bool { return false }
