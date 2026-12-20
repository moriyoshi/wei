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

// SourceCatalog is the source of a volume and a member that a service of the catalog made: the credentials volume of a machine.
const SourceCatalog = api.CatalogVolumeSource

var _ engine.ServiceCredentials = (*Service)(nil)

// EnsureCredentials implements engine.ServiceCredentials. The volume is a secret volume of the environment: it lasts as long as the
// environment (removed with its last machine, like every volume), the machine is a member and so is any machine that the Vagrantfile
// names as one. The values go to the secret store and nowhere else; the change log says that the keys were set, never a value.
func (s *Service) EnsureCredentials(ctx context.Context, req engine.CredentialsRequest) (bool, error) {
	if !api.ValidName(req.Volume) {
		return false, invalid("/volume", "%q is not a volume name", req.Volume)
	}
	if len(req.Files) == 0 {
		return false, invalid("/files", "a credentials volume with no files")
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
	} else if r.Kind != string(api.VolumeSecret) {
		kind := r.Kind
		s.mu.Unlock()
		return false, conflict(api.CodeVolumeNotFiles, "volume %s is a %s volume and the service of machine %s keeps its credentials in a secret volume of that name: rename or delete the volume", req.Volume, kind, req.Machine)
	}
	if e := s.d.Environments[req.Environment]; e != nil && !e.HadMachines {
		e.HadMachines = true
	}
	memberAdded := false
	if !slices.ContainsFunc(r.Members, func(m memberRec) bool { return strings.EqualFold(m.Machine, req.Machine) }) {
		r.Members = append(r.Members, memberOf(api.VolumeMemberSpec{Machine: req.Machine}, api.VolumeSecret, SourceCatalog))
		memberAdded = true
	}
	cur := s.secrets.get(req.Environment, r.Name)
	var reqs []api.VolumeFileRequest
	_, havePassword := cur["password"]
	if req.Replace || !havePassword {
		keys := make([]string, 0, len(req.Files))
		for k := range req.Files {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			v := string(req.Files[k])
			reqs = append(reqs, api.VolumeFileRequest{Key: k, Content: &v})
		}
	} else {
		// The volume has its credentials: keys that the entry has and the volume lacks are added (a newer recipe), the rest stays.
		for k, v := range req.Files {
			if _, ok := cur[k]; !ok {
				v := string(v)
				reqs = append(reqs, api.VolumeFileRequest{Key: k, Content: &v})
			}
		}
	}
	var set []string
	if len(reqs) > 0 {
		var err error
		if set, _, err = s.changeFilesLocked(req.Environment, r, reqs, "/files"); err != nil {
			s.mu.Unlock()
			return false, fmt.Errorf("the credentials of %s: %w", req.Volume, err)
		}
	}
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	if created {
		s.note(req.Environment, "create", r.Name, "", "", "daemon", "ok", "the credentials of the service of machine "+req.Machine)
	}
	if memberAdded {
		s.note(req.Environment, "member_add", r.Name, req.Machine, pathOr("", r.Name), "daemon", "ok", "the service's machine")
	}
	if len(set) > 0 {
		s.noteFiles(req.Environment, r.Name, "daemon", set, nil)
	}
	s.applyEnv(ctx, req.Environment)
	return len(set) > 0, nil
}

// CredentialsProjected implements engine.ServiceCredentials.
func (s *Service) CredentialsProjected(ctx context.Context, env, mach, volume string, keys []string) (bool, string, string) {
	p := pathOr("", volume)
	mv, err := s.MachineVolumes(ctx, env, mach)
	if err != nil {
		return false, err.Error(), p
	}
	for _, v := range mv.Volumes {
		if string(v.Volume) != volume {
			continue
		}
		if v.Path != "" {
			p = v.Path
		}
		if v.State != api.AttachAttached {
			why := v.Reason
			if why == "" {
				why = "its state is " + v.State
			}
			return false, why, p
		}
		// The files that the agent holds are the volume's present ones (the daemon has just set them).
		s.mu.Lock()
		cur := int64(0)
		if r := s.volLocked(env, volume); r != nil {
			cur = r.Generation
		}
		s.mu.Unlock()
		if v.Generation != cur {
			return false, fmt.Sprintf("the machine holds version %d of the files and the volume is at %d", v.Generation, cur), p
		}
		return true, "", p
	}
	return false, "the machine is not a member of the volume yet", p
}

// CredentialValues implements engine.ServiceCredentials: the password of the volume (the other files are a user's name, a port: text
// that is not a secret and that cleaning would make unreadable).
func (s *Service) CredentialValues(env, volume string) []string {
	if v, ok := s.secrets.get(env, volume)["password"]; ok && len(v) > 0 {
		return []string{string(v)}
	}
	return nil
}
