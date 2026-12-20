package plugin_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
	"github.com/moriyoshi/wei/internal/plugin/probe"
)

const hand = "---\nname: hand-off\ndescription: Hand work over.\n---\n\n# Hand off\n"

// skillRig is a plugin whose package carries a skill. The daemon has the text from the package; the plugin that runs (probe.Serve) is never asked for it
// and has nothing that answers.
func skillRig(t *testing.T) (*rig, string) {
	t.Helper()
	tree := manifest.SkillTree{"hand-off": {"SKILL.md": []byte(hand), "NOTES.md": []byte("n\n")}}
	sk, err := manifest.BuildSkills([]string{"hand-off"}, tree)
	if err != nil {
		t.Fatal(err)
	}
	m := probe.Manifest()
	m.Name = "skillprobe"
	m.Command = []string{"/usr/lib/wei-plugin/skillprobe"}
	m.Skills = sk
	reg, err := plugin.NewRegistry(&plugin.Plugin{Manifest: m, Skills: tree, Image: func() ([]byte, string, error) { return []byte("img"), "abcdef0123456789", nil }, Serve: probe.Serve})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, eng: newStub(t, reg), vol: &stubVolumes{}, reg: reg, dir: t.TempDir()}
	r.open(nil)
	r.eng.setMachines(running("web"))
	return r, "skillprobe"
}

func (r *rig) given(name string) map[string]map[string][]byte {
	r.vol.mu.Lock()
	defer r.vol.mu.Unlock()
	return r.vol.skills["shop/"+name]
}

func (r *rig) setSkills(name string, on bool) {
	r.t.Helper()
	m, _ := r.svc.Manifest(name)
	req := api.PluginSetRequest{Enabled: on}
	if on {
		req.Accept = m.Hash
	}
	if _, err := r.svc.Set(context.Background(), "shop", name, req, "person"); err != nil {
		r.t.Fatal(err)
	}
}

// The skills go to the machines when the plugin goes on, as the package has them, and go when it is turned off. A plugin that is off gives nothing.
func TestAPluginsSkillsAreGivenWhileItIsOnAndRemovedWhenItIsOff(t *testing.T) {
	r, name := skillRig(t)
	if got := r.given(name); got != nil {
		t.Fatalf("given before the plugin is on: %v", got)
	}
	r.setSkills(name, true)
	r.wait("the skills are given", func() bool { return r.given(name) != nil })
	got := r.given(name)
	if string(got["hand-off"]["SKILL.md"]) != hand || string(got["hand-off"]["NOTES.md"]) != "n\n" || len(got) != 1 {
		t.Fatalf("given: %v", got)
	}
	// The passes that follow do not give them again.
	r.vol.mu.Lock()
	n := r.vol.skillSyncs
	r.vol.mu.Unlock()
	r.wait("a few passes", func() bool { r.svc.Reconcile(context.Background()); return true })
	r.vol.mu.Lock()
	after := r.vol.skillSyncs
	r.vol.mu.Unlock()
	if after != n {
		t.Fatalf("skills were given again by a pass without a change: %d -> %d", n, after)
	}
	r.setSkills(name, false)
	if got := r.given(name); got != nil {
		t.Fatalf("still given after the plugin is off: %v", got)
	}
}

// A failure to give them is tried again, and does not stop the plugin.
func TestAFailureToGiveSkillsIsTriedAgain(t *testing.T) {
	r, name := skillRig(t)
	r.vol.mu.Lock()
	r.vol.skillsFail = errors.New("the volumes service is busy")
	r.vol.mu.Unlock()
	r.setSkills(name, true)
	r.vol.mu.Lock()
	r.vol.skillsFail = nil
	r.vol.mu.Unlock()
	r.wait("the skills are given after the failure", func() bool { return r.given(name) != nil })
}

// What the person reads before accepting is what the daemon has of the package, by skill and file; an unknown skill or plugin is refused.
func TestSkillTextIsTheDaemonsCopy(t *testing.T) {
	r, name := skillRig(t)
	got, err := r.svc.SkillText(name, "hand-off", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Plugin != name || got.Name != "hand-off" || got.Description != "Hand work over." || len(got.Files) != 2 || got.Files[1].Path != "SKILL.md" || got.Files[1].Content != hand {
		t.Fatalf("%+v", got)
	}
	if _, err := r.svc.SkillText(name, "nothing", ""); err == nil || !strings.Contains(err.Error(), "skill") {
		t.Fatalf("an unknown skill: %v", err)
	}
	if _, err := r.svc.SkillText("nothing", "hand-off", ""); !errors.Is(err, plugin.ErrUnknown) {
		t.Fatalf("an unknown plugin: %v", err)
	}
}
