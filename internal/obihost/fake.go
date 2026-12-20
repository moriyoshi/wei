package obihost

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Fake is a Controller that runs nothing: it remembers the last set it was given, and answers each instance with the state it was told to (default: running). The
// engine's tests use it; the supervisor's own tests use a fake OBI program.
type Fake struct {
	mu          sync.Mutex
	want        []Instance
	lease       time.Duration
	syncs       int
	states      map[string]Status // by instance Name
	SupportText string            // why the computer can't (default: it can)
	Unreachable error             // returned by every call when set
	Stopped     int
}

// SetState makes the status of the instance with this name be s (ID is filled in).
func (f *Fake) SetState(name string, s Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.states == nil {
		f.states = map[string]Status{}
	}
	f.states[name] = s
}

// SetUnreachable makes every call fail with err (nil: the helper is there again), for a test that changes it while the engine runs.
func (f *Fake) SetUnreachable(err error) {
	f.mu.Lock()
	f.Unreachable = err
	f.mu.Unlock()
}

// Want is the set the last Sync carried, and how many there were.
func (f *Fake) Want() ([]Instance, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Instance(nil), f.want...), f.syncs
}

// Lease is the lease of the last Sync.
func (f *Fake) Lease() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lease
}

func (f *Fake) status() []Status {
	var out []Status
	for _, in := range f.want {
		st, ok := f.states[in.Name]
		if !ok {
			st = Status{State: StateRunning}
		}
		st.ID = in.ID
		out = append(out, st)
	}
	return out
}

// Sync implements Controller.
func (f *Fake) Sync(ctx context.Context, want []Instance, lease time.Duration) (Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Unreachable != nil {
		return Response{}, f.Unreachable
	}
	if f.SupportText != "" && len(want) > 0 {
		return Response{Support: f.SupportText, Error: "this computer can't run OBI for containers: " + f.SupportText}, nil
	}
	for i, in := range want {
		if err := in.Validate(); err != nil {
			return Response{Error: fmt.Sprintf("instances[%d].%v", i, err)}, nil
		}
	}
	f.want, f.lease = append([]Instance(nil), want...), lease
	f.syncs++
	return Response{OK: true, Version: "fake", Status: f.status()}, nil
}

// Support implements Controller.
func (f *Fake) Support(ctx context.Context) (Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Unreachable != nil {
		return Response{}, f.Unreachable
	}
	return Response{OK: true, Support: f.SupportText, Version: "fake"}, nil
}

// Stop implements Controller.
func (f *Fake) Stop(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.want, f.Stopped = nil, f.Stopped+1
	return f.Unreachable
}

var _ Controller = (*Client)(nil)
var _ Controller = (*Fake)(nil)
