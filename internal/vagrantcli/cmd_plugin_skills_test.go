package vagrantcli

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func someSkills() []api.PluginSkill {
	return []api.PluginSkill{
		{Name: "hand-off", Description: "Hand work\x1b[31m over\u202e.", Files: []api.PluginSkillFile{{Path: "SKILL.md", SizeBytes: 1500}, {Path: "NOTES.md", SizeBytes: 600}}},
		{Name: "share", Description: "Share.", Files: []api.PluginSkillFile{{Path: "SKILL.md", SizeBytes: 100}}},
	}
}

// The review says what a plugin's skills are, in the words of the spec, one line each with name, description and size, and how to read one in full; a
// third party's text is inert.
func TestTheReviewListsTheSkills(t *testing.T) {
	t.Parallel()
	rv := hostileReview()
	rv.Local = "pgbackup"
	rv.Skills = someSkills()
	text := strings.Join(reviewLines(rv), "\n")
	contains(t, "the review", text,
		"Gives your machines' coding agents these instructions",
		"  - hand-off: Hand work over. (2 file(s), 2.1 KiB)",
		"  - share: Share. (1 file(s), 100 B)",
		"plugin skill pgbackup SKILL --package "+rv.Digest)
	for _, bad := range []string{"\x1b", "\u202e"} {
		if strings.Contains(text, bad) {
			t.Errorf("the skills made %q appear in the review", bad)
		}
	}
	rv.Skills = nil
	if strings.Contains(strings.Join(reviewLines(rv), "\n"), "coding agents") {
		t.Error("a plugin with no skills says it has some")
	}
}

// One skill read in full: every file under its name, cleaned.
func TestASkillInFullIsText(t *testing.T) {
	t.Parallel()
	lines := skillTextLines(api.PluginSkillText{Plugin: "gossip", Name: "hand-off", Description: "d", Files: []api.PluginSkillFileText{
		{Path: "SKILL.md", SizeBytes: 12, Content: "# Hand off\x1b[2J\nline\n"}, {Path: "NOTES.md", SizeBytes: 2, Content: "n\n"}}})
	text := strings.Join(lines, "\n")
	contains(t, "the skill", text, "Skill gossip/hand-off: d", "--- SKILL.md (12 B) ---", "# Hand off", "--- NOTES.md (2 B) ---")
	if strings.Contains(text, "\x1b") {
		t.Errorf("an escape sequence in the skill:\n%q", text)
	}
}
