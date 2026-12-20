//go:build !linux

package guest

// No watcher where the agent has no inotify (the re-check every 30 seconds is the whole of it).
func newFileWatcher() fileWatcher { return nil }
