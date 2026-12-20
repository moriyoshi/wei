package sshagent

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // known_hosts hashed names
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func genKey(t *testing.T) (line, fp string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, _ := ssh.NewPublicKey(pub)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(pk.Marshal()), Fingerprint(pk.Marshal())
}

func hashedName(name string) string {
	salt := []byte("0123456789abcdefghij")
	m := hmac.New(sha1.New, salt)
	m.Write([]byte(name))
	return "|1|" + base64.StdEncoding.EncodeToString(salt) + "|" + base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func TestKnownHostsLookup(t *testing.T) {
	k1, f1 := genKey(t)
	k2, f2 := genKey(t)
	k3, f3 := genKey(t)
	k4, f4 := genKey(t)
	k5, _ := genKey(t)
	file := filepath.Join(t.TempDir(), "known_hosts")
	content := strings.Join([]string{
		"# a comment",
		"github.com,140.82.0.1 " + k1,
		"*.internal.example,!bad.internal.example " + k2,
		hashedName("hashed.example") + " " + k3,
		"revoked.example " + k4,
		"@revoked revoked.example " + k4,
		"@cert-authority *.ca.example " + k5,
		"not a valid line",
		"",
	}, "\n")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	kh := KnownHosts{Files: []string{filepath.Join(t.TempDir(), "missing"), file}}
	for name, want := range map[string][]string{
		"github.com":              {f1},
		"GitHub.com":              {f1},
		"140.82.0.1":              {f1},
		"a.internal.example":      {f2},
		"bad.internal.example":    nil,
		"hashed.example":          {f3},
		"revoked.example":         nil,
		"x.ca.example":            nil, // a CA line says nothing about a host key
		"unknown.example":         nil,
		"hashed.example.evil.org": nil,
	} {
		got, err := kh.Lookup(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("Lookup(%s) = %v, want %v", name, got, want)
		}
	}
	_ = f4
}

func TestParseHostEntry(t *testing.T) {
	k1, f1 := genKey(t)
	file := filepath.Join(t.TempDir(), "kh")
	if err := os.WriteFile(file, []byte("github.com "+k1+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	kh := KnownHosts{Files: []string{file}}
	e, err := ParseHostEntry("github.com", kh)
	if err != nil || len(e.Fingerprints) != 1 || e.Fingerprints[0] != f1 {
		t.Fatalf("bare name = %+v, %v", e, err)
	}
	e, err = ParseHostEntry("a.example,b.example "+f1, kh)
	if err != nil || len(e.Names) != 2 || e.Fingerprints[0] != f1 {
		t.Fatalf("name and fingerprint = %+v, %v", e, err)
	}
	e, err = ParseHostEntry("c.example "+k1, kh)
	if err != nil || e.Fingerprints[0] != f1 {
		t.Fatalf("name and key = %+v, %v", e, err)
	}
	for _, bad := range []string{
		"",
		"nowhere.example",                    // no key known
		"*.example",                          // a pattern needs a key
		"h.example SHA256:short",             // not a fingerprint
		"h.example ssh-rsa " + k1[12:],       // the key is not an rsa key
		"h.example ssh-ed25519 !!!notbase64", // not base64
		"bad name SHA256:" + strings.Repeat("A", 43) + " x y", // too many fields
		"un/safe " + f1,
		strings.Repeat("a", 300) + " " + f1,
	} {
		if _, err := ParseHostEntry(bad, kh); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		p, s string
		want bool
	}{
		{"*", "", true}, {"*.example", "a.example", true}, {"*.example", ".example", true}, {"a?c", "abc", true}, {"a?c", "ac", false},
		{"a*b*c", "aXXbYYc", true}, {"a*b*c", "aXXbYY", false}, {"abc", "abcd", false}, {"**", "x", true}, {"", "", true}, {"", "a", false},
		{"*a", "ba", true}, {"*a", "bab", false},
	} {
		if got := glob(c.p, c.s); got != c.want {
			t.Errorf("glob(%q, %q) = %v, want %v", c.p, c.s, got, c.want)
		}
	}
}

func TestGlobIsNotExponential(t *testing.T) {
	// A file's pattern with many stars against a long name must end quickly.
	k, _ := genKey(t)
	file := filepath.Join(t.TempDir(), "kh")
	pat := strings.Repeat("a*", 30) + "b"
	if err := os.WriteFile(file, []byte(pat+" "+k+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := (KnownHosts{Files: []string{file}}).Lookup(strings.Repeat("a", 200)); err != nil || len(got) != 0 {
		t.Errorf("= %v, %v", got, err)
	}
}
