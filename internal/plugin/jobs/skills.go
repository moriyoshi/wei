package jobs

import (
	"embed"
	"sync"

	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

// The skill the plugin gives the coding agents of the environment's machines (docs/plugins.md, "Skills for coding agents"): run heavy work through the
// queue. It is text of the daemon's own source, covered by the manifest's hash like a package's, and the daemon puts it in the machines
// (.agents/docs/design/plugin-skills.md). It says that the queue is cooperative.
//
//go:embed skills
var skillFS embed.FS

// SkillNames are the folders of skills/ that are the plugin's skills.
var SkillNames = []string{"run-heavy-work"}

var loadSkills = sync.OnceValues(func() (manifest.SkillTree, []plugin.Skill) {
	tree, skills, err := manifest.SkillsFromFS(skillFS, "skills", SkillNames)
	if err != nil {
		// The text is the daemon's own and a test reads it: a fault here is a build that must not ship.
		panic("jobs: its skills are not valid: " + err.Error())
	}
	return tree, skills
})

// SkillTree is the text of the plugin's skills: skill, file, bytes. A copy: the caller may keep it.
func SkillTree() manifest.SkillTree {
	t, _ := loadSkills()
	return t.Clone()
}

func skillList() []plugin.Skill {
	_, s := loadSkills()
	return s
}
