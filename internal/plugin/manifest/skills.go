package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/pkgfile"
)

// Skills are instructions that a plugin gives the coding agents of the machines it serves (.agents/docs/design/plugin-skills.md): folders, each
// with a SKILL.md (a front matter with a name and a description, then the text) and plain text files beside it. They are static files of the
// plugin's package (or, for a plugin of the daemon's own, of the daemon): never written by the running plugin, covered by the manifest's hash
// (through the SHA-256 of every file), listed in the review, and given to the machines in a read-only volume the daemon keeps for the plugin.

// Limits of a plugin's skills.
const (
	// MaxSkills is the most skills a plugin has, MaxSkillFiles the most files in one skill folder (SKILL.md included).
	MaxSkills     = 8
	MaxSkillFiles = 16
	// MaxSkillFileBytes bounds one file, MaxSkillsBytes the files of all of a plugin's skills together.
	MaxSkillFileBytes = pkgfile.MaxSkillFileBytes
	MaxSkillsBytes    = pkgfile.MaxSkillsTotalBytes
	// MaxSkillName is the longest skill name; it makes part of a volume's name and of a folder's name in the machines.
	MaxSkillName = 24
	// MaxSkillDescription is the longest description (the coding agents read it to decide when to use the skill).
	MaxSkillDescription = 1024
	// SkillMainFile is the file that makes a folder a skill.
	SkillMainFile = "SKILL.md"
	// SkillsDir is the folder of a package that holds the skills: skills/<name>/<file>.
	SkillsDir = pkgfile.SkillsDir
)

// SkillFile is one file of a skill: its name in the skill's folder, its size and the SHA-256 of its bytes.
type SkillFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Skill is one skill as the manifest says it. Name and Description are those of the front matter of its SKILL.md, which the reader has checked.
type Skill struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Files       []SkillFile `json:"files"`
}

// SkillTree is the text of a plugin's skills: skill name, then file name, then the bytes.
type SkillTree map[string]map[string][]byte

// Clone is a copy that shares no memory with t.
func (t SkillTree) Clone() SkillTree {
	out := make(SkillTree, len(t))
	for n, files := range t {
		c := make(map[string][]byte, len(files))
		for p, b := range files {
			c[p] = bytes.Clone(b)
		}
		out[n] = c
	}
	return out
}

var (
	skillNameRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	skillFileRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// CheckSkillName says whether s can name a skill: lower-case letters, digits and single hyphens, a letter first, at most MaxSkillName.
func CheckSkillName(s string) error {
	if s == "" || len(s) > MaxSkillName || !skillNameRe.MatchString(s) {
		return fmt.Errorf("%q is not a skill's name (lower-case letters, digits and single hyphens, a letter first, at most %d characters)", api.CleanClaim(s, 60), MaxSkillName)
	}
	return nil
}

// CheckSkillFileName says whether s can be the name of a file of a skill: one plain name (no folder: a skill folder is flat), ASCII letters, digits, `.`,
// `_` and `-`, not beginning with a dot, at most 64 bytes, not ending in a dot.
func CheckSkillFileName(s string) error {
	switch {
	case s == "" || len(s) > 64:
		return fmt.Errorf("%q is not 1 to 64 characters", api.CleanClaim(s, 60))
	case strings.ContainsRune(s, '/') || strings.ContainsRune(s, '\\'):
		return fmt.Errorf("%q is in a folder; a skill folder is flat (SKILL.md and files beside it)", api.CleanClaim(s, 60))
	case !skillFileRe.MatchString(s) || strings.HasSuffix(s, "."):
		return fmt.Errorf("%q is not a plain file name (ASCII letters, digits, `.`, `_` and `-`, no dot first or last)", api.CleanClaim(s, 60))
	}
	return nil
}

// CheckSkillText says why data is not text that a skill may hold ("" when it is): valid UTF-8, no NUL or other control character but the tab, the
// line feed and the carriage return, and none of the invisible format characters that make a text read as something else.
func CheckSkillText(data []byte) string {
	if !utf8.Valid(data) {
		return "is not valid UTF-8 text"
	}
	for _, r := range string(data) {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
		case r == 0:
			return "has a NUL: a skill is text"
		case unicode.IsControl(r):
			return fmt.Sprintf("has the control character U+%04X: a skill is text", r)
		case unicode.Is(unicode.Cf, r) || r == ' ' || r == ' ':
			return fmt.Sprintf("has the invisible character U+%04X", r)
		}
	}
	return ""
}

