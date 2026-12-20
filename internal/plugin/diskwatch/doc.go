// Package diskwatch keeps the soft disk limit of a third-party plugin on a storage pool that can't enforce one (a `dir` pool; see
// .agents/docs/design/third-party-plugins.md, "The owner's answer on question 15", and "As built: the soft-limit watchdog").
//
// The daemon counts what the plugin's folders hold on the host: the exact count (counter, walk_linux.go) walks them with lstat only, never
// following a link, never crossing a mount, each inode once, st_blocks * 512; it is expensive, so how often it runs is decided by the schedule
// (schedule.go): at most 5 % of the time, sooner when the cheap guess says the plugin grew a lot, later while nothing changes. The guess
// (watcher.go) is what the pool's file system says it uses now (statvfs) against what it used at the last exact count. inotify (inotify_linux.go)
// is a dirty signal: the next exact count re-walks only the directories that had an event and keeps the totals of the others.
//
// Only an exact count over a folder's limit acts (the Watcher's OnOver); a guess only brings the next count forward.
package diskwatch

import "time"

// Folder is one folder of a plugin that has a limit: its container's root, or a volume.
type Folder struct {
	// Name says which it is ("root", or the volume's name) in the status and the reasons.
	Name string
	// Path is the folder on the host, built by the daemon from the storage pool's own layout; nothing in it comes from the guest.
	Path string
	// Limit is the folder's soft limit in bytes.
	Limit int64
}

// FolderCount is what the last exact count found in a folder.
type FolderCount struct {
	Name  string
	Bytes int64
	// Incomplete says the count of this folder did not reach everything (the time budget, a tree too deep): Bytes is at least what it says.
	Incomplete bool
}

// Result is what one exact count came to.
type Result struct {
	Folders []FolderCount
	// Entries and Dirs are what was looked at (a count that re-walks only the dirty directories looks at few).
	Entries, Dirs int
	// Full says every directory was read again (the first count, or any count while the tree is unwatched).
	Full bool
	// Incomplete is true when any folder is; Why says why, in a sentence.
	Incomplete bool
	Why        string
	// Skipped counts what was left out on purpose: a mount point inside a folder, which is not the plugin's.
	Skipped int
}

// Watch states.
const (
	// WatchWatching: inotify marks the directories that changed, and a count re-walks only those.
	WatchWatching = "watching"
	// WatchUnwatched: no watches (the budget, the kernel's queue overflowed, or the host would not give any): every count walks everything.
	WatchUnwatched = "unwatched"
)

// Over says a folder holds more than its limit, as an exact count found it.
type Over struct {
	Folder      string
	Used, Limit int64
}

// By is how much it is over.
func (o Over) By() int64 { return o.Used - o.Limit }

// Status is what the daemon can say of a plugin's disk use at one moment.
type Status struct {
	// Folders are the last exact count's, by folder, with each limit.
	Folders []FolderStatus
	// Used is the sum of the folders at the last exact count; Guess is the best guess now (the last count plus what the pool's use grew by since;
	// it can only overstate). Limit is the sum of the limits.
	Used, Guess, Limit int64
	// Counted is when the last exact count finished (zero before the first), Took how long it took (what it cost), Counts how many there were.
	Counted time.Time
	Took    time.Duration
	Counts  int
	// Entries and Dirs are what the last count looked at; Full whether it read everything.
	Entries, Dirs int
	Full          bool
	// Incomplete and Why: the last count did not reach everything.
	Incomplete bool
	Why        string
	// Next is the earliest time the next exact count may run; NextWhy says what decides it ("scheduled", "the guess crossed 90 % of ...").
	Next time.Time
	// Watch is WatchWatching or WatchUnwatched; Watches the directories watched; WatchWhy says why the tree is unwatched.
	Watch    string
	Watches  int
	WatchWhy string
	// Err is why the last count could not run (a folder that is not there).
	Err string
	// Over is set once an exact count found a folder over its limit.
	Over *Over
}

// FolderStatus is one folder's use at the last exact count.
type FolderStatus struct {
	Name       string
	Used       int64
	Limit      int64
	Incomplete bool
}
