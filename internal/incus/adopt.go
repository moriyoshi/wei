package incus

import (
	"context"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/legacy"
)

// The product had another name (incus-provision) when the first instances and
// networks were made, and its labels on them still say so. Two things follow:
//
//   - What the engine reads has the labels under the new names, whichever a
//     given object carries (WithLegacyLabels). A write that sends back a
//     config it read therefore writes the new names, and the old ones are
//     gone with it.
//   - A pass the engine runs when the machine is idle (LabelAdopter) rewrites
//     the labels of objects that are ours and still carry the old ones.
//
// Whose an object is, is for the caller to decide (the engine uses the same
// rules as for any other object); this layer never decides it.

// LabelAdopter is what the engine asks of the Incus it uses for the pass that
// rewrites old labels. Its reads are not adopted.
type LabelAdopter interface {
	// LegacyInstances lists the instances that carry a label of the old name.
	LegacyInstances(ctx context.Context) ([]string, error)
	// AdoptInstance rewrites the labels of one instance (name old to new) with
	// the ETag it read them under, so a change made meanwhile is not undone.
	// It reports whether anything was rewritten.
	AdoptInstance(ctx context.Context, name string) (bool, error)
	// LegacyNetworks lists the networks that carry a label of the old name.
	LegacyNetworks(ctx context.Context) ([]string, error)
	// AdoptNetwork is AdoptInstance for a network.
	AdoptNetwork(ctx context.Context, name string) (bool, error)
}

// WithLegacyLabels returns an API whose reads show the labels of the old name
// under the new one, and which is a LabelAdopter.
func WithLegacyLabels(a API) API { return &adopting{API: a} }

type adopting struct{ API }

var _ LabelAdopter = (*adopting)(nil)

func adoptInstance(in *api.Instance) {
	in.Config, _ = legacy.Adopt(in.Config)
	in.ExpandedConfig, _ = legacy.Adopt(in.ExpandedConfig)
}

func adoptFull(in *api.InstanceFull) {
	adoptInstance(&in.Instance)
	for i := range in.Snapshots {
		in.Snapshots[i].Config, _ = legacy.Adopt(in.Snapshots[i].Config)
		in.Snapshots[i].ExpandedConfig, _ = legacy.Adopt(in.Snapshots[i].ExpandedConfig)
	}
}

func adoptNetwork(n *api.Network) { n.Config, _ = legacy.Adopt(n.Config) }

func (a *adopting) ListInstances(ctx context.Context) ([]api.InstanceFull, error) {
	out, err := a.API.ListInstances(ctx)
	for i := range out {
		adoptFull(&out[i])
	}
	return out, err
}

func (a *adopting) ListInstancesFullExcept(ctx context.Context, names []string) ([]api.InstanceFull, error) {
	out, err := a.API.ListInstancesFullExcept(ctx, names)
	for i := range out {
		adoptFull(&out[i])
	}
	return out, err
}

func (a *adopting) ListInstancesLight(ctx context.Context) ([]api.Instance, error) {
	out, err := a.API.ListInstancesLight(ctx)
	for i := range out {
		adoptInstance(&out[i])
	}
	return out, err
}

func (a *adopting) GetInstance(ctx context.Context, name string) (*api.InstanceFull, string, error) {
	in, etag, err := a.API.GetInstance(ctx, name)
	if in != nil {
		adoptFull(in)
	}
	return in, etag, err
}

func (a *adopting) GetInstanceLight(ctx context.Context, name string) (*api.Instance, string, error) {
	in, etag, err := a.API.GetInstanceLight(ctx, name)
	if in != nil {
		adoptInstance(in)
	}
	return in, etag, err
}

func (a *adopting) ListNetworks(ctx context.Context) ([]api.Network, error) {
	out, err := a.API.ListNetworks(ctx)
	for i := range out {
		adoptNetwork(&out[i])
	}
	return out, err
}

func (a *adopting) GetNetwork(ctx context.Context, name string) (*api.Network, error) {
	n, err := a.API.GetNetwork(ctx, name)
	if n != nil {
		adoptNetwork(n)
	}
	return n, err
}

// UpdateInstance never writes a label of the old name: what it was given came
// from an adopted read, or from a caller that knows only the new names.
func (a *adopting) UpdateInstance(ctx context.Context, name string, put api.InstancePut, etag string) error {
	put.Config, _ = legacy.Adopt(put.Config)
	return a.API.UpdateInstance(ctx, name, put, etag)
}

func (a *adopting) LegacyInstances(ctx context.Context) ([]string, error) {
	all, err := a.API.ListInstancesLight(ctx) // not adopted: the inner API
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range all {
		if legacy.HasLabels(all[i].Config) {
			out = append(out, all[i].Name)
		}
	}
	return out, nil
}

func (a *adopting) AdoptInstance(ctx context.Context, name string) (bool, error) {
	in, etag, err := a.API.GetInstanceLight(ctx, name)
	if err != nil {
		if IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	cfg, changed := legacy.Adopt(in.Config)
	if !changed {
		return false, nil
	}
	put := in.Writable()
	put.Config = cfg
	// A stale ETag is a conflict: somebody changed the instance since the
	// read, and the next pass looks again.
	if err := a.API.UpdateInstance(ctx, name, put, etag); err != nil {
		return false, err
	}
	return true, nil
}

func (a *adopting) LegacyNetworks(ctx context.Context) ([]string, error) {
	all, err := a.API.ListNetworks(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range all {
		if legacy.HasLabels(all[i].Config) {
			out = append(out, all[i].Name)
		}
	}
	return out, nil
}

func (a *adopting) AdoptNetwork(ctx context.Context, name string) (bool, error) {
	changed := false
	err := a.API.UpdateNetworkConfig(ctx, name, func(cfg map[string]string) map[string]string {
		out, ch := legacy.Adopt(cfg)
		changed = ch
		return out
	})
	return changed, err
}
