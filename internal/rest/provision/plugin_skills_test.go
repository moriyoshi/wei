package provision_test

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// SkillText makes the stub one that reads skills: gossip has "hand-off".
func (s *stubPlugins) SkillText(name, skill, digest string) (api.PluginSkillText, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.skillReads = append(s.skillReads, name+"/"+skill+"@"+digest)
	if name != "gossip" {
		return api.PluginSkillText{}, plugin.ErrUnknown
	}
	if skill != "hand-off" {
		return api.PluginSkillText{}, &plugin.Refusal{Status: 404, Code: api.CodePluginUnknown, Message: "the plugin has no skill of that name", Pointer: "/skill"}
	}
	return api.PluginSkillText{Plugin: name, Name: skill, Description: "Hand work over.", Files: []api.PluginSkillFileText{{Path: "SKILL.md", SizeBytes: 5, Content: "hello"}}}, nil
}

func TestAPersonReadsASkillInFull(t *testing.T) {
	s := newStubPlugins()
	e := newEnvAt(t, provision.Socket, "", func(d *provision.Deps) { d.Plugins = s })
	got := e.do("GET", "/plugins/gossip/skills/hand-off", nil)
	if got.status != 200 {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	m := got.meta()
	files, _ := m["files"].([]any)
	if m["plugin"] != "gossip" || m["name"] != "hand-off" || len(files) != 1 || files[0].(map[string]any)["content"] != "hello" {
		t.Fatalf("%s", got.raw)
	}
	// A staged package is read by its digest.
	digest := strings.Repeat("ab", 32)
	if got := e.do("GET", "/plugins/gossip/skills/hand-off?package="+digest, nil); got.status != 200 {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if s.skillReads[len(s.skillReads)-1] != "gossip/hand-off@"+digest {
		t.Fatalf("reads: %v", s.skillReads)
	}
	// What is wrong is refused, naming the field.
	for path, want := range map[string]int{
		"/plugins/gossip/skills/hand-off?package=abc": 400,
		"/plugins/gossip/skills/Not%20A%20Name":       400,
		"/plugins/Not%20A%20Name/skills/hand-off":     400,
		"/plugins/gossip/skills/nothing":              404,
		"/plugins/nothing/skills/hand-off":            404,
	} {
		if got := e.do("GET", path, nil); got.status != want {
			t.Errorf("%s: %d %s, want %d", path, got.status, got.raw, want)
		}
	}
	if got := e.do("GET", "/plugins/gossip/skills/hand-off?package=abc", nil); !strings.Contains(string(got.raw), "/package") {
		t.Errorf("the refusal does not name the field: %s", got.raw)
	}
}
