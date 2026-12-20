package gossip

import (
	"strings"
	"testing"
)

func TestScanContentFindsKeysAndTokensAndNothingElse(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"rsa key":        {"x\n-----BEGIN RSA PRIVATE KEY-----\nabc\n", []string{FlagPrivateKey}},
		"openssh key":    {"-----BEGIN OPENSSH PRIVATE KEY-----", []string{FlagPrivateKey}},
		"plain key":      {"-----BEGIN PRIVATE KEY-----", []string{FlagPrivateKey}},
		"pgp key":        {"-----BEGIN PGP PRIVATE KEY BLOCK-----", []string{FlagPrivateKey}},
		"a public key":   {"-----BEGIN PUBLIC KEY-----\nabc\n-----END PUBLIC KEY-----", nil},
		"a certificate":  {"-----BEGIN CERTIFICATE-----", nil},
		"github token":   {"export T=ghp_" + strings.Repeat("a1", 18), []string{FlagToken}},
		"aws key id":     {"AKIAABCDEFGHIJKLMNOP", []string{FlagToken}},
		"gitlab token":   {"glpat-" + strings.Repeat("x", 20), []string{FlagToken}},
		"slack token":    {"xoxb-1234567890-abcdef", []string{FlagToken}},
		"auth header":    {"Authorization: Bearer " + strings.Repeat("z", 30), []string{FlagToken}},
		"password value": {`password = "` + strings.Repeat("Q", 26) + `"`, []string{FlagToken}},
		"both":           {"-----BEGIN EC PRIVATE KEY-----\nghp_" + strings.Repeat("b", 36), []string{FlagPrivateKey, FlagToken}},
		"prose":          {"This sentence talks about a password and a token and a key.", nil},
		"a short value":  {"password = hunter2", nil},
		"empty":          {"", nil},
		"binary":         {"-----BEGIN RSA PRIVATE KEY-----\x00", nil},
	} {
		got := strings.Join(ScanContent([]byte(c.text)), ",")
		if got != strings.Join(c.want, ",") {
			t.Errorf("%s: %q, want %v", name, got, c.want)
		}
	}
}

func TestSecretFileName(t *testing.T) {
	for p, want := range map[string]bool{
		".env": true, "app/.env": true, ".env.production": true, ".env.example": false, "id_rsa": true, "home/.ssh/id_ed25519": true, "id_ed25519.pub": false,
		"certs/server.pem": true, "a.key": true, ".key": false, "README.md": false, "src/keys.go": false, ".npmrc": true, "creds/credentials": true, "x/.git-credentials": true,
		"backup.kdbx": true,
	} {
		if got := SecretFileName(p); got != want {
			t.Errorf("%s: %v", p, got)
		}
	}
}

func TestAFlagNamesTheFileAndNeverTheText(t *testing.T) {
	var f flagSet
	f.add("a.txt", FlagToken)
	f.add("a.txt", FlagToken)
	f.add("a.txt", FlagPrivateKey)
	if len(f.flags) != 2 {
		t.Fatalf("%+v", f.flags)
	}
	for i := 0; i < 40; i++ {
		f.add(strings.Repeat("f", i+1), FlagSecretFile)
	}
	if len(f.flags) != 20 || !f.extra {
		t.Errorf("%d flags, extra %v", len(f.flags), f.extra)
	}
}

func FuzzScanContent(f *testing.F) {
	f.Add([]byte("-----BEGIN RSA PRIVATE KEY-----"))
	f.Add([]byte("ghp_" + strings.Repeat("a", 40)))
	f.Fuzz(func(t *testing.T, b []byte) { _ = ScanContent(b) })
}
