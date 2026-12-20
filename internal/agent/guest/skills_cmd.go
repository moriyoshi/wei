package guest

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// `wei-agent skills`: the instructions that plugins give this machine's coding agents (.agents/docs/design/plugin-skills.md). The daemon puts each skill of
// each plugin that is on in a read-only folder, /usr/share/wei/skills/<plugin>/<skill>/ (a SKILL.md and files beside it); the coding agents look for skills
// in a project's .agents/skills and .claude/skills and in ~/.claude/skills, so these commands link the one to the other.
//
//	wei-agent skills list                         the skills this machine has
//	wei-agent skills link [-repo DIR] [-home]     symbolic links DIR/.agents/skills/<plugin>-<skill> and DIR/.claude/skills/<plugin>-<skill> (and, when
//	                                              asked, ~/.claude/skills/<plugin>-<skill>) to the read-only folders
//	wei-agent skills unlink [-repo DIR] [-home]   removes the links that link made, and no other file
//
// A link never replaces a file or folder of the person's own: where one is in the way it is left and said, and the exit status is 1. Linking twice is the
// same as once. A link that points at a skill that is gone (the plugin was turned off) is removed by the next link or unlink. What is linked is the
// plugin's text, which the person accepted when turning the plugin on; it is not run, and nothing in it is written by this command.

// skillsRoot is the folder the daemon projects the skills in (tests change it).
var skillsRoot = agentapi.SkillsDirUnix

var skillNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// skill is one skill found in the root.
type skill struct{ plugin, name, dir string }

// link is the name of the link to it: <plugin>-<skill>.
func (s skill) link() string { return s.plugin + "-" + s.name }

var skillsRootMu sync.Mutex

// SkillsMainAt is SkillsMain over another folder of skills: the scenarios of the fake target, whose machine's file system is a folder of the host's.
func SkillsMainAt(root string, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	skillsRootMu.Lock()
	defer skillsRootMu.Unlock()
	old := skillsRoot
	skillsRoot = root
	defer func() { skillsRoot = old }()
	return SkillsMain(args, stdout, stderr, getenv)
}

// SkillsMain is the command. args follow `skills`.
func SkillsMain(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: wei-agent skills list | link [-repo DIR] [-home] | unlink [-repo DIR] [-home]")
		return 2
	}
	if runtime.GOOS == "windows" {
		fmt.Fprintf(stderr, "wei-agent skills: links are not made on Windows (they need a privilege that a copy would not): the skills are in %s\n", agentapi.SkillsDirWindows)
		return 1
	}
	switch args[0] {
	case "list":
		return skillsList(stdout, stderr)
	case "link", "unlink":
		fs := flag.NewFlagSet("skills "+args[0], flag.ContinueOnError)
		fs.SetOutput(stderr)
		repo := fs.String("repo", "", "the project `DIR` whose .agents/skills and .claude/skills get the links")
		home := fs.Bool("home", false, "also (un)link in ~/.claude/skills, for every project of this user")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if fs.NArg() != 0 || *repo == "" && !*home {
			fmt.Fprintf(stderr, "usage: wei-agent skills %s [-repo DIR] [-home]  (name at least one of them)\n", args[0])
			return 2
		}
		var homeDir string
		if *home {
			if homeDir = getenv("HOME"); homeDir == "" {
				fmt.Fprintln(stderr, "wei-agent skills: -home: no home folder ($HOME is empty)")
				return 1
			}
		}
		places := skillPlaces(*repo, homeDir)
		if args[0] == "link" {
			return skillsLink(places, stdout, stderr)
		}
		return skillsUnlink(places, stdout, stderr)
	}
	fmt.Fprintf(stderr, "wei-agent skills: %q is not a command: list, link, unlink\n", args[0])
	return 2
}

// skillPlaces are the folders the links are made in.
func skillPlaces(repo, home string) []string {
	var out []string
	if repo != "" {
		out = append(out, filepath.Join(repo, ".agents", "skills"), filepath.Join(repo, ".claude", "skills"))
	}
	if home != "" {
		out = append(out, filepath.Join(home, ".claude", "skills"))
	}
	return out
}

// LinkSkillsInRepo is what `wei-agent gossip setup -repo DIR` calls once Git is set up: the links in the repository, as `skills link -repo DIR` makes them.
// A machine with no skills (no plugin that gives any is on) is left alone, in silence.
func LinkSkillsInRepo(repo string, stdout, stderr io.Writer) {
	if runtime.GOOS == "windows" {
		return
	}
	if len(findSkills()) == 0 {
		return
	}
	skillsLink(skillPlaces(repo, ""), stdout, stderr)
}

