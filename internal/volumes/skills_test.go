package volumes_test

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func skillsOf(m map[string]map[string]string) map[string]map[string][]byte {
	out := map[string]map[string][]byte{}
	for sk, files := range m {
		out[sk] = map[string][]byte{}
		for f, t := range files {
			out[sk][f] = []byte(t)
		}
	}
	return out
}

const skillA = "---\nname: share\ndescription: share things\n---\n\nshare\n"

// The daemon gives every machine of the environment a read-only copy of each skill at /usr/share/wei/skills/<plugin>/<skill>, and a machine that is
// added later has it too (a pattern member), one that is stopped gets it when it starts, and the volumes are the plugin's and not the person's.
func TestAPluginsSkillsReachEveryMachineAndNewOnesToo(t *testing.T) {
	r := newRig(t, "web", "db")
	ctx := context.Background()
	err := r.s.SyncPluginSkills(ctx, "shop", "gossip", skillsOf(map[string]map[string]string{
		"share": {"SKILL.md": skillA, "NOTES.md": "n\n"},
		"other": {"SKILL.md": "---\nname: other\ndescription: o\n---\n"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"web", "db"} {
		r.wantFile(m, "/usr/share/wei/skills/gossip/share/SKILL.md", skillA)
		r.wantFile(m, "/usr/share/wei/skills/gossip/share/NOTES.md", "n\n")
		r.wantFile(m, "/usr/share/wei/skills/gossip/other/SKILL.md", "---\nname: other\ndescription: o\n---\n")
	}
	v, err := r.s.Get(ctx, "shop", "wei-skills-gossip-share")
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind != api.VolumeConfig || v.Source != "plugin:gossip" || len(v.Members) != 1 || v.Members[0].Machine != "*" || v.Members[0].Access != api.VolumeRO ||
		v.Members[0].Path != "/usr/share/wei/skills/gossip/share" {
		t.Fatalf("the volume: %+v", v)
	}
	// Again with the same text: nothing is written, the generation stays.
	if err := r.s.SyncPluginSkills(ctx, "shop", "gossip", skillsOf(map[string]map[string]string{
		"share": {"SKILL.md": skillA, "NOTES.md": "n\n"},
		"other": {"SKILL.md": "---\nname: other\ndescription: o\n---\n"},
	})); err != nil {
		t.Fatal(err)
	}
	if v2, _ := r.s.Get(ctx, "shop", "wei-skills-gossip-share"); v2.Generation != v.Generation {
		t.Fatalf("the generation went from %d to %d with the same text", v.Generation, v2.Generation)
	}
	// A machine added later (an environment's new machine) has them without anyone saying so.
	r.h.mu.Lock()
	r.h.ms["late"] = &fakeMachine{dir: t.TempDir()}
	r.h.mu.Unlock()
	r.h.start("late")
	r.s.Reconcile(ctx)
	r.wantFile("late", "/usr/share/wei/skills/gossip/share/SKILL.md", skillA)
	// The skills volumes are not counted against the environment's limit of volumes.
	if vs, _ := r.s.List(ctx, "shop"); len(vs) != 2 {
		t.Fatalf("volumes: %d", len(vs))
	}
}

// A new text is written again (the plugin was upgraded): the generation goes up, the agents project the new version, a file the skill no longer has is
// removed, and a skill the plugin no longer has loses its volume and its files.
func TestAnUpgradedPluginsSkillsAreWrittenAgain(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	if err := r.s.SyncPluginSkills(ctx, "shop", "gossip", skillsOf(map[string]map[string]string{
		"share": {"SKILL.md": skillA, "OLD.md": "old"}, "gone": {"SKILL.md": "---\nname: gone\ndescription: g\n---\n"}})); err != nil {
		t.Fatal(err)
	}
	r.wantFile("web", "/usr/share/wei/skills/gossip/share/OLD.md", "old")
	v1, _ := r.s.Get(ctx, "shop", "wei-skills-gossip-share")
	two := strings.Replace(skillA, "share\n", "share two\n", 1)
	if err := r.s.SyncPluginSkills(ctx, "shop", "gossip", skillsOf(map[string]map[string]string{"share": {"SKILL.md": two}})); err != nil {
		t.Fatal(err)
	}
	r.wantFile("web", "/usr/share/wei/skills/gossip/share/SKILL.md", two)
	r.wantGone("web", "/usr/share/wei/skills/gossip/share/OLD.md")
	r.wantGone("web", "/usr/share/wei/skills/gossip/gone/SKILL.md")
	if v2, _ := r.s.Get(ctx, "shop", "wei-skills-gossip-share"); v2.Generation <= v1.Generation {
		t.Fatalf("generation %d -> %d", v1.Generation, v2.Generation)
	}
	if _, err := r.s.Get(ctx, "shop", "wei-skills-gossip-gone"); err == nil {
		t.Fatal("the volume of a skill the plugin no longer has is still there")
	}
}

// Turning the plugin off takes the skills from the machines (also from one that is stopped, at its next start) and the volumes go.
func TestTurningAPluginOffRemovesItsSkills(t *testing.T) {
	r := newRig(t, "web", "db")
	ctx := context.Background()
	if err := r.s.SyncPluginSkills(ctx, "shop", "gossip", skillsOf(map[string]map[string]string{"share": {"SKILL.md": skillA}})); err != nil {
		t.Fatal(err)
	}
	r.wantFile("web", "/usr/share/wei/skills/gossip/share/SKILL.md", skillA)
	r.wantFile("db", "/usr/share/wei/skills/gossip/share/SKILL.md", skillA)
	if err := r.s.RemovePluginSkills(ctx, "shop", "gossip"); err != nil {
		t.Fatal(err)
	}
	r.wantGone("web", "/usr/share/wei/skills/gossip/share/SKILL.md")
	r.wantGone("db", "/usr/share/wei/skills/gossip/share/SKILL.md")
	if vs, _ := r.s.List(ctx, "shop"); len(vs) != 0 {
		t.Fatalf("volumes left: %+v", vs)
	}
	if got := r.s.PluginSkillVolumes("shop", "gossip"); len(got) != 0 {
		t.Fatalf("skill volumes left: %v", got)
	}
}

// A person can't change or delete a skills volume while the plugin is on, can't make a volume with the name, and the volume's snapshots are the plugin's too.
func TestAPersonCannotChangeAPluginsSkills(t *testing.T) {
	r := newRigWith(t, nil, "web")
	ctx := context.Background()
	if err := r.s.SyncPluginSkills(ctx, "shop", "gossip", skillsOf(map[string]map[string]string{"share": {"SKILL.md": skillA}})); err != nil {
		t.Fatal(err)
	}
	const vol = "wei-skills-gossip-share"
	if _, err := r.s.Patch(ctx, "shop", vol, api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "SKILL.md", Content: s("evil")}}}, "person"); err == nil || !strings.Contains(err.Error(), "skill") {
		t.Fatalf("a person's change of the files: %v", err)
	}
	if _, err := r.s.AddMember(ctx, "shop", vol, api.VolumeMemberSpec{Machine: "web", Path: "/srv/x"}, "person"); err == nil {
		t.Fatal("a person added a member to a skills volume")
	}
	if _, err := r.s.SaveSnapshot(ctx, "shop", vol, "s1", "person"); err == nil {
		t.Fatal("a person took a snapshot of a skills volume")
	}
	if _, err := r.s.Create(ctx, "shop", api.VolumeRequest{Name: "wei-skills-gossip-mine", Kind: api.VolumeConfig}, "person"); err == nil {
		t.Fatal("a person made a volume in the space of the skills' volumes")
	}
	r.wantFile("web", "/usr/share/wei/skills/gossip/share/SKILL.md", skillA)
}

// A person's own config volume may not go under /usr: only the skills' volumes may (their path is the daemon's, not a member's).
func TestAPersonsVolumeStillCannotBeUnderUsr(t *testing.T) {
	r := newRig(t, "web")
	_, err := r.s.Create(context.Background(), "shop", api.VolumeRequest{Name: "mine", Kind: api.VolumeConfig,
		Members: []api.VolumeMemberSpec{{Machine: "web", Path: "/usr/share/wei/skills/gossip/share"}}}, "person")
	if err == nil || !strings.Contains(err.Error(), "system directory") {
		t.Fatalf("a person's volume under /usr: %v", err)
	}
}
