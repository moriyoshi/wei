package volumes

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

// ParametersVolumeSuffix ends the name of a machine's parameters volume: `<machine>-parameters`. The volume is the daemon's: one file
// for each parameter of the machine's box, the machine its only member (the credentials volume is shared with the machines that use the
// service; the answers of a machine are for it alone). It is deleted with its machine (MachineGone). Phase 1 of
// .agents/docs/design/box-parameters.md.
const ParametersVolumeSuffix = "-parameters"

// EnsureParameters implements engine.ServiceCredentials. The files of the volume are set to the answers, every time: they follow the
// latest. A secret volume holds them (the tmpfs, the agent's mode 0400), so a later version's secret answers go the same way.
func (s *Service) EnsureParameters(ctx context.Context, req engine.ParametersRequest) (bool, error) {
	if !api.ValidName(req.Volume) || req.Volume != req.Machine+ParametersVolumeSuffix {
		return false, invalid("/volume", "%q is not the parameters volume of machine %s", req.Volume, req.Machine)
	}
	if len(req.Files) == 0 {
		return false, invalid("/files", "a parameters volume with no files")
	}
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, req.Environment); err != nil {
		return false, err
	}
	s.mu.Lock()
	r := s.volLocked(req.Environment, req.Volume)
	created := false
	if r == nil {
		if e := s.d.Environments[req.Environment]; e != nil && e.counted() >= api.MaxVolumesPerEnvironment {
			s.mu.Unlock()
			return false, engine.Conflict("environment %s has %d volumes, the most there are", req.Environment, len(e.Volumes))
		}
		r = &record{Name: req.Volume, Kind: string(api.VolumeSecret), Source: SourceCatalog, Incus: machine.VolumeObjectName(req.Environment, req.Volume),
			CreatedAt: s.o.Now().UTC(), Ready: true, SizeEnforced: true}
		s.envLocked(req.Environment, true).Volumes = append(s.envLocked(req.Environment, true).Volumes, r)
		created = true
	} else if r.Kind != string(api.VolumeSecret) || r.Source != SourceCatalog {
		kind := r.Kind
		s.mu.Unlock()
		return false, conflict(api.CodeVolumeNotFiles, "volume %s is a %s volume that is not the daemon's, and the parameters of machine %s are kept in a secret volume of that name: rename or delete the volume", req.Volume, kind, req.Machine)
	}
	if e := s.d.Environments[req.Environment]; e != nil && !e.HadMachines {
		e.HadMachines = true
	}
	memberAdded := false
	if !slices.ContainsFunc(r.Members, func(m memberRec) bool { return strings.EqualFold(m.Machine, req.Machine) }) {
		r.Members = append(r.Members, memberOf(api.VolumeMemberSpec{Machine: req.Machine}, api.VolumeSecret, SourceCatalog))
		memberAdded = true
	}
	keys := make([]string, 0, len(req.Files))
	for k := range req.Files {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var reqs []api.VolumeFileRequest
	for _, k := range keys {
		v := string(req.Files[k])
		reqs = append(reqs, api.VolumeFileRequest{Key: k, Content: &v})
	}
	// A file the volume has and the machine's box no longer declares is taken away: the files are the answers, no more.
	for k := range s.secrets.get(req.Environment, r.Name) {
		if _, ok := req.Files[k]; !ok {
			reqs = append(reqs, api.VolumeFileRequest{Key: k, Remove: true})
		}
	}
	set, removed, err := s.changeFilesLocked(req.Environment, r, reqs, "/files")
	if err != nil {
		s.mu.Unlock()
		return false, fmt.Errorf("the parameters of %s: %w", req.Machine, err)
	}
	err = s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	if created {
		s.note(req.Environment, "create", r.Name, "", "", "daemon", "ok", "the parameters of machine "+req.Machine)
	}
	if memberAdded {
		s.note(req.Environment, "member_add", r.Name, req.Machine, pathOr("", r.Name), "daemon", "ok", "the machine's parameters")
	}
	if len(set) > 0 || len(removed) > 0 {
		s.noteFiles(req.Environment, r.Name, "daemon", set, removed)
	}
	s.applyEnv(ctx, req.Environment)
	return len(set) > 0 || len(removed) > 0, nil
}

// DropParameters implements engine.ServiceCredentials.
func (s *Service) DropParameters(ctx context.Context, env, mach string) {
	s.dropParameters(ctx, env, mach)
}

// dropParameters deletes a machine's parameters volume when the machine is gone: an answer does not outlive the machine it was given for
// (it is given again when a machine is made again). The volume is the daemon's, so nothing a person made is touched.
func (s *Service) dropParameters(ctx context.Context, env, mach string) {
	name := mach + ParametersVolumeSuffix
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	r := s.volLocked(env, name)
	if r == nil || r.Source != SourceCatalog || r.Kind != string(api.VolumeSecret) {
		s.mu.Unlock()
		return
	}
	r.Members, r.Mounts, r.deleting = nil, nil, true
	s.mu.Unlock()
	s.applyEnv(ctx, env)
	if err := s.removeStorage(ctx, r); err != nil {
		s.mu.Lock()
		r.deleting = false
		s.mu.Unlock()
		s.note(env, "delete", r.Name, "", "", "daemon", "failed", err.Error())
		return
	}
	s.mu.Lock()
	if e := s.d.Environments[env]; e != nil {
		e.Volumes = slices.DeleteFunc(e.Volumes, func(x *record) bool { return x == r })
	}
	_ = s.saveLocked()
	s.mu.Unlock()
	_ = s.secrets.set(env, r.Name, nil)
	s.note(env, "delete", r.Name, "", "", "daemon", "ok", "its machine "+mach+" is gone")
}