// findSkills lists <root>/<plugin>/<skill> folders that have a SKILL.md, by plugin and name. A name that is not a plain one, or a folder that is a link, is not a
// skill: the root is the daemon's, but this command does not take what it reads there for a path.
func findSkills() []skill {
	var out []skill
	plugins, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil
	}
	for _, p := range plugins {
		if !p.IsDir() || !skillNameRE.MatchString(p.Name()) {
			continue
		}
		skills, err := os.ReadDir(filepath.Join(skillsRoot, p.Name()))
		if err != nil {
			continue
		}
		for _, s := range skills {
			dir := filepath.Join(skillsRoot, p.Name(), s.Name())
			if !s.IsDir() || !skillNameRE.MatchString(s.Name()) {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
				continue
			}
			out = append(out, skill{plugin: p.Name(), name: s.Name(), dir: dir})
		}
	}
	return out
}

func skillsList(stdout, stderr io.Writer) int {
	ss := findSkills()
	if len(ss) == 0 {
		fmt.Fprintf(stdout, "no skills in %s (a plugin that gives machines skills is not on, or this machine has not got them yet)\n", skillsRoot)
		return 0
	}
	for _, s := range ss {
		fmt.Fprintf(stdout, "%s/%s  %s\n", s.plugin, s.name, s.dir)
	}
	return 0
}

// madeHere says whether the entry at p is a symbolic link that this command makes: one that points into the skills root.
func madeHere(p string) (target string, ok bool) {
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	t, err := os.Readlink(p)
	if err != nil {
		return "", false
	}
	return t, strings.HasPrefix(t, skillsRoot+"/")
}

func skillsLink(places []string, stdout, stderr io.Writer) int {
	ss := findSkills()
	if len(ss) == 0 {
		fmt.Fprintf(stdout, "no skills in %s: nothing to link\n", skillsRoot)
	}
	conflicts := 0
	for _, place := range places {
		// Links that this command made and that point at a skill that is gone go first (the plugin was turned off).
		pruneSkillLinks(place, stdout, stderr, func(name, target string) bool {
			_, err := os.Stat(target)
			return errors.Is(err, fs.ErrNotExist)
		})
		for _, s := range ss {
			lp := filepath.Join(place, s.link())
			switch t, ours := madeHere(lp); {
			case ours && t == s.dir:
				fmt.Fprintf(stdout, "already linked  %s\n", lp)
				continue
			case ours:
				// One of ours that points at another place (the folder moved): the same link, made again.
				if err := os.Remove(lp); err != nil {
					fmt.Fprintf(stderr, "wei-agent skills: %v\n", err)
					conflicts++
					continue
				}
			default:
				if _, err := os.Lstat(lp); err == nil {
					fmt.Fprintf(stderr, "skipped         %s: it exists and is not a link made by wei-agent skills; it is left as it is\n", lp)
					conflicts++
					continue
				}
			}
			if err := os.MkdirAll(place, 0o755); err != nil {
				fmt.Fprintf(stderr, "wei-agent skills: %v\n", err)
				conflicts++
				continue
			}
			if err := os.Symlink(s.dir, lp); err != nil {
				fmt.Fprintf(stderr, "wei-agent skills: %v\n", err)
				conflicts++
				continue
			}
			fmt.Fprintf(stdout, "linked          %s -> %s\n", lp, s.dir)
		}
	}
	if conflicts > 0 {
		return 1
	}
	return 0
}

func skillsUnlink(places []string, stdout, stderr io.Writer) int {
	n := 0
	for _, place := range places {
		n += pruneSkillLinks(place, stdout, stderr, func(string, string) bool { return true })
	}
	if n == 0 {
		fmt.Fprintln(stdout, "no links of wei-agent skills to remove")
	}
	return 0
}

// pruneSkillLinks removes, in place, the links this command made (they point into the skills root) for which drop says yes, and says each. It never touches
// anything else, and returns how many it removed.
func pruneSkillLinks(place string, stdout, stderr io.Writer, drop func(name, target string) bool) int {
	ents, err := os.ReadDir(place)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		lp := filepath.Join(place, e.Name())
		t, ours := madeHere(lp)
		if !ours || !drop(e.Name(), t) {
			continue
		}
		if err := os.Remove(lp); err != nil {
			fmt.Fprintf(stderr, "wei-agent skills: %v\n", err)
			continue
		}
		fmt.Fprintf(stdout, "removed         %s\n", lp)
		n++
	}
	return n
}
