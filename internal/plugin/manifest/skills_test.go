package manifest

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/moriyoshi/wei/internal/plugin/pkgfile"
)

func skillText(name, desc string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n# " + name + "\n"
}

func oneSkill() SkillTree {
	return SkillTree{"share": {"SKILL.md": []byte(skillText("share", "Share work.")), "NOTES.md": []byte("notes\n")}}
}

func TestBuildSkillsReadsAGoodSkill(t *testing.T) {
	sk, err := BuildSkills([]string{"share"}, oneSkill())
	if err != nil {
		t.Fatal(err)
	}
	if len(sk) != 1 || sk[0].Name != "share" || sk[0].Description != "Share work." || len(sk[0].Files) != 2 || sk[0].Files[0].Path != "NOTES.md" || sk[0].Files[1].Path != "SKILL.md" ||
		len(sk[0].Files[0].SHA256) != 64 || sk[0].Files[1].Size != int64(len(skillText("share", "Share work."))) {
		t.Fatalf("%+v", sk)
	}
	m := good()
	m.Skills = sk
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	// Quoted front matter values and extra keys are fine.
	q := SkillTree{"share": {"SKILL.md": []byte("---\nname: \"share\"\nlicense: x\ndescription: 'a: b'\n---\n")}}
	if sk, err := BuildSkills([]string{"share"}, q); err != nil || sk[0].Description != "a: b" {
		t.Fatalf("%v %+v", err, sk)
	}
}

// Each thing a skill may not be is refused, naming the field.
func TestBuildSkillsRefusesNamingTheField(t *testing.T) {
	long := strings.Repeat("d", MaxSkillDescription+1)
	for _, c := range []struct {
		field    string
		declared []string
		tree     SkillTree
	}{
		{"skills/0", []string{"Share"}, SkillTree{"Share": {"SKILL.md": []byte(skillText("Share", "d"))}}},
		{"skills/0", []string{"share--x"}, nil},
		{"skills/0", []string{strings.Repeat("a", MaxSkillName+1)}, nil},
		{"skills/1", []string{"share", "share"}, oneSkill()},
		{"skills/0", []string{"share"}, SkillTree{}},
		{"skills/stray", []string{"share"}, SkillTree{"share": oneSkill()["share"], "stray": {"SKILL.md": []byte("x")}}},
		{"skills/share/SKILL.md", []string{"share"}, SkillTree{"share": {"README.md": []byte("x")}}},
		{"skills/share/SKILL.md", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte("no front matter")}}},
		{"skills/share/SKILL.md", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte("---\nname: share\n---\n")}}},
		{"skills/share/SKILL.md", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte("---\nname: other\ndescription: d\n---\n")}}},
		{"skills/share/SKILL.md", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte(skillText("share", long))}}},
		{"skills/share/SKILL.md", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte("---\nname: share\ndescription: d\n")}}},
		{"skills/share/a b.md", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte(skillText("share", "d")), "a b.md": []byte("x")}}},
		{"skills/share/.hidden", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte(skillText("share", "d")), ".hidden": []byte("x")}}},
		{"skills/share/a/b", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte(skillText("share", "d")), "a/b": []byte("x")}}},
		{"skills/share/bin", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte(skillText("share", "d")), "bin": {0, 1, 2}}}},
		{"skills/share/bad", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte(skillText("share", "d")), "bad": []byte{0xff, 0xfe}}}},
		{"skills/share/bidi", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte(skillText("share", "d")), "bidi": []byte("a\u202eb")}}},
		{"skills/share/big", []string{"share"}, SkillTree{"share": {"SKILL.md": []byte(skillText("share", "d")), "big": bytes.Repeat([]byte("a"), MaxSkillFileBytes+1)}}},
		{"skills", []string{"a", "b", "c", "d", "e"}, many(5, MaxSkillFileBytes-200)},
		{"skills", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}, many(9, 10)},
	} {
		_, err := BuildSkills(c.declared, c.tree)
		if err == nil {
			t.Errorf("%s: accepted", c.field)
			continue
		}
		if !strings.HasPrefix(err.Error(), c.field+":") {
			t.Errorf("%s: the error names another field: %v", c.field, err)
		}
	}
	files := SkillTree{"share": {"SKILL.md": []byte(skillText("share", "d"))}}
	for i := 0; i <= MaxSkillFiles; i++ {
		files["share"]["f"+string(rune('a'+i%26))+string(rune('a'+i/26))] = []byte("x")
	}
	if _, err := BuildSkills([]string{"share"}, files); err == nil || !strings.HasPrefix(err.Error(), "skills/share:") {
		t.Errorf("too many files: %v", err)
	}
}

func many(n, size int) SkillTree {
	t := SkillTree{}
	for i := 0; i < n; i++ {
		name := string(rune('a' + i))
		t[name] = map[string][]byte{"SKILL.md": []byte(skillText(name, "d") + strings.Repeat("x", size))}
	}
	return t
}

// Accepting the manifest accepts the skills: the hash covers each file, so another text is another hash, and another description too.
func TestTheHashCoversTheSkills(t *testing.T) {
	m := good()
	h0 := m.Hash("img")
	a := m
	a.Skills, _ = BuildSkills([]string{"share"}, oneSkill())
	if a.Hash("img") == h0 {
		t.Fatal("a manifest with a skill has the hash of one without")
	}
	other := oneSkill()
	other["share"]["NOTES.md"] = []byte("notes!\n")
	b := m
	b.Skills, _ = BuildSkills([]string{"share"}, other)
	if a.Hash("img") == b.Hash("img") {
		t.Fatal("another text of a file is the same hash")
	}
	d := oneSkill()
	d["share"]["SKILL.md"] = []byte(skillText("share", "Other words."))
	c := m
	c.Skills, _ = BuildSkills([]string{"share"}, d)
	if a.Hash("img") == c.Hash("img") {
		t.Fatal("another description is the same hash")
	}
	again := m
	again.Skills, _ = BuildSkills([]string{"share"}, oneSkill())
	if a.Hash("img") != again.Hash("img") || a.SkillsKey() == b.SkillsKey() {
		t.Fatal("the hash or the skills' key is not stable or not specific")
	}
	if a.View("img", "").Skills[0].Files[0].SizeBytes == 0 {
		t.Fatal("the API's view of the skills has no sizes")
	}
}

