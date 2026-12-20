package incus

import (
	"context"
	"sync"

	"github.com/lxc/incus/v7/shared/api"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// The Incus agent of a running Windows machine stops answering after a few
// dozen connections to it (a lost wake-up in the virtio socket driver, found on
// Windows Server 2025; JOURNAL.md), and every read of an instance's live state
// is such a connection: Incus asks the guest agent for it. So a running
// Windows machine is read without its state, and nobody else asks the guest
// agent anything while it runs: the daemon's own agent keeps one long session
// to it (package host), and the network state comes from that agent.
//
// WithoutGuestContact makes ListInstances and GetInstance do that. The
// instance it returns has no State; the engine fills it from the guest agent.
// Everything else reads as before. A machine that is not running Windows costs
// one extra light read at most once per instance (to learn what it runs).
func WithoutGuestContact(a API) API { return &quiet{API: a, windows: map[string]bool{}} }

type quiet struct {
	API
	mu      sync.Mutex
	windows map[string]bool // instance -> runs Windows (known from a light read)
}

// runningWindows: a Windows machine that runs, whose guest agent would be
// asked for the state.
func runningWindows(in *api.Instance) bool {
	return in.StatusCode == api.Running && agentapi.GuestOSOfConfig(in.ExpandedConfig) == agentapi.OSWindows
}

func (q *quiet) ListInstances(ctx context.Context) ([]api.InstanceFull, error) {
	light, err := q.API.ListInstancesLight(ctx)
	if err != nil {
		return nil, err
	}
	var skip []string
	q.mu.Lock()
	seen := map[string]bool{}
	for i := range light {
		seen[light[i].Name] = true
		q.windows[light[i].Name] = agentapi.GuestOSOfConfig(light[i].ExpandedConfig) == agentapi.OSWindows
		if runningWindows(&light[i]) {
			skip = append(skip, light[i].Name)
		}
	}
	for n := range q.windows {
		if !seen[n] {
			delete(q.windows, n)
		}
	}
	q.mu.Unlock()
	if len(skip) == 0 {
		return q.API.ListInstances(ctx)
	}
	rest, err := q.API.ListInstancesFullExcept(ctx, skip)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for i := range rest {
		have[rest[i].Name] = true
	}
	for i := range light {
		// An instance that appeared after the light read is in rest and has
		// its state; one that was skipped is added as it was read.
		if runningWindows(&light[i]) && !have[light[i].Name] {
			rest = append(rest, api.InstanceFull{Instance: light[i]})
		}
	}
	return rest, nil
}

func (q *quiet) GetInstance(ctx context.Context, name string) (*api.InstanceFull, string, error) {
	q.mu.Lock()
	known, isWindows := q.windows[name]
	q.mu.Unlock()
	if !known || isWindows {
		in, etag, err := q.API.GetInstanceLight(ctx, name)
		if err != nil {
			return nil, "", err
		}
		q.mu.Lock()
		q.windows[name] = agentapi.GuestOSOfConfig(in.ExpandedConfig) == agentapi.OSWindows
		q.mu.Unlock()
		if runningWindows(in) {
			return &api.InstanceFull{Instance: *in}, etag, nil
		}
	}
	inst, etag, err := q.API.GetInstance(ctx, name)
	return inst, etag, err
}
