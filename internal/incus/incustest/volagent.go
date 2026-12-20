package incustest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/incus"
)

// volAgentState is what a fake guest agent holds of volumes (api/volumes.go): the projections it was given (the files are kept so that
// a test can read them, as it would read the machine), and the guest's end of the control session.
type volAgentState struct {
	proj  map[string]agentapi.VolumeProjection
	sess  *mux.Session
	opens int
	puts  int
}

func (g *guest) endVolumes(reboot bool) {
	if g.vol == nil {
		return
	}
	if g.vol.sess != nil {
		_ = g.vol.sess.Close()
		g.vol.sess = nil
	}
	if reboot {
		// A reboot forgets a tmpfs; the files of a config volume are on the disk and stay.
		for n, p := range g.vol.proj {
			if p.Kind == agentapi.ProjectionSecret {
				delete(g.vol.proj, n)
			}
		}
	}
}

var _ incus.VolumeAgent = (*agentConn)(nil)

// OldVolumes makes the agents of this world ones that project no volumes (volumes/1).
func (w *World) OldVolumes(v bool) { w.mu.Lock(); w.oldVolumes = v; w.mu.Unlock() }

func (a *agentConn) volumesCheck() error {
	a.w.mu.Lock()
	old := a.w.oldVolumes
	a.w.mu.Unlock()
	if old {
		return fmt.Errorf("%w: the agent in the machine has no volumes/1", host.ErrAgentTooOld)
	}
	return nil
}

func (g *guest) volState() *volAgentState {
	if g.vol == nil {
		g.vol = &volAgentState{proj: map[string]agentapi.VolumeProjection{}}
	}
	return g.vol
}

func projectedOf(name string, p agentapi.VolumeProjection, changed bool) *agentapi.VolumeProjected {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%s|", p.Kind, p.Owner, p.Mode)
	files := slices.Clone(p.Files)
	slices.SortFunc(files, func(a, b agentapi.VolumeProjectionFile) int { return strings.Compare(a.Name, b.Name) })
	n := 0
	for _, f := range files {
		fmt.Fprintf(h, "%s|%d|", f.Name, len(f.Data))
		h.Write(f.Data)
		n += len(f.Data)
	}
	return &agentapi.VolumeProjected{Name: name, Kind: p.Kind, Path: p.Path, Version: p.Version, Digest: hex.EncodeToString(h.Sum(nil))[:16],
		Files: len(p.Files), Bytes: n, Changed: changed, Tmpfs: p.Kind == agentapi.ProjectionSecret}
}

// PutVolumeProjection implements incus.VolumeAgent.
func (a *agentConn) PutVolumeProjection(ctx context.Context, name string, p agentapi.VolumeProjection) (*agentapi.VolumeProjected, error) {
	if err := a.volumesCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if !agentapi.ValidVolumeName(name) {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: "bad volume name"}
	}
	if err := p.Validate(); err != nil {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: err.Error()}
	}
	win := a.isWindows()
	if win && !strings.Contains(p.Path, `:\`) || !win && !strings.HasPrefix(p.Path, "/") {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: fmt.Sprintf("path: %q is not a path of this machine", p.Path)}
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	st := g.volState()
	for n, o := range st.proj {
		if n != name && o.Path == p.Path {
			return nil, &host.RemoteError{Status: 409, Code: agentapi.CodeConflict, Message: fmt.Sprintf("path: %s is where volume %s is", p.Path, n)}
		}
	}
	old, had := st.proj[name]
	st.puts++
	next := agentapi.VolumeProjection{Kind: p.Kind, Path: p.Path, Version: p.Version, Owner: p.Owner, Mode: p.Mode, Files: slices.Clone(p.Files)}
	st.proj[name] = next
	changed := !had || projectedOf(name, old, false).Digest != projectedOf(name, next, false).Digest || old.Path != next.Path
	return projectedOf(name, next, changed), nil
}

// DeleteVolumeProjection implements incus.VolumeAgent.
func (a *agentConn) DeleteVolumeProjection(ctx context.Context, name string) error {
	if err := a.volumesCheck(); err != nil {
		return err
	}
	g, err := a.guest()
	if err != nil {
		return err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.vol != nil {
		delete(g.vol.proj, name)
	}
	return nil
}

// VolumeProjections implements incus.VolumeAgent.
func (a *agentConn) VolumeProjections(ctx context.Context) (*agentapi.VolumeProjections, error) {
	if err := a.volumesCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	out := &agentapi.VolumeProjections{Volumes: []agentapi.VolumeProjected{}}
	if g.vol != nil {
		for n, p := range g.vol.proj {
			out.Volumes = append(out.Volumes, *projectedOf(n, p, false))
		}
	}
	slices.SortFunc(out.Volumes, func(a, b agentapi.VolumeProjected) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// DialVolumesControl implements incus.VolumeAgent. The guest's end is kept for the test (World.VolumesGuest).
func (a *agentConn) DialVolumesControl(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	if err := a.volumesCheck(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	hc, gc := net.Pipe()
	type res struct {
		s   *mux.Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := mux.Client(gc, gc, gc, mux.Config{Agent: "fake-guest", MaxStreams: 256})
		ch <- res{s, err}
	}()
	cfg.Agent = "wei"
	hs, err := mux.Server(hc, hc, hc, cfg)
	if err != nil {
		hc.Close()
		gc.Close()
		return nil, err
	}
	var r res
	select {
	case r = <-ch:
	case <-time.After(10 * time.Second):
		_ = hs.Close()
		return nil, fmt.Errorf("%w: the fake guest did not answer", host.ErrUnreachable)
	}
	if r.err != nil {
		_ = hs.Close()
		return nil, r.err
	}
	a.w.mu.Lock()
	st := g.volState()
	if st.sess != nil {
		_ = st.sess.Close() // a newer stream replaces an older one
	}
	st.sess = r.s
	st.opens++
	a.w.mu.Unlock()
	return hs, nil
}

// VolumesGuest is the guest's end of the control session of a machine's volumes (nil when there is none): a test opens the streams of
// a program's requests on it.
func (w *World) VolumesGuest(instance string) *mux.Session {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.vol != nil {
		return g.vol.sess
	}
	return nil
}

// VolumeProjected is what the machine's agent holds under a volume's name (false: nothing).
func (w *World) VolumeProjected(instance, name string) (agentapi.VolumeProjection, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.vol != nil {
		p, ok := g.vol.proj[name]
		return p, ok
	}
	return agentapi.VolumeProjection{}, false
}

// VolumePuts is how many projections the machine's agent was sent.
func (w *World) VolumePuts(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.vol != nil {
		return g.vol.puts
	}
	return 0
}
