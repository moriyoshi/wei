package guest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

// skillsMachine makes a root of skills as the daemon's projection leaves it (<plugin>/<skill>/SKILL.md) and points the commands at it.
func skillsMachine(t *testing.T, skills ...string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("links are not made on Windows")
	}
	root := t.TempDir()
	old := skillsRoot
	skillsRoot = root
	t.Cleanup(func() { skillsRoot = old })
	for _, s := range skills { // "plugin/skill"
		dir := filepath.Join(root, s)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: x\ndescription: y\n---\n"), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func skills(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := SkillsMain(args, &out, &errb, func(k string) string {
		if k == "HOME" {
			return os.Getenv("WEI_TEST_HOME")
		}
		return ""
	})
	return code, out.String(), errb.String()
}

func TestSkillsLinkMakesTheLinksAndIsIdempotent(t *testing.T) {
	root := skillsMachine(t, "gossip/share-your-work", "gossip/hand-off", "certs/x")
	repo := t.TempDir()
	code, out, errb := skills(t, "link", "-repo", repo)
	if code != 0 || errb != "" {
		t.Fatalf("%d %s %s", code, out, errb)
	}
	for _, place := range []string{".agents/skills", ".claude/skills"} {
		for _, l := range []string{"gossip-share-your-work", "gossip-hand-off", "certs-x"} {
			p := filepath.Join(repo, place, l)
			target, err := os.Readlink(p)
			if err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			if !strings.HasPrefix(target, root+"/") {
				t.Fatalf("%s points at %s", p, target)
			}
			if b, err := os.ReadFile(filepath.Join(p, "SKILL.md")); err != nil || !strings.Contains(string(b), "description") {
				t.Fatalf("the skill is not readable through the link: %v", err)
			}
		}
	}
	if strings.Count(out, "linked ") != 6 {
		t.Fatalf("output:\n%s", out)
	}
	// Again: the same, and it says so.
	code, out, _ = skills(t, "link", "-repo", repo)
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "linked ") {
			t.Fatalf("the second link made %q", l)
		}
	}
	if code != 0 || strings.Count(out, "already linked") != 6 {
		t.Fatalf("again: %d\n%s", code, out)
	}
}

func TestSkillsLinkNeverOverwritesAFileOfThePersons(t *testing.T) {
	skillsMachine(t, "gossip/hand-off", "gossip/share-your-work")
	repo := t.TempDir()
	mine := filepath.Join(repo, ".agents", "skills", "gossip-hand-off")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mine, "SKILL.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(repo, ".claude", "skills", "gossip-share-your-work")
	if err := os.MkdirAll(filepath.Dir(elsewhere), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/somewhere/else", elsewhere); err != nil {
		t.Fatal(err)
	}
	code, out, errb := skills(t, "link", "-repo", repo)
	if code != 1 || strings.Count(errb, "skipped") != 2 {
		t.Fatalf("%d\n%s\n%s", code, out, errb)
	}
	if b, _ := os.ReadFile(filepath.Join(mine, "SKILL.md")); string(b) != "mine" {
		t.Fatal("a folder of the person's was changed")
	}
	if l, _ := os.Readlink(elsewhere); l != "/somewhere/else" {
		t.Fatalf("a link to somewhere else was replaced: %q", l)
	}
	// What was free is linked all the same.
	if _, err := os.Readlink(filepath.Join(repo, ".agents", "skills", "gossip-share-your-work")); err != nil {
		t.Fatal(err)
	}
	// And a plain file where the link would be is left too.
	repo2 := t.TempDir()
	file := filepath.Join(repo2, ".agents", "skills", "gossip-hand-off")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := skills(t, "link", "-repo", repo2); code != 1 {
		t.Fatalf("a file in the way: %d", code)
	}
	if b, _ := os.ReadFile(file); string(b) != "a file" {
		t.Fatal("a file was overwritten")
	}
}

func TestSkillsUnlinkRemovesOnlyItsOwnLinks(t *testing.T) {
	skillsMachine(t, "gossip/hand-off")
	repo := t.TempDir()
	skills(t, "link", "-repo", repo)
	other := filepath.Join(repo, ".agents", "skills", "mine")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(repo, ".agents", "skills", "elsewhere")
	if err := os.Symlink("/somewhere/else", foreign); err != nil {
		t.Fatal(err)
	}
	if code, out, errb := skills(t, "unlink", "-repo", repo); code != 0 || strings.Count(out, "removed") != 2 {
		t.Fatalf("%d\n%s\n%s", code, out, errb)
	}
	for _, p := range []string{filepath.Join(repo, ".agents", "skills", "gossip-hand-off"), filepath.Join(repo, ".claude", "skills", "gossip-hand-off")} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s is still there", p)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("a folder of the person's went with the links")
	}
	if l, _ := os.Readlink(foreign); l != "/somewhere/else" {
		t.Fatal("a link that is not ours went")
	}
	// Nothing to remove the second time.
	if code, out, _ := skills(t, "unlink", "-repo", repo); code != 0 || !strings.Contains(out, "no links") {
		t.Fatalf("again: %d %s", code, out)
	}
}

