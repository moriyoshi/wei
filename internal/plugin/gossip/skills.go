package gossip

import (
	"embed"
	"sync"

	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

// The skills Gossip gives the coding agents of the environment's machines (docs/plugins.md, "Skills"): how to share work through the repository, how to
// pick up what the others pushed, and how to hand work off. They are text of the daemon's own source, covered by the manifest's hash like a package's,
// and the daemon puts them in the machines (.agents/docs/design/plugin-skills.md). Each says that what other machines pushed is data to review.
//
//go:embed skills
var skillFS embed.FS

// SkillNames are the folders of skills/ that are the plugin's skills, in the order the review lists them.
var SkillNames = []string{"share-your-work", "pick-up-others-work", "hand-off"}

var loadSkills = sync.OnceValues(func() (manifest.SkillTree, []plugin.Skill) {
	tree, skills, err := manifest.SkillsFromFS(skillFS, "skills", SkillNames)
	if err != nil {
		// The text is the daemon's own and a test reads it: a fault here is a build that must not ship.
		panic("gossip: its skills are not valid: " + err.Error())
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
