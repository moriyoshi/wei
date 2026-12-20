package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// The volume templates of a manifest (.agents/docs/design/gossip.md, "A shared mount"): volumes of the environment that the daemon makes for the
// plugin and gives members by a rule. The plugin never says who has them: a machine is a member when its spec asks for the plugin's shared mount
// (`gossip.transport: mount`) and the volume service can give it a shared volume; the plugin's container has the volumes as disks, with the access
// the manifest says. Nothing here is made while no machine asks: a plugin whose machines all use HTTPS has no volume of the kind.

// SelectedMachines says which machines of a spec a selector picks, sorted. A machine that the selector's own rule refuses is not in it (the spec's
// validation refuses it where the spec is read, naming the field; this keeps the daemon from acting on a spec that was accepted before).
func SelectedMachines(selector string, spec *api.EnvironmentSpec) []string {
	var out []string
	if spec == nil || selector != SelectMountTransport {
		return nil
	}
	for i := range spec.Machines {
		m := &spec.Machines[i]
		if m.Gossip == nil || m.Gossip.Transport != api.GossipMount || len(api.GossipMountMachineErrors(m, "")) > 0 {
			continue
		}
		out = append(out, string(m.Name))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// syncMounts keeps, for the environment, the machines whose spec asks for the shared mount. A change is looked at by the next pass of the loop.
func (s *Service) syncMounts(env string, spec *api.EnvironmentSpec) {
	sel := SelectedMachines(SelectMountTransport, spec)
	s.mu.Lock()
	same := slices.Equal(s.mounts[env], sel)
	if len(sel) == 0 {
		delete(s.mounts, env)
	} else {
		s.mounts[env] = sel
	}
	s.mu.Unlock()
	if !same {
		s.notify()
	}
}

// mountMachines is the machines of the environment that ask for the shared mount.
func (s *Service) mountMachines(env string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.mounts[env])
}

// hasTemplates says whether the plugin has volume templates at all.
func hasTemplates(m Manifest) bool { return len(m.VolumeTemplates) > 0 }

// shareDeviceName is the disk device of a template volume in the plugin's container: stable for the volume, so that a machine coming or going does
// not remount the others' disks.
func shareDeviceName(volume string) string {
	sum := sha256.Sum256([]byte(volume))
	return "data-" + hex.EncodeToString(sum[:4])
}

// shareDisks adds the disks of the plugin's templates to the data disks: the volumes are made, their members set, and the container is to have each
// one that has a machine to serve. An environment with no machine that asks has no such volume made; one that had them and has none now keeps the
// volumes (their members are taken away and the container does not have them).
func (s *Service) shareDisks(ctx context.Context, r *rt, disks []engine.PluginDisk) ([]engine.PluginDisk, error) {
	if !hasTemplates(r.m) {
		return disks, nil
	}
	mach := s.mountMachines(r.env)
	reasons := map[string]string{}
	for _, t := range r.m.VolumeTemplates {
		if !s.granted(r, permVolume(t.Name)) {
			return nil, &permissionError{permVolume(t.Name)}
		}
		var wanted []string // the volumes this template has now
		switch t.Per {
		case api.PluginTemplateEnvironment:
			if len(mach) == 0 {
				break
			}
			name := r.m.VolumeFor(t, "")
			pool, src, un, err := s.shareOne(ctx, r, t, name, mach)
			if err != nil {
				return nil, err
			}
			for m, why := range un {
				reasons[m] = why
			}
			wanted = append(wanted, name)
			disks = append(disks, engine.PluginDisk{Device: shareDeviceName(name), Pool: pool, Source: src, Path: t.PluginPath, ReadOnly: t.PluginAccess == string(api.VolumeRO)})
		case api.PluginTemplateMachine:
			for _, m := range mach {
				name := r.m.VolumeFor(t, m)
				if !api.ValidName(name) {
					reasons[m] = fmt.Sprintf("the machine's name is too long for the name of its %s volume (%s)", t.Name, name)
					continue
				}
				pool, src, un, err := s.shareOne(ctx, r, t, name, []string{m})
				if err != nil {
					return nil, err
				}
				if why := un[m]; why != "" {
					// The machine can't have the volume, so the plugin is not given one for it either: nothing would write in it.
					reasons[m] = why
					continue
				}
				wanted = append(wanted, name)
				disks = append(disks, engine.PluginDisk{Device: shareDeviceName(name), Pool: pool, Source: src, Path: t.PluginPath + "/" + m, ReadOnly: t.PluginAccess == string(api.VolumeRO)})
			}
		}
		// A volume of this template that nobody asks for now: its members go, so that the machine that left does not keep a disk of it.
		prefix := volumeObject(r.m.Name, t.Name)
		for _, v := range s.o.Volumes.ListPluginVolumes(r.env, r.m.Name) {
			if slices.Contains(wanted, v) || !(v == prefix || t.Per == api.PluginTemplateMachine && strings.HasPrefix(v, prefix+"-")) {
				continue
			}
			if _, err := s.o.Volumes.SetPluginMembers(ctx, r.env, v, r.m.Name, nil); err != nil {
				return nil, err
			}
		}
	}
	s.mu.Lock()
	r.shareReasons = reasons
	r.sharesKey = s.sharesKeyLocked(r, mach)
	s.mu.Unlock()
	return disks, nil
}

// shareOne makes one volume of a template and makes the machines its members.
func (s *Service) shareOne(ctx context.Context, r *rt, t VolumeTemplate, name string, machines []string) (pool, src string, unsupported map[string]string, err error) {
	pool, src, err = s.o.Volumes.EnsurePluginShare(ctx, r.env, name, r.m.Name, t.QuotaBytes, t.Mode)
	if err != nil {
		return "", "", nil, err
	}
	var ms []api.VolumeMemberSpec
	for _, m := range machines {
		ms = append(ms, api.VolumeMemberSpec{Machine: m, Path: t.MachinePath, Access: api.VolumeAccess(t.MachineAccess), Mount: api.MountAuto})
	}
	unsupported, err = s.o.Volumes.SetPluginMembers(ctx, r.env, name, r.m.Name, ms)
	return pool, src, unsupported, err
}

// sharesKeyLocked says what the templates were applied for: the machines that ask, and whether the person accepted the permissions. s.mu is held.
func (s *Service) sharesKeyLocked(r *rt, mach []string) string {
	var granted []string
	for _, t := range r.m.VolumeTemplates {
		if s.grantedLocked(r.env, r.m.Name, permVolume(t.Name)) {
			granted = append(granted, t.Name)
		}
	}
	return strings.Join(mach, ",") + "|" + strings.Join(granted, ",")
}

// syncShares brings a running plugin's container to the machines that ask for the shared mount now: when the selection changed since the last time,
// the volumes and members are made again and the container's disks are updated in place (a disk of a running container is attached and removed
// live; its program and its agent are not restarted, and the program finds the folders when it looks). A failure is tried again at the next pass.
func (s *Service) syncShares(ctx context.Context, r *rt) {
	if !hasTemplates(r.m) {
		return
	}
	s.mu.Lock()
	same := r.sharesKey == s.sharesKeyLocked(r, slices.Clone(s.mounts[r.env]))
	s.mu.Unlock()
	if same {
		return
	}
	disks, err := s.disksOf(ctx, r)
	if err == nil {
		mk := s.makeOf(r, disks, true)
		if len(disks) == 0 {
			mk.Disks = []engine.PluginDisk{}
		}
		_, err = s.o.Engine.PluginEnsure(ctx, mk)
	}
	if err != nil {
		// Not a failure of the plugin: the machines that ask for the mount wait for it.
		s.log.Warn("plugins: the shared mount could not be brought to the machines that ask for it; it is tried again", "environment", r.env, "plugin", r.m.Name, "error", err)
		s.mu.Lock()
		r.sharesKey = ""
		s.mu.Unlock()
		return
	}
	s.notify()
	s.note(r.env, "mount", r.m.Name, "daemon", api.OutcomeOK, fmt.Sprintf("the shared mount is for %d machine(s)", len(s.mountMachines(r.env))))
}

// dropShares takes the machines away from the volumes of the plugin's templates when the plugin is turned off, and removes the volumes with the
// rest of the plugin's data when deleteData says so.
func (s *Service) dropShares(ctx context.Context, env string, p *Plugin, deleteData bool) error {
	m := p.Manifest.Normalize()
	if !hasTemplates(m) {
		return nil
	}
	for _, v := range s.o.Volumes.ListPluginVolumes(env, m.Name) {
		if !slices.ContainsFunc(m.VolumeTemplates, func(t VolumeTemplate) bool {
			prefix := volumeObject(m.Name, t.Name)
			return v == prefix || t.Per == api.PluginTemplateMachine && strings.HasPrefix(v, prefix+"-")
		}) {
			continue
		}
		if deleteData {
			if err := s.o.Volumes.RemovePluginVolume(ctx, env, v, m.Name); err != nil {
				return fmt.Errorf("the plugin's volume %s could not be removed: %w", v, err)
			}
			continue
		}
		if _, err := s.o.Volumes.SetPluginMembers(ctx, env, v, m.Name, nil); err != nil {
			return fmt.Errorf("the machines could not be taken from the plugin's volume %s: %w", v, err)
		}
	}
	return nil
}