// The plugin was turned off: the folders are gone and the links dangle. The next link or unlink removes them, and only them.
func TestSkillsLinkPrunesTheLinksOfSkillsThatAreGone(t *testing.T) {
	root := skillsMachine(t, "gossip/hand-off", "gossip/share-your-work")
	repo := t.TempDir()
	skills(t, "link", "-repo", repo)
	if err := os.RemoveAll(filepath.Join(root, "gossip", "hand-off")); err != nil {
		t.Fatal(err)
	}
	code, out, _ := skills(t, "link", "-repo", repo)
	if code != 0 || strings.Count(out, "removed") != 2 {
		t.Fatalf("%d\n%s", code, out)
	}
	if _, err := os.Lstat(filepath.Join(repo, ".agents", "skills", "gossip-hand-off")); err == nil {
		t.Fatal("the dangling link is still there")
	}
	if _, err := os.Readlink(filepath.Join(repo, ".agents", "skills", "gossip-share-your-work")); err != nil {
		t.Fatal("the live link went")
	}
}

func TestSkillsHomeIsOnlyWhenAsked(t *testing.T) {
	skillsMachine(t, "gossip/hand-off")
	home := t.TempDir()
	t.Setenv("WEI_TEST_HOME", home)
	repo := t.TempDir()
	skills(t, "link", "-repo", repo)
	if _, err := os.Lstat(filepath.Join(home, ".claude")); err == nil {
		t.Fatal("the home folder was written without -home")
	}
	if code, _, errb := skills(t, "link", "-home"); code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	if _, err := os.Readlink(filepath.Join(home, ".claude", "skills", "gossip-hand-off")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".agents")); err == nil {
		t.Fatal("-home made .agents")
	}
	if code, _, _ := skills(t, "unlink", "-home"); code != 0 {
		t.Fatal(code)
	}
	if _, err := os.Lstat(filepath.Join(home, ".claude", "skills", "gossip-hand-off")); err == nil {
		t.Fatal("unlink -home left the link")
	}
}

func TestSkillsNeedsAPlaceAndIgnoresWhatIsNotASkill(t *testing.T) {
	root := skillsMachine(t, "gossip/hand-off")
	if code, _, errb := skills(t, "link"); code != 2 || !strings.Contains(errb, "-repo") {
		t.Fatalf("%d %s", code, errb)
	}
	// A folder without SKILL.md, a name that is not plain, and a link in the root are not skills.
	_ = os.MkdirAll(filepath.Join(root, "gossip", "empty"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "gossip", "Bad Name"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "gossip", "Bad Name", "SKILL.md"), nil, 0o644)
	_ = os.Symlink("/etc", filepath.Join(root, "gossip", "etc"))
	_, out, _ := skills(t, "list")
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "gossip/hand-off") {
		t.Fatalf("list:\n%s", out)
	}
}

// `gossip setup -repo` links the skills of the machine into the repository it sets up, and not otherwise.
func TestGossipSetupLinksTheSkillsIntoTheRepository(t *testing.T) {
	needGit(t)
	skillsMachine(t, "gossip/hand-off")
	root := testRootPEM(t)
	r := newGossipRig(t, func() (int, any) {
		return 200, api.GossipSetup{Name: "gossip.e.wei.internal", Machine: "web", Root: root}
	})
	repo := filepath.Join(r.root, "work")
	cmd := exec.Command("git", "init", "-q", repo)
	cmd.Env = r.o.Env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	var out, errb bytes.Buffer
	if code := GossipMain([]string{"setup"}, &out, &errb, r.o); code != 0 {
		t.Fatalf("%d: %s", code, errb.String())
	}
	if _, err := os.Lstat(filepath.Join(repo, ".agents")); err == nil {
		t.Fatal("setup with no -repo linked skills")
	}
	out.Reset()
	if code := GossipMain([]string{"setup", "-repo", repo}, &out, &errb, r.o); code != 0 {
		t.Fatalf("%d: %s", code, errb.String())
	}
	for _, place := range []string{".agents", ".claude"} {
		if _, err := os.Readlink(filepath.Join(repo, place, "skills", "gossip-hand-off")); err != nil {
			t.Fatalf("%s: %v\n%s", place, err, out.String())
		}
	}
}

// The daemon's projection is the one place under /usr that the agent writes: exactly <skills folder>/<plugin>/<skill>.
func TestTheAgentTakesTheSkillsPathAndNoOtherUnderUsr(t *testing.T) {
	for p, ok := range map[string]bool{
		"/usr/share/wei/skills/gossip/hand-off":   true,
		"/usr/share/wei/skills/gossip":            false,
		"/usr/share/wei/skills":                   false,
		"/usr/share/wei/skills/gossip/hand-off/x": false,
		"/usr/share/wei/skills/gossip/..":         false,
		"/usr/share/wei/skills/../../bin/x":       false,
		"/usr/share/wei/skills/gossip/.hidden":    false,
		"/usr/share/wei/skills/Gossip/hand-off":   false,
		"/usr/share/wei/skillsx/gossip/hand-off":  false,
		"/usr/share/other/gossip/hand-off":        false,
		"/usr/bin/x":                              false,
	} {
		err := checkMountPath(false, p)
		if (err == nil) != ok {
			t.Errorf("%s: err %v, want ok=%v", p, err, ok)
		}
	}
}
