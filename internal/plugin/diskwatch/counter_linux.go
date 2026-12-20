//go:build linux

package diskwatch

import (
	"context"
	"time"

	"golang.org/x/sys/unix"
)

func newRealCounter(folders []Folder, maxWatches int) (counterAPI, error) {
	return &realCounter{c: newCounter(folders, maxWatches)}, nil
}

type realCounter struct{ c *counter }

func (r *realCounter) Count(ctx context.Context, deadline time.Time) (Result, error) {
	return r.c.Count(ctx, deadline)
}
func (r *realCounter) watchState() (string, int, string) { return r.c.watchState() }
func (r *realCounter) changed() bool                     { return r.c.changed() }
func (r *realCounter) close()                            { r.c.close() }

// StatfsUsed is how much of the file system that holds path is in use, in bytes: what statvfs says is not free.
func StatfsUsed(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return (st.Blocks - st.Bfree) * uint64(st.Bsize), nil
}
