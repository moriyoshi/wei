package remote

import (
	"context"
	"errors"
	"os"
	"sync"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// InstallHint is what a person is told when the store program is not there.
const InstallHint = "sudo apt install wei-logs"

// ErrNotInstalled is what Auto answers when nothing is at the store's socket: the package that holds the program
// is not installed (its socket unit makes the file from boot, so a package that is there always has one). It is
// an ErrUnavailable, so everything that handles a store that is down handles this too.
var ErrNotInstalled = &notInstalled{}

type notInstalled struct{}

func (*notInstalled) Error() string {
	return "the log store is not installed (install it with " + InstallHint + ")"
}
func (*notInstalled) Is(target error) bool { return target == logstore.ErrUnavailable }

// Auto is the store of logs.store: auto. It uses the store program when its socket exists and says "not installed"
// when it does not. The socket is looked at the first time a call needs it and again at every call while it
// was not there, and a call that finds the file gone (the package was removed) lets go of the connection and says
// "not installed" too, so that installing or removing the package while the daemon runs needs no restart.
type Auto struct {
	path string

	mu     sync.Mutex
	c      *Client
	closed bool
}

// NewAuto makes the store; nothing is opened or looked at until the first call.
func NewAuto(path string) *Auto { return &Auto{path: path} }

func (a *Auto) present() bool {
	_, err := os.Stat(a.path)
	return err == nil
}

// client is the connection to use, or ErrNotInstalled.
func (a *Auto) client() (*Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, logstore.ErrClosed
	}
	if a.c != nil {
		return a.c, nil
	}
	if !a.present() {
		return nil, ErrNotInstalled
	}
	a.c = NewClient(a.path)
	return a.c, nil
}

// after turns a failure of the connection into "not installed" when the socket file is gone, and lets go of
// the connection then, so that a package that comes back is found by a new one.
func (a *Auto) after(c *Client, err error) error {
	if err == nil || !errors.Is(err, logstore.ErrUnavailable) || a.present() {
		return err
	}
	a.mu.Lock()
	if a.c == c && c != nil {
		a.c = nil
		_ = c.Close()
	}
	a.mu.Unlock()
	return ErrNotInstalled
}

// Reason implements logstore.Describer: why the store is not reachable, "" when it is.
func (a *Auto) Reason() string {
	c, err := a.client()
	if err != nil {
		if errors.Is(err, ErrNotInstalled) {
			return "not installed: install it with " + InstallHint + " (nothing is at " + a.path + ")"
		}
		return err.Error()
	}
	r := c.Reason()
	if r != "" && !a.present() {
		_ = a.after(c, logstore.ErrUnavailable)
		return "not installed: install it with " + InstallHint + " (nothing is at " + a.path + ")"
	}
	return r
}

// Append implements logstore.Store.
func (a *Auto) Append(ctx context.Context, k logstore.Key, recs []api.LogRecord, cp *logstore.Checkpoint) ([]api.LogRecord, int, error) {
	c, err := a.client()
	if err != nil {
		return nil, 0, err
	}
	kept, n, err := c.Append(ctx, k, recs, cp)
	return kept, n, a.after(c, err)
}

// Checkpoint implements logstore.Store.
func (a *Auto) Checkpoint(ctx context.Context, k logstore.Key) (logstore.Checkpoint, bool, error) {
	c, err := a.client()
	if err != nil {
		return logstore.Checkpoint{}, false, err
	}
	cp, ok, err := c.Checkpoint(ctx, k)
	return cp, ok, a.after(c, err)
}

// Query implements logstore.Store.
func (a *Auto) Query(ctx context.Context, k logstore.Key, q logstore.Query) (logstore.Page, error) {
	c, err := a.client()
	if err != nil {
		return logstore.Page{}, err
	}
	p, err := c.Query(ctx, k, q)
	return p, a.after(c, err)
}

// DeleteMachine implements logstore.Store. With no store installed nothing is kept, so the answer is "nothing deleted"
// and not an error: destroying a machine must not complain about a package that was never installed.
func (a *Auto) DeleteMachine(ctx context.Context, k logstore.Key) (logstore.Deleted, error) {
	c, err := a.client()
	if err == nil {
		var d logstore.Deleted
		d, err = c.DeleteMachine(ctx, k)
		err = a.after(c, err)
		if err == nil {
			return d, nil
		}
	}
	if errors.Is(err, ErrNotInstalled) {
		return logstore.Deleted{}, nil
	}
	return logstore.Deleted{}, err
}

// MachineUsage implements logstore.Store.
func (a *Auto) MachineUsage(ctx context.Context, k logstore.Key) (logstore.MachineUsage, error) {
	c, err := a.client()
	if err != nil {
		return logstore.MachineUsage{}, err
	}
	u, err := c.MachineUsage(ctx, k)
	return u, a.after(c, err)
}

// Usage implements logstore.Store.
func (a *Auto) Usage(ctx context.Context) (api.LogStoreUsage, error) {
	c, err := a.client()
	if err != nil {
		return api.LogStoreUsage{}, err
	}
	u, err := c.Usage(ctx)
	return u, a.after(c, err)
}

// Close implements logstore.Store.
func (a *Auto) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	if a.c != nil {
		_ = a.c.Close()
		a.c = nil
	}
	return nil
}

var _ logstore.Store = (*Auto)(nil)
var _ logstore.Describer = (*Auto)(nil)
