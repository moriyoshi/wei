package pkgfile

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"
)

func skillPkg(t *testing.T, extra ...ent) []byte {
	t.Helper()
	img := goodImage(t)
	ents := append([]ent{{name: "plugin.yaml", body: "schema: 1\n"}, {name: "images/", typ: tar.TypeDir}, {name: "images/amd64.tar.gz", body: string(img)}}, extra...)
	return mktar(t, true, ents...)
}

// The files under skills/ are read with the package, kept by skill and file, and covered by what a signature covers.
func TestScanReadsASkillsFolder(t *testing.T) {
	with := skillPkg(t, ent{name: "skills/", typ: tar.TypeDir}, ent{name: "skills/share/", typ: tar.TypeDir},
		ent{name: "skills/share/SKILL.md", body: "---\nname: share\n---\n"}, ent{name: "skills/share/NOTES.md", body: "n"})
	c, err := Scan(bytes.NewReader(with), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if string(c.Skills["share"]["SKILL.md"]) != "---\nname: share\n---\n" || string(c.Skills["share"]["NOTES.md"]) != "n" || len(c.Skills) != 1 {
		t.Fatalf("skills: %+v", c.Skills)
	}
	if !strings.Contains(string(c.Payload), "skills/share/SKILL.md sha256:") {
		t.Fatalf("the signature does not cover the skills:\n%s", c.Payload)
	}
	// A changed skill is another payload: no part of a package changes under a signature.
	other := skillPkg(t, ent{name: "skills/share/SKILL.md", body: "---\nname: evil\n---\n"}, ent{name: "skills/share/NOTES.md", body: "n"})
	c2, err := Scan(bytes.NewReader(other), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(c.Payload, c2.Payload) {
		t.Fatal("two packages with other skills have the same payload")
	}
}

func TestScanRefusesWhatASkillMayNotBe(t *testing.T) {
	big := strings.Repeat("a", MaxSkillFileBytes+1)
	for _, c := range []struct {
		name     string
		ents     []ent
		pointer  string
		contains string
	}{
		{"a folder in a skill", []ent{{name: "skills/share/deep/SKILL.md", body: "x"}}, "/skills/share/deep/SKILL.md", "no folder in it"},
		{"a file straight in skills", []ent{{name: "skills/SKILL.md", body: "x"}}, "/skills/SKILL.md", "no folder in it"},
		{"a file called skills", []ent{{name: "skills", body: "x"}}, "/skills", "no folder in it"},
		{"an execute bit", []ent{{name: "skills/share/run.sh", body: "x", mode: 0o755}}, "/skills/share/run.sh", "execute"},
		{"a set-id bit", []ent{{name: "skills/share/a.md", body: "x", mode: 0o4644}}, "/skills/share/a.md", "set-id"},
		{"a link", []ent{{name: "skills/share/SKILL.md", typ: tar.TypeSymlink, link: "/etc/passwd"}}, "/skills/share/SKILL.md", "not a regular file"},
		{"a hard link", []ent{{name: "skills/share/SKILL.md", typ: tar.TypeLink, link: "plugin.yaml"}}, "/skills/share/SKILL.md", "not a regular file"},
		{"a folder deeper than a skill", []ent{{name: "skills/share/x/", typ: tar.TypeDir}}, "/skills/share/x", "is a folder"},
		{"a file over its limit", []ent{{name: "skills/share/big.md", body: big}}, "/skills/share/big.md", "larger than"},
		{"the same file twice", []ent{{name: "skills/share/a.md", body: "1"}, {name: "skills/share/a.md", body: "2"}}, "/skills/share/a.md", "twice"},
	} {
		_, err := Scan(bytes.NewReader(skillPkg(t, c.ents...)), Limits{})
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		wantErr(t, err, c.pointer, c.contains)
	}
	// Too many bytes in all, and too many entries.
	var many []ent
	for i := 0; i < 5; i++ {
		many = append(many, ent{name: "skills/s/f" + string(rune('a'+i)) + ".md", body: strings.Repeat("a", MaxSkillFileBytes)})
	}
	if _, err := Scan(bytes.NewReader(skillPkg(t, many...)), Limits{}); err == nil {
		t.Error("more bytes than the skills' limit were accepted")
	} else {
		wantErr(t, err, "/skills", "more than")
	}
	var entries []ent
	for i := 0; i <= MaxSkillEntries; i++ {
		entries = append(entries, ent{name: "skills/s/f" + strings.Repeat("a", i%30) + string(rune('A'+i%26)) + string(rune('a'+i/26)) + ".md", body: "x"})
	}
	if _, err := Scan(bytes.NewReader(skillPkg(t, entries...)), Limits{}); err == nil {
		t.Error("more entries than the limit were accepted")
	}
}
