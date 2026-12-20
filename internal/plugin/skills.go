package plugin

import (
	"context"
	"net/http"
	"slices"

	"github.com/moriyoshi/wei/api"
)

// Skills (.agents/docs/design/plugin-skills.md): the instructions a plugin's package carries for the coding agents of the machines. The daemon reads
// them from the package (or, for its own plugin, from itself), checks them (manifest.BuildSkills) and gives them to the machines in a read-only volume
// for each skill, while the plugin is on. The running plugin has no part in it: it is never asked, and has no way to write there.

// syncSkills gives the environment's machines the skills of the plugin of r, when they are not what was last given. A failure is noted once in the
// log and tried again at the next pass; it never fails the plugin.
func (s *Service) syncSkills(ctx context.Context, r *rt) {
	if r == nil || s.o.Volumes == nil {
		return
	}
	key := "none"
	if len(r.m.Skills) > 0 {
		key = r.m.SkillsKey()
	}
	s.mu.Lock()
	same := r.skillsKey == key && r.skillsErr == ""
	s.mu.Unlock()
	if same {
		return
	}
	var err error
	if len(r.m.Skills) == 0 {
		err = s.o.Volumes.RemovePluginSkills(ctx, r.env, r.m.Name)
	} else {
		err = s.o.Volumes.SyncPluginSkills(ctx, r.env, r.m.Name, r.p.Skills)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if r.skillsErr != err.Error() && ctx.Err() == nil {
			s.log.Warn("plugins: the plugin's skills could not be given to the machines; it is tried again", "environment", r.env, "plugin", r.m.Name, "error", err)
		}
		r.skillsErr = err.Error()
		return
	}
	r.skillsKey, r.skillsErr = key, ""
}

// SkillText is one skill of a plugin with the text of its files, for the person who reads it before accepting the plugin (GET /plugins/{plugin}/skills/{skill}).
// digest, when it is not empty, names the stored package to read it from (an update staged beside the one that runs); otherwise it is the plugin the daemon
// offers under that name.
func (s *Service) SkillText(plugin, skill, digest string) (api.PluginSkillText, error) {
	var p *Plugin
	if digest != "" {
		p = s.o.Registry.ByPackage(digest)
		if p != nil && p.Manifest.Name != plugin {
			p = nil
		}
	} else {
		p = s.o.Registry.Get(plugin)
	}
	if p == nil {
		return api.PluginSkillText{}, ErrUnknown
	}
	i := slices.IndexFunc(p.Manifest.Skills, func(k Skill) bool { return k.Name == skill })
	if i < 0 {
		return api.PluginSkillText{}, &Refusal{Status: http.StatusNotFound, Code: api.CodePluginUnknown, Message: "the plugin " + plugin + " has no skill of that name", Pointer: "/skill"}
	}
	sk := p.Manifest.Skills[i]
	out := api.PluginSkillText{Plugin: plugin, Name: sk.Name, Description: sk.Description, Files: make([]api.PluginSkillFileText, 0, len(sk.Files))}
	for _, f := range sk.Files {
		out.Files = append(out.Files, api.PluginSkillFileText{Path: f.Path, SizeBytes: f.Size, Content: string(p.Skills[sk.Name][f.Path])})
	}
	return out, nil
}