func TestAManifestWithBadSkillsIsRefusedByValidate(t *testing.T) {
	m := good()
	m.Skills, _ = BuildSkills([]string{"share"}, oneSkill())
	for field, edit := range map[string]func(*Manifest){
		"skills/0/name":           func(m *Manifest) { m.Skills[0].Name = "Bad Name" },
		"skills/0/description":    func(m *Manifest) { m.Skills[0].Description = "" },
		"skills/0/files":          func(m *Manifest) { m.Skills[0].Files = m.Skills[0].Files[:1] },
		"skills/0/files/0/sha256": func(m *Manifest) { m.Skills[0].Files[0].SHA256 = "xyz" },
		"skills/0/files/0/path":   func(m *Manifest) { m.Skills[0].Files[0].Path = "../x" },
		"skills/1/name":           func(m *Manifest) { m.Skills = append(m.Skills, m.Skills[0]) },
	} {
		c := m
		c.Skills = cloneSkills(m.Skills)
		edit(&c)
		err := c.Validate()
		if err == nil || !strings.HasPrefix(err.Error(), field+":") {
			t.Errorf("%s: %v", field, err)
		}
	}
}

func TestSkillsFromFS(t *testing.T) {
	fsys := fstest.MapFS{
		"skills/share/SKILL.md": {Data: []byte(skillText("share", "d"))},
		"skills/share/x.md":     {Data: []byte("x")},
	}
	tree, sk, err := SkillsFromFS(fsys, "skills", []string{"share"})
	if err != nil || len(sk) != 1 || len(tree["share"]) != 2 {
		t.Fatalf("%v %+v", err, sk)
	}
	fsys["skills/share/deep/y.md"] = &fstest.MapFile{Data: []byte("y")}
	if _, _, err := SkillsFromFS(fsys, "skills", []string{"share"}); err == nil {
		t.Fatal("a folder in a skill was accepted")
	}
	if _, _, err := SkillsFromFS(fsys, "skills", []string{"nothere"}); err == nil {
		t.Fatal("a missing folder was accepted")
	}
}

// A package's skills go through the package reader and the manifest's rules: Pack makes them part of the file, ParseManifest checks the list against
// the folders, and the review has them.
func TestAPackageCarriesItsSkills(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(`schema: 1
name: demo
version: 1.0.0
publisher: {name: Acme Ltd}
title: Demo
description: A demo.
command: ["/bin/demo"]
port: 9001
health: health
endpoints:
  - {name: health, kind: http, callers: [daemon, person], methods: [GET], path: /v1/health, listener: {kind: socket}, max_response: 16384}
permissions: []
skills: [share]
`), 0o644); err != nil {
		t.Fatal(err)
	}
	rootfs := filepath.Join(dir, "rootfs", "bin")
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootfs, "demo"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	sd := filepath.Join(dir, "skills", "share")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "SKILL.md"), []byte(skillText("share", "Share work.")), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	p, err := Pack(PackOptions{Dir: dir, Arch: "amd64"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Parsed.Manifest.Skills) != 1 || p.Parsed.Manifest.Skills[0].Name != "share" {
		t.Fatalf("the packed manifest: %+v", p.Parsed.Manifest.Skills)
	}
	in, err := Inspect(bytes.NewReader(out.Bytes()), ThirdParty{})
	if err != nil {
		t.Fatal(err)
	}
	if got := in.Parsed.Manifest.View("d", "").Skills; len(got) != 1 || got[0].Description != "Share work." || string(in.Skills["share"]["SKILL.md"]) != skillText("share", "Share work.") {
		t.Fatalf("inspect: %+v", got)
	}
	// An executable skill file is refused when the package is made.
	if err := os.WriteFile(filepath.Join(sd, "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Pack(PackOptions{Dir: dir, Arch: "amd64"}, io.Discard); err == nil || !strings.Contains(err.Error(), "execute bit") {
		t.Fatalf("an executable skill file: %v", err)
	}
	_ = os.Remove(filepath.Join(sd, "run.sh"))
	// A symbolic link is refused.
	if err := os.Symlink("/etc/passwd", filepath.Join(sd, "link.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := Pack(PackOptions{Dir: dir, Arch: "amd64"}, io.Discard); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("a link: %v", err)
	}
	_ = os.Remove(filepath.Join(sd, "link.md"))
	// A skills folder the manifest does not list, and a listed one that is not there, are refused naming the field.
	if err := os.MkdirAll(filepath.Join(dir, "skills", "stray"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "skills", "stray", "SKILL.md"), []byte(skillText("stray", "s")), 0o644)
	if _, err := Pack(PackOptions{Dir: dir, Arch: "amd64"}, io.Discard); err == nil || !strings.Contains(err.Error(), "skills/stray") {
		t.Fatalf("an unlisted folder: %v", err)
	}
	// What the reader keeps comes through ParseManifest the same way.
	c, err := pkgfile.Scan(bytes.NewReader(out.Bytes()), pkgfile.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseManifest(c.Manifest, ParseOptions{Arch: "amd64", Reserved: Reserved(nil)}); err == nil || !strings.Contains(err.Error(), "skills/0") {
		t.Fatalf("a package whose skills were left out: %v", err)
	}
}
