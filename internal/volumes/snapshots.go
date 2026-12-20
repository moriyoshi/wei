package volumes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// Snapshots of volumes (docs/volumes.md, "Snapshots").
//
//   - A shared volume's snapshots are Incus's own (custom volume snapshots in the volume's pool); the daemon keeps no record of them.
//     Incus refuses to restore one while a running instance has the volume, so the daemon refuses first, naming the machines, and
//     changes nothing on them (it does not stop a machine, and does not take a device away from a running one).
//   - A config volume's files are the daemon's, and so are its snapshots (copies of the files, in the record, with the volume).
//   - A secret volume has no snapshots: its values are write-only, and a snapshot would keep the ones a person set aside.

// snapRec is a snapshot of a config volume.
type snapRec struct {
	Name  string            `json:"name"`
	At    time.Time         `json:"at"`
	By    string            `json:"by,omitempty"`
	Files map[string][]byte `json:"files,omitempty"`
}

func (r *snapRec) size() int64 { return totalSize(r.Files) }

func noSnapshots(r *record) error {
	return conflict(api.CodeVolumeNoSnapshots, "volume %s is a secret volume, which has no snapshots: its values are write-only, and a snapshot would keep values that were set aside (set the files again instead)", r.Name)
}

func noSuchSnapshot(vol, snap string) error {
	return engine.NotFound("volume %s has no snapshot named %q", vol, snap)
}

// snapView is the API's view of a config volume's snapshot.
func snapView(env string, r *record, x *snapRec) api.VolumeSnapshot {
	return api.VolumeSnapshot{Name: api.Name(x.Name), Volume: api.Name(r.Name), Environment: api.Name(env), Kind: api.VolumeConfig, CreatedAt: x.At, Files: len(x.Files), SizeBytes: x.size()}
}

// snapTarget finds the volume for a snapshot call. change says that the call changes the volume (a kept volume answers 404 to those, as
// it does to every other change).
func (s *Service) snapTarget(ctx context.Context, env, name string, change bool) (*record, []MachineInfo, error) {
	var ms []MachineInfo
	var err error
	if change {
		ms, err = s.checkEnvironment(ctx, env)
	} else {
		ms, err = s.checkKept(ctx, env)
	}
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	s.mu.Unlock()
	if r == nil {
		return nil, nil, engine.NotFound("no volume named %q in environment %q", name, env)
	}
	if r.Kind == string(api.VolumeSecret) {
		return nil, nil, noSnapshots(r)
	}
	if change {
		// A plugin's skills are what its package says: a snapshot's files put back would be another text.
		if err := s.guardPlugin(r, "its snapshots"); err != nil {
			return nil, nil, err
		}
	}
	return r, ms, nil
}

func (s *Service) storageSnapErr(r *record, err error) error {
	switch {
	case errors.Is(err, ErrNoVolume):
		return engine.NotFound("the Incus volume of %s is not there", r.Name)
	case errors.Is(err, ErrForeign):
		return conflict(api.CodeVolumeForeign, "the Incus volume %s is not one this daemon made; it is left alone", r.Incus)
	}
	return err
}

// setSnapCount keeps how many snapshots a shared volume has, which the cap counts (each at the volume's size).
func (s *Service) setSnapCount(r *record, n int) {
	s.mu.Lock()
	changed := r.SnapCount != n
	if changed {
		r.SnapCount = n
		_ = s.saveLocked()
	}
	s.mu.Unlock()
	if changed {
		s.notify()
	}
}

// refreshSnapCounts looks at the snapshots of the environment's shared volumes in the pool and records how many each has, so that the cap
// counts snapshots that were taken some other way too. It does nothing when there is no cap.
func (s *Service) refreshSnapCounts(ctx context.Context, env string) {
	if s.o.MaxTotalBytes <= 0 {
		return
	}
	s.mu.Lock()
	var rs []*record
	if e := s.d.Environments[env]; e != nil {
		for _, r := range e.Volumes {
			if r.Kind == string(api.VolumeShared) && r.Ready && r.Pool != "" && !r.deleting {
				rs = append(rs, r)
			}
		}
	}
	s.mu.Unlock()
	for _, r := range rs {
		s.mu.Lock()
		pool, obj := r.Pool, r.Incus
		s.mu.Unlock()
		if list, err := s.o.Storage.Snapshots(ctx, pool, obj); err == nil {
			s.setSnapCount(r, len(list))
		}
	}
}

