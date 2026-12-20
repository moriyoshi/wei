package gossipcommit

import (
	"bytes"
	"strings"
	"testing"
)

const tree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
const p1 = "1111111111111111111111111111111111111111"
const p2 = "2222222222222222222222222222222222222222"

func raw(extra string) []byte {
	return []byte("tree " + tree + "\nparent " + p1 + "\nauthor Ada Lovelace <ada@example.org> 1700000000 +0100\ncommitter Bob <bob@example.org> 1700000100 -0500\n" + extra + "\nSubject line\n\nBody\n")
}

func TestParseAndWriteRoundTrip(t *testing.T) {
	for name, in := range map[string][]byte{
		"plain":     raw(""),
		"encoding":  raw("encoding ISO-8859-1\n"),
		"gpgsig":    raw("gpgsig -----BEGIN PGP SIGNATURE-----\n \n abc\n -----END PGP SIGNATURE-----\n"),
		"mergetag":  raw("mergetag object " + p2 + "\n type commit\n tag v1\n \n message\n"),
		"no body":   []byte("tree " + tree + "\nauthor A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n\n"),
		"two par":   []byte("tree " + tree + "\nparent " + p1 + "\nparent " + p2 + "\nauthor A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n\nm"),
		"no blank":  []byte("tree " + tree + "\nauthor A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n"),
		"odd bytes": []byte("tree " + tree + "\nauthor A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n\n\xff\xfe\n\n\n"),
	} {
		c, err := Parse(in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		out := c.Bytes()
		// (a commit that has no blank line is written with one: Git always does)
		want := in
		if name == "no blank" {
			want = append(append([]byte(nil), in...), '\n')
		}
		if !bytes.Equal(out, want) {
			t.Errorf("%s: wrote\n%q\nfor\n%q", name, out, want)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for name, in := range map[string]string{
		"empty":              "",
		"no tree":            "author A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n\nm",
		"short tree":         "tree abc\nauthor A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n\nm",
		"upper case tree":    "tree " + strings.ToUpper(tree) + "\nauthor A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n\nm",
		"two trees":          "tree " + tree + "\ntree " + tree + "\nauthor A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n\nm",
		"no author":          "tree " + tree + "\ncommitter A <a@b> 1 +0000\n\nm",
		"no committer":       "tree " + tree + "\nauthor A <a@b> 1 +0000\n\nm",
		"committer first":    "tree " + tree + "\ncommitter A <a@b> 1 +0000\nauthor A <a@b> 1 +0000\n\nm",
		"parent after":       "tree " + tree + "\nauthor A <a@b> 1 +0000\nparent " + p1 + "\ncommitter A <a@b> 1 +0000\n\nm",
		"bad parent":         "tree " + tree + "\nparent xyz\nauthor A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n\nm",
		"continuation first": " x\ntree " + tree + "\n",
		"nul":                "tree " + tree + "\nauthor A <a@b> 1 +0000\ncommitter A <a@b> 1 +0000\n\nm\x00",
		"no newline":         "tree " + tree,
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Parse(bytes.Repeat([]byte("a"), MaxBytes+1)); err == nil {
		t.Error("an over-long commit was accepted")
	}
}

func TestRewrittenKeepsTheAuthorAndMessageAndDropsTheSignature(t *testing.T) {
	c, err := Parse(raw("encoding UTF-8\ngpgsig -----BEGIN PGP SIGNATURE-----\n x\n -----END PGP SIGNATURE-----\nmergetag object " + p2 + "\n type commit\n"))
	if err != nil {
		t.Fatal(err)
	}
	id := Identity{Name: "Me", Email: "me@example.org"}
	n := c.Rewritten([]string{p2}, id, 1800000000)
	if got := n.Get("author"); got != "Ada Lovelace <ada@example.org> 1700000000 +0100" {
		t.Errorf("author: %q", got)
	}
	if got := n.Get("committer"); got != "Me <me@example.org> 1800000000 +0000" {
		t.Errorf("committer: %q", got)
	}
	if ps := n.Parents(); len(ps) != 1 || ps[0] != p2 {
		t.Errorf("parents: %v", ps)
	}
	if n.Has("gpgsig") || !n.Has("encoding") || !n.Has("mergetag") {
		t.Errorf("headers: %+v", n.Headers)
	}
	if !bytes.Equal(n.Message, c.Message) || n.Tree() != tree {
		t.Error("message or tree changed")
	}
	// The result parses again, and the order is Git's.
	if _, err := Parse(n.Bytes()); err != nil {
		t.Errorf("rewritten commit does not parse: %v", err)
	}
	keys := []string{}
	for _, h := range n.Headers {
		keys = append(keys, h.Key)
	}
	if strings.Join(keys, " ") != "tree parent author committer encoding mergetag" {
		t.Errorf("order: %v", keys)
	}
}

func TestWithSignatureWritesAContinuedHeader(t *testing.T) {
	c, _ := Parse(raw(""))
	sig := "-----BEGIN SSH SIGNATURE-----\nAAAA\nBBBB\n-----END SSH SIGNATURE-----\n"
	s, err := c.WithSignature([]byte(sig))
	if err != nil {
		t.Fatal(err)
	}
	b := string(s.Bytes())
	if !strings.Contains(b, "gpgsig -----BEGIN SSH SIGNATURE-----\n AAAA\n BBBB\n -----END SSH SIGNATURE-----\n\nSubject line") {
		t.Errorf("%q", b)
	}
	if _, err := Parse(s.Bytes()); err != nil {
		t.Error(err)
	}
	if _, err := s.WithSignature([]byte(sig)); err == nil {
		t.Error("a commit that is signed was signed again")
	}
	for _, bad := range []string{"", "x", "-----BEGIN SSH SIGNATURE-----\n\nAAAA\n-----END SSH SIGNATURE-----\n", "-----BEGIN PGP SIGNATURE-----\nA\n-----END PGP SIGNATURE-----\n"} {
		if _, err := c.WithSignature([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestCheckForSigning(t *testing.T) {
	id := Identity{Name: "Me", Email: "me@example.org"}
	ok := []byte("tree " + tree + "\nauthor Ada <a@b> 1 +0000\ncommitter Me <me@example.org> 1800000000 +0000\n\nm")
	trees := map[string]bool{tree: true}
	if err := CheckForSigning(ok, trees, id); err != nil {
		t.Fatalf("a good commit: %v", err)
	}
	for name, data := range map[string]string{
		"another tree":      strings.Replace(string(ok), tree, p1, 1),
		"another committer": strings.Replace(string(ok), "Me <me@example.org>", "You <you@example.org>", 1),
		"a longer name":     strings.Replace(string(ok), "Me <me@example.org>", "Me Too <me@example.org>", 1),
		"a bad date":        strings.Replace(string(ok), "1800000000 +0000", "tomorrow", 1),
		"signed":            strings.Replace(string(ok), "\n\nm", "\ngpgsig x\n\nm", 1),
		"not a commit":      "hello",
		"empty":             "",
	} {
		if err := CheckForSigning([]byte(data), trees, id); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := CheckForSigning(ok, map[string]bool{}, id); err == nil {
		t.Error("no tree was shown, and a commit was accepted")
	}
}

func TestValidIdentity(t *testing.T) {
	if why := ValidIdentity(Identity{Name: "Ada L", Email: "ada@example.org"}); why != "" {
		t.Error(why)
	}
	for _, i := range []Identity{{"", "a@b"}, {"A", ""}, {"A<", "a@b"}, {"A", "a@b>"}, {"A\n", "a@b"}, {" A", "a@b"}, {"A", "nobody"}, {strings.Repeat("a", 101), "a@b"}} {
		if ValidIdentity(i) == "" {
			t.Errorf("%+v was accepted", i)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add(raw(""))
	f.Add(raw("gpgsig a\n b\n"))
	f.Add([]byte("tree " + tree + "\nauthor a\ncommitter b\n\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		c, err := Parse(in)
		if err != nil {
			return
		}
		// What parses is written back so that it parses to the same.
		again, err := Parse(c.Bytes())
		if err != nil {
			t.Fatalf("what was written does not parse: %v\n%q", err, c.Bytes())
		}
		if !bytes.Equal(again.Bytes(), c.Bytes()) {
			t.Fatalf("not stable:\n%q\n%q", c.Bytes(), again.Bytes())
		}
		_ = c.Rewritten(c.Parents(), Identity{"A", "a@b"}, 1).Bytes()
	})
}