// ParseSkillFrontMatter reads the name and the description of a SKILL.md: a block of lines between two `---` lines at the top, with `name:` and
// `description:` (plain, or quoted with " or '). Other keys are allowed and ignored.
func ParseSkillFrontMatter(text []byte) (name, description string, err error) {
	s := strings.ReplaceAll(string(text), "\r\n", "\n")
	rest, ok := strings.CutPrefix(s, "---\n")
	if !ok {
		return "", "", fmt.Errorf("does not begin with a front matter (a line `---`, then `name:` and `description:`, then `---`)")
	}
	block, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return "", "", fmt.Errorf("has a front matter that is not closed by a line `---`")
	}
	for _, line := range strings.Split(block, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || k != strings.TrimSpace(k) || strings.HasPrefix(k, " ") || strings.HasPrefix(k, "#") {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		}
		switch k {
		case "name":
			name = v
		case "description":
			description = v
		}
	}
	if name == "" {
		return "", "", fmt.Errorf("has no `name:` in its front matter")
	}
	if description == "" {
		return "", "", fmt.Errorf("has no `description:` in its front matter")
	}
	return name, description, nil
}

// BuildSkills checks a plugin's skills and makes what the manifest says of them: the declared folders (in the order the manifest lists them), each
// with its files. tree holds exactly the declared folders; a folder the manifest does not declare, or a declared one the tree lacks, is refused. The
// error says "skills/<name>/<file>: <reason>" (or "skills/<i>"), the field in the words of Validate. Nothing is trusted: the same function reads the
// skills of a plugin of the daemon's own and those of a stranger's package.
func BuildSkills(declared []string, tree SkillTree) ([]Skill, error) {
	if len(declared) > MaxSkills {
		return nil, fmt.Errorf("skills: %d skills, and a plugin has at most %d", len(declared), MaxSkills)
	}
	seen := map[string]bool{}
	var out []Skill
	total := 0
	for i, name := range declared {
		if err := CheckSkillName(name); err != nil {
			return nil, fmt.Errorf("skills/%d: %w", i, err)
		}
		if seen[name] {
			return nil, fmt.Errorf("skills/%d: %q is listed twice", i, name)
		}
		seen[name] = true
		files, ok := tree[name]
		if !ok || len(files) == 0 {
			return nil, fmt.Errorf("skills/%d: the package has no folder %s/%s", i, SkillsDir, name)
		}
		if len(files) > MaxSkillFiles {
			return nil, fmt.Errorf("skills/%s: has %d files, and a skill has at most %d", name, len(files), MaxSkillFiles)
		}
		sk := Skill{Name: name}
		for _, p := range slices.Sorted(mapKeysOf(files)) {
			data := files[p]
			if err := CheckSkillFileName(p); err != nil {
				return nil, fmt.Errorf("skills/%s/%s: %w", name, api.CleanClaim(p, 60), err)
			}
			if len(data) > MaxSkillFileBytes {
				return nil, fmt.Errorf("skills/%s/%s: is %d bytes, and a skill's file has at most %d", name, p, len(data), MaxSkillFileBytes)
			}
			if why := CheckSkillText(data); why != "" {
				return nil, fmt.Errorf("skills/%s/%s: %s", name, p, why)
			}
			total += len(data)
			sum := sha256.Sum256(data)
			sk.Files = append(sk.Files, SkillFile{Path: p, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
		}
		if total > MaxSkillsBytes {
			return nil, fmt.Errorf("skills: the files hold %d bytes, and a plugin's skills have at most %d together", total, MaxSkillsBytes)
		}
		main, ok := files[SkillMainFile]
		if !ok {
			return nil, fmt.Errorf("skills/%s/%s: the folder has no %s", name, SkillMainFile, SkillMainFile)
		}
		fm, desc, err := ParseSkillFrontMatter(main)
		if err != nil {
			return nil, fmt.Errorf("skills/%s/%s: %w", name, SkillMainFile, err)
		}
		if fm != name {
			return nil, fmt.Errorf("skills/%s/%s: the front matter's name is %q, and the folder is %q", name, SkillMainFile, api.CleanClaim(fm, 60), name)
		}
		if len(desc) > MaxSkillDescription || strings.ContainsAny(desc, "\r\n") {
			return nil, fmt.Errorf("skills/%s/%s: the description is not one line of at most %d characters", name, SkillMainFile, MaxSkillDescription)
		}
		sk.Description = desc
		out = append(out, sk)
	}
	for name := range tree {
		if !seen[name] {
			return nil, fmt.Errorf("skills/%s: is in the package and not in the manifest's skills list", api.CleanClaim(name, 60))
		}
	}
	return out, nil
}

func mapKeysOf[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// SkillsFromFS reads the skills of a plugin of the daemon's own from a file system (an embedded folder): dir/<name>/<file> for each declared name. A
// folder in a skill, a link or anything but a regular file is refused, as the package reader refuses it.
func SkillsFromFS(fsys fs.FS, dir string, declared []string) (SkillTree, []Skill, error) {
	tree := SkillTree{}
	for _, name := range declared {
		if err := CheckSkillName(name); err != nil {
			return nil, nil, fmt.Errorf("skills: %w", err)
		}
		ents, err := fs.ReadDir(fsys, path.Join(dir, name))
		if err != nil {
			return nil, nil, fmt.Errorf("skills/%s: %w", name, err)
		}
		files := map[string][]byte{}
		for _, e := range ents {
			if !e.Type().IsRegular() {
				return nil, nil, fmt.Errorf("skills/%s/%s: is not a regular file (a skill folder is flat)", name, e.Name())
			}
			b, err := fs.ReadFile(fsys, path.Join(dir, name, e.Name()))
			if err != nil {
				return nil, nil, err
			}
			files[e.Name()] = b
		}
		tree[name] = files
	}
	skills, err := BuildSkills(declared, tree)
	if err != nil {
		return nil, nil, err
	}
	return tree, skills, nil
}

// SkillNames lists the names of the manifest's skills, in its order.
func (m Manifest) SkillNames() []string {
	out := make([]string, len(m.Skills))
	for i, s := range m.Skills {
		out[i] = s.Name
	}
	return out
}

// checkSkills is Validate's look at the skills the manifest carries (the shape; the text was checked by BuildSkills, whose result these are).
func (m Manifest) checkSkills() error {
	if len(m.Skills) > MaxSkills {
		return fmt.Errorf("skills: %d skills, and a plugin has at most %d", len(m.Skills), MaxSkills)
	}
	seen := map[string]bool{}
	var total int64
	for i, s := range m.Skills {
		at := fmt.Sprintf("skills/%d", i)
		if err := CheckSkillName(s.Name); err != nil {
			return fmt.Errorf("%s/name: %w", at, err)
		}
		if seen[s.Name] {
			return fmt.Errorf("%s/name: %q is used twice", at, s.Name)
		}
		seen[s.Name] = true
		if !api.ValidName(api.PluginSkillsVolumeName(m.Name, s.Name)) {
			return fmt.Errorf("%s/name: %q does not make a volume name with the plugin's", at, s.Name)
		}
		if s.Description == "" || len(s.Description) > MaxSkillDescription || strings.ContainsAny(s.Description, "\r\n\x00") {
			return fmt.Errorf("%s/description: is not one line of 1 to %d characters", at, MaxSkillDescription)
		}
		if len(s.Files) == 0 || len(s.Files) > MaxSkillFiles {
			return fmt.Errorf("%s/files: has %d files, and a skill has 1 to %d", at, len(s.Files), MaxSkillFiles)
		}
		main := false
		files := map[string]bool{}
		for j, f := range s.Files {
			if err := CheckSkillFileName(f.Path); err != nil {
				return fmt.Errorf("%s/files/%d/path: %w", at, j, err)
			}
			if files[f.Path] {
				return fmt.Errorf("%s/files/%d/path: %q is used twice", at, j, f.Path)
			}
			files[f.Path] = true
			if f.Size < 0 || f.Size > MaxSkillFileBytes {
				return fmt.Errorf("%s/files/%d/size: %d is not between 0 and %d", at, j, f.Size, MaxSkillFileBytes)
			}
			if len(f.SHA256) != 64 || strings.Trim(f.SHA256, "0123456789abcdef") != "" {
				return fmt.Errorf("%s/files/%d/sha256: is not a SHA-256 in lower-case hexadecimal", at, j)
			}
			total += f.Size
			main = main || f.Path == SkillMainFile
		}
		if !main {
			return fmt.Errorf("%s/files: has no %s", at, SkillMainFile)
		}
	}
	if total > MaxSkillsBytes {
		return fmt.Errorf("skills: the files hold %d bytes, and a plugin's skills have at most %d together", total, MaxSkillsBytes)
	}
	return nil
}

// SkillViews are the manifest's skills as the API says them.
func (m Manifest) SkillViews() []api.PluginSkill {
	out := make([]api.PluginSkill, 0, len(m.Skills))
	for _, s := range m.Skills {
		v := api.PluginSkill{Name: s.Name, Description: s.Description, Files: make([]api.PluginSkillFile, 0, len(s.Files))}
		for _, f := range s.Files {
			v.Files = append(v.Files, api.PluginSkillFile{Path: f.Path, SizeBytes: f.Size})
		}
		out = append(out, v)
	}
	return out
}

// SkillsKey identifies the skills' content (the SHA-256 of every file): what is given to the machines changes exactly when it changes.
func (m Manifest) SkillsKey() string {
	h := sha256.New()
	for _, s := range m.Skills {
		fmt.Fprintf(h, "%s\x00%s\x00", s.Name, s.Description)
		for _, f := range s.Files {
			fmt.Fprintf(h, "%s\x00%d\x00%s\x00", f.Path, f.Size, f.SHA256)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func cloneSkills(in []Skill) []Skill {
	if in == nil {
		return nil
	}
	out := make([]Skill, len(in))
	for i, s := range in {
		s.Files = slices.Clone(s.Files)
		out[i] = s
	}
	return out
}