// Snapshots lists the snapshots of a volume, newest first.
func (s *Service) Snapshots(ctx context.Context, env, name string) ([]api.VolumeSnapshot, error) {
	r, _, err := s.snapTarget(ctx, env, name, false)
	if err != nil {
		return nil, err
	}
	out := []api.VolumeSnapshot{}
	if r.Kind == string(api.VolumeConfig) {
		s.mu.Lock()
		for i := range r.Snaps {
			out = append(out, snapView(env, r, &r.Snaps[i]))
		}
		s.mu.Unlock()
	} else {
		s.mu.Lock()
		pool, obj, ready := r.Pool, r.Incus, r.Ready
		s.mu.Unlock()
		if ready && pool != "" {
			list, err := s.o.Storage.Snapshots(ctx, pool, obj)
			if err != nil {
				if errors.Is(err, ErrNoVolume) {
					return out, nil
				}
				return nil, s.storageSnapErr(r, err)
			}
			for _, x := range list {
				out = append(out, api.VolumeSnapshot{Name: api.Name(x.Name), Volume: api.Name(r.Name), Environment: api.Name(env), Kind: api.VolumeShared, CreatedAt: x.CreatedAt.UTC()})
			}
			s.setSnapCount(r, len(list))
		}
	}
	slices.SortStableFunc(out, func(a, b api.VolumeSnapshot) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out, nil
}

// SaveSnapshot takes a snapshot of a volume as it is now.
func (s *Service) SaveSnapshot(ctx context.Context, env, name, snap, by string) (api.VolumeSnapshot, error) {
	s.op.Lock()
	defer s.op.Unlock()
	if !api.ValidName(snap) {
		return api.VolumeSnapshot{}, invalid("/name", "%q is not a valid snapshot name: letters, digits, '-' and '_', at most 63, starting with a letter or digit", snap)
	}
	r, _, err := s.snapTarget(ctx, env, name, true)
	if err != nil {
		return api.VolumeSnapshot{}, err
	}
	if r.Kind == string(api.VolumeConfig) {
		return s.saveConfigSnapshot(env, r, snap, by)
	}
	if err := s.ensure(ctx, env, r); err != nil {
		return api.VolumeSnapshot{}, err
	}
	s.mu.Lock()
	pool, obj := r.Pool, r.Incus
	s.mu.Unlock()
	list, err := s.o.Storage.Snapshots(ctx, pool, obj)
	if err != nil {
		return api.VolumeSnapshot{}, s.storageSnapErr(r, err)
	}
	if len(list) >= api.MaxVolumeSnapshots && !slices.ContainsFunc(list, func(x Snap) bool { return x.Name == snap }) {
		err := engine.Conflict("volume %s has %d snapshots, the most there are: delete one first", r.Name, len(list))
		s.note(env, "snapshot", r.Name, "", "", by, "refused", err.Error())
		return api.VolumeSnapshot{}, err
	}
	// Each snapshot counts at the volume's size in volumes.max_total_bytes. The count is made right first (a snapshot made some other way
	// counts), and a name that exists is a conflict before the cap is.
	if !slices.ContainsFunc(list, func(x Snap) bool { return x.Name == snap }) {
		s.setSnapCount(r, len(list))
		s.mu.Lock()
		err := s.checkSnapshotLocked(r)
		s.mu.Unlock()
		if err != nil {
			s.note(env, "snapshot", r.Name, "", "", by, "refused", err.Error())
			return api.VolumeSnapshot{}, err
		}
	}
	if err := s.o.Storage.Snapshot(ctx, pool, obj, snap); err != nil {
		if errors.Is(err, ErrSnapshotExists) {
			e := engine.Conflict("volume %s has a snapshot named %q already", r.Name, snap)
			s.note(env, "snapshot", r.Name, "", "", by, "refused", e.Error())
			return api.VolumeSnapshot{}, e
		}
		s.note(env, "snapshot", r.Name, "", "", by, "failed", err.Error())
		return api.VolumeSnapshot{}, s.storageSnapErr(r, err)
	}
	list, err = s.o.Storage.Snapshots(ctx, pool, obj)
	if err != nil {
		return api.VolumeSnapshot{}, s.storageSnapErr(r, err)
	}
	s.setSnapCount(r, len(list))
	s.note(env, "snapshot", r.Name, "", "", by, "ok", snap)
	s.notifyLocked()
	for _, x := range list {
		if x.Name == snap {
			return api.VolumeSnapshot{Name: api.Name(snap), Volume: api.Name(r.Name), Environment: api.Name(env), Kind: api.VolumeShared, CreatedAt: x.CreatedAt.UTC()}, nil
		}
	}
	return api.VolumeSnapshot{Name: api.Name(snap), Volume: api.Name(r.Name), Environment: api.Name(env), Kind: api.VolumeShared, CreatedAt: s.o.Now().UTC()}, nil
}

func (s *Service) notifyLocked() { s.notify() }

func (s *Service) saveConfigSnapshot(env string, r *record, snap, by string) (api.VolumeSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(r.Snaps, func(x snapRec) bool { return x.Name == snap }) {
		err := engine.Conflict("volume %s has a snapshot named %q already", r.Name, snap)
		s.note(env, "snapshot", r.Name, "", "", by, "refused", err.Error())
		return api.VolumeSnapshot{}, err
	}
	if len(r.Snaps) >= api.MaxVolumeSnapshots {
		err := engine.Conflict("volume %s has %d snapshots, the most there are: delete one first", r.Name, len(r.Snaps))
		s.note(env, "snapshot", r.Name, "", "", by, "refused", err.Error())
		return api.VolumeSnapshot{}, err
	}
	x := snapRec{Name: snap, At: s.o.Now().UTC(), By: by, Files: s.filesLocked(env, r)}
	held := x.size()
	for i := range r.Snaps {
		held += r.Snaps[i].size()
	}
	if held > api.MaxConfigSnapshotBytes {
		err := engine.Conflict("the snapshots of volume %s would hold %d bytes, more than the %d there may be: delete one first", r.Name, held, api.MaxConfigSnapshotBytes)
		s.note(env, "snapshot", r.Name, "", "", by, "refused", err.Error())
		return api.VolumeSnapshot{}, err
	}
	r.Snaps = append(r.Snaps, x)
	if err := s.saveLocked(); err != nil {
		r.Snaps = r.Snaps[:len(r.Snaps)-1]
		return api.VolumeSnapshot{}, err
	}
	s.note(env, "snapshot", r.Name, "", "", by, "ok", fmt.Sprintf("%s, %d file(s)", snap, len(x.Files)))
	return snapView(env, r, &x), nil
}

// DeleteSnapshot removes a snapshot.
func (s *Service) DeleteSnapshot(ctx context.Context, env, name, snap, by string) error {
	s.op.Lock()
	defer s.op.Unlock()
	r, _, err := s.snapTarget(ctx, env, name, false)
	if err != nil {
		return err
	}
	if r.Kind == string(api.VolumeConfig) {
		s.mu.Lock()
		i := slices.IndexFunc(r.Snaps, func(x snapRec) bool { return x.Name == snap })
		if i < 0 {
			s.mu.Unlock()
			return noSuchSnapshot(r.Name, snap)
		}
		old := r.Snaps
		r.Snaps = slices.Delete(slices.Clone(r.Snaps), i, i+1)
		if err := s.saveLocked(); err != nil {
			r.Snaps = old
			s.mu.Unlock()
			return err
		}
		s.mu.Unlock()
		s.note(env, "snapshot_delete", r.Name, "", "", by, "ok", snap)
		return nil
	}
	s.mu.Lock()
	pool, obj, ready := r.Pool, r.Incus, r.Ready
	s.mu.Unlock()
	if !ready || pool == "" {
		return noSuchSnapshot(r.Name, snap)
	}
	if err := s.o.Storage.DeleteSnapshot(ctx, pool, obj, snap); err != nil {
		if errors.Is(err, ErrNoSnapshot) {
			return noSuchSnapshot(r.Name, snap)
		}
		s.note(env, "snapshot_delete", r.Name, "", "", by, "failed", err.Error())
		return s.storageSnapErr(r, err)
	}
	if list, err := s.o.Storage.Snapshots(ctx, pool, obj); err == nil {
		s.setSnapCount(r, len(list))
	}
	s.note(env, "snapshot_delete", r.Name, "", "", by, "ok", snap)
	s.notify()
	return nil
}

// runningMembers names the machines that run and have the volume mounted (a member that mounts by itself, or one that was mounted on
// request): Incus will not restore a volume under them.
func (s *Service) runningMembers(r *record, ms []MachineInfo) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, m := range ms {
		if !m.Running {
			continue
		}
		if ef, ok := r.effectiveFor(m.Name); ok && ef.mounted {
			out = append(out, m.Name)
		}
	}
	slices.Sort(out)
	return out
}

