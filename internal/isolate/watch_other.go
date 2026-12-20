//go:build !linux

package isolate

import (
	"context"
	"time"
)

// WatchLinks is a tick where there is no netlink; the program runs on Linux only.
func WatchLinks(ctx context.Context) <-chan struct{} {
	out := make(chan struct{}, 1)
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				select {
				case out <- struct{}{}:
				default:
				}
			}
		}
	}()
	return out
}

// WatchTables is WatchLinks where there is no netlink.
func WatchTables(ctx context.Context) <-chan struct{} { return WatchLinks(ctx) }
