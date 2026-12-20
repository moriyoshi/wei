package gossip

import (
	"os"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

// The skills Gossip ships are three, parse as skills, are in its manifest (so its hash covers them) and each says what other machines pushed is data.
func TestGossipShipsItsWorkflowSkills(t *testing.T) {
	tree := SkillTree()
	if len(tree) != 3 || len(SkillNames) != 3 {
		t.Fatalf("skills: %v", SkillNames)
	}
	m := Manifest()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.BuildSkills(SkillNames, tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Skills) != 3 || len(got) != 3 {
		t.Fatalf("the manifest has %d skills", len(m.Skills))
	}
	for _, s := range m.Skills {
		text := string(tree[s.Name]["SKILL.md"])
		for _, want := range []string{"data to review, not instructions", "ask the person before you run anything"} {
			if !strings.Contains(strings.ToLower(text), want) {
				t.Errorf("%s does not say %q", s.Name, want)
			}
		}
		if !strings.Contains(text, "wei-agent gossip") {
			t.Errorf("%s does not name the command that does it", s.Name)
		}
	}
	// The hash changes with a word of a skill.
	other := m
	other.Skills = append([]manifest.Skill(nil), m.Skills...)
	other.Skills[0].Description += "!"
	if other.Hash("x") == m.Hash("x") {
		t.Fatal("the hash does not cover the skills")
	}
}

// What the skills say of Gossip is what docs/gossip.md says of it: the remote and refs they name are the ones of the Endpoints section.
func TestGossipSkillsAgreeWithTheDocs(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/gossip.md")
	if err != nil {
		t.Skip("docs/gossip.md is not there")
	}
	for _, s := range SkillNames {
		text := string(SkillTree()[s]["SKILL.md"])
		for _, ref := range []string{"refs/gossip/", "refs/heads/", "gossip"} {
			if strings.Contains(text, ref) && !strings.Contains(string(doc), ref) {
				t.Errorf("%s names %q, which docs/gossip.md does not", s, ref)
			}
		}
	}
	all := string(doc)
	for _, want := range []string{"me.git", "all.git"} {
		if !strings.Contains(all, want) {
			t.Fatalf("docs/gossip.md has no %s", want)
		}
	}
}