func runningRefusal(r *record, running []string) error {
	return conflict(api.CodeVolumeRunning, "volume %s can't be restored while %s running: a shared volume is restored only when no machine that has it is running, and the daemon stops none: stop %s (wei halt %s), restore, then start %s again",
		r.Name, machinesAre(running), strings.Join(running, ", "), strings.Join(running, " "), thatThose(running))
}

func machinesAre(m []string) string {
	if len(m) == 1 {
		return "its machine " + m[0] + " is"
	}
	return "its machines " + strings.Join(m, ", ") + " are"
}

func thatThose(m []string) string {
	if len(m) == 1 {
		return "it"
	}
	return "them"
}

// RestoreSnapshot puts a volume back to a snapshot. What was written after it is lost; the snapshot and the others stay.
func (s *Service) RestoreSnapshot(ctx context.Context, env, name, snap, by string) (api.Volume, error) {
	s.op.Lock()
	defer s.op.Unlock()
	r, ms, err := s.snapTarget(ctx, env, name, true)
	if err != nil {
		return api.Volume{}, err
	}
	if r.Kind == string(api.VolumeConfig) {
		s.mu.Lock()
		i := slices.IndexFunc(r.Snaps, func(x snapRec) bool { return x.Name == snap })
		if i < 0 {
			s.mu.Unlock()
			return api.Volume{}, noSuchSnapshot(r.Name, snap)
		}
		old, oldGen := r.Config, r.Generation
		r.Config = make(map[string][]byte, len(r.Snaps[i].Files))
		for k, v := range r.Snaps[i].Files {
			r.Config[k] = bytes.Clone(v)
		}
		r.Generation++
		if err := s.saveLocked(); err != nil {
			r.Config, r.Generation = old, oldGen
			s.mu.Unlock()
			return api.Volume{}, err
		}
		s.mu.Unlock()
		s.note(env, "restore", r.Name, "", "", by, "ok", fmt.Sprintf("%s, %d file(s)", snap, len(r.Snaps[i].Files)))
		s.applyEnv(ctx, env)
		return s.Get(ctx, env, name)
	}
	s.mu.Lock()
	pool, obj, ready := r.Pool, r.Incus, r.Ready
	s.mu.Unlock()
	if !ready || pool == "" {
		return api.Volume{}, noSuchSnapshot(r.Name, snap)
	}
	if running := s.runningMembers(r, ms); len(running) > 0 {
		err := runningRefusal(r, running)
		s.note(env, "restore", r.Name, "", "", by, "refused", fmt.Sprintf("%s: running: %s", snap, strings.Join(running, ", ")))
		return api.Volume{}, err
	}
	if err := s.o.Storage.Restore(ctx, pool, obj, snap); err != nil {
		switch {
		case errors.Is(err, ErrNoSnapshot):
			return api.Volume{}, noSuchSnapshot(r.Name, snap)
		case errors.Is(err, ErrRunning):
			// Something that this daemon does not list has the volume and runs: a machine that started after the check, or an instance
			// that is not ours.
			e := conflict(api.CodeVolumeRunning, "volume %s can't be restored: Incus says a running instance has it (a machine that started just now, or one that this daemon does not manage); stop it and try again", r.Name)
			s.note(env, "restore", r.Name, "", "", by, "refused", snap+": Incus: a running instance has the volume")
			return api.Volume{}, e
		}
		s.note(env, "restore", r.Name, "", "", by, "failed", err.Error())
		return api.Volume{}, s.storageSnapErr(r, err)
	}
	s.note(env, "restore", r.Name, "", "", by, "ok", snap)
	s.notify()
	return s.Get(ctx, env, name)
}
