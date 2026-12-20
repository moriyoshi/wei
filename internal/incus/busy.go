package incus

import (
	"context"
	"strings"
	"time"

	"github.com/lxc/incus/v7/shared/api"
)

// IsBusy reports whether err is Incus refusing a request because another
// operation holds the instance: `Instance is busy running a "restart"
// operation`. It is a plain message with no status of its own, and what holds
// the instance is usually over in moments: a guest rebooting, a snapshot being
// copied, a stop that is finishing.
func IsBusy(err error) bool {
	return err != nil && strings.Contains(err.Error(), "is busy running a")
}

// WithBusyRetry returns an API that repeats a change to an instance while
// Incus says it is busy, every poll for at most wait, and then returns the
// last answer as it is. Reads are not repeated.
func WithBusyRetry(a API, wait, poll time.Duration) API {
	return busyRetry{API: a, wait: wait, poll: max(poll, time.Millisecond)}
}

type busyRetry struct {
	API
	wait, poll time.Duration
}

func (b busyRetry) retry(ctx context.Context, f func() error) error {
	deadline := time.Now().Add(b.wait)
	for {
		err := f()
		if !IsBusy(err) || ctx.Err() != nil || time.Now().Add(b.poll).After(deadline) {
			return err
		}
		t := time.NewTimer(b.poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
	}
}

func (b busyRetry) UpdateInstance(ctx context.Context, name string, put api.InstancePut, etag string) error {
	return b.retry(ctx, func() error { return b.API.UpdateInstance(ctx, name, put, etag) })
}

func (b busyRetry) DeleteInstance(ctx context.Context, name string) error {
	return b.retry(ctx, func() error { return b.API.DeleteInstance(ctx, name) })
}

func (b busyRetry) SetState(ctx context.Context, name string, put api.InstanceStatePut) error {
	return b.retry(ctx, func() error { return b.API.SetState(ctx, name, put) })
}

func (b busyRetry) CreateSnapshot(ctx context.Context, name string, post api.InstanceSnapshotsPost) error {
	return b.retry(ctx, func() error { return b.API.CreateSnapshot(ctx, name, post) })
}

func (b busyRetry) DeleteSnapshot(ctx context.Context, name, snapshot string) error {
	return b.retry(ctx, func() error { return b.API.DeleteSnapshot(ctx, name, snapshot) })
}

func (b busyRetry) RenameSnapshot(ctx context.Context, name, snapshot, newName string) error {
	return b.retry(ctx, func() error { return b.API.RenameSnapshot(ctx, name, snapshot, newName) })
}

func (b busyRetry) RestoreSnapshot(ctx context.Context, name, snapshot string, stateful bool) error {
	return b.retry(ctx, func() error { return b.API.RestoreSnapshot(ctx, name, snapshot, stateful) })
}

func (b busyRetry) CopyInstance(ctx context.Context, name, source string, put api.InstancePut) error {
	return b.retry(ctx, func() error { return b.API.CopyInstance(ctx, name, source, put) })
}

func (b busyRetry) PublishInstance(ctx context.Context, name, alias string, props map[string]string, opts ...PublishOption) (string, error) {
	var fp string
	err := b.retry(ctx, func() (err error) { fp, err = b.API.PublishInstance(ctx, name, alias, props, opts...); return })
	return fp, err
}
