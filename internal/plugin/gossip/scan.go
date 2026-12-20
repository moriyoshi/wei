package gossip

import (
	"bytes"
	"path"
	"regexp"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// What looks like a secret in a push (.agents/docs/design/gossip.md, "Upstream remotes and their policies": the secret flags apply to every push and turn an
// `allow` into an `ask`, so nothing flagged ever goes out unseen). A flag names the file and the kind, never the text that matched: the card is shown to a person
// and kept in a log. The patterns are the common ones (key headers, the prefixes of the big hosts' tokens); a scan finds likely secrets, it does not prove there are none.

// Kinds of a flag.
const (
	FlagPrivateKey = "private-key"
	FlagToken      = "token"
	FlagSecretFile = "secret-file"
)

var (
	privateKeyRe = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----`)
	tokenRes     = []*regexp.Regexp{
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{50,}\b`),
		regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`),
		regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`),
		regexp.MustCompile(`\bsk_live_[A-Za-z0-9]{20,}\b`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
		regexp.MustCompile(`\bsk-(?:ant-)?[A-Za-z0-9_-]{32,}\b`),
		// an Authorization header or a password assignment with a long value, as a config file or a script has them
		regexp.MustCompile(`(?i)\b(?:authorization:\s*(?:bearer|basic)\s+|(?:password|passwd|secret|api[_-]?key|token)\s*[=:]\s*["']?)[A-Za-z0-9+/=_.-]{24,}`),
	}
)

// secretFileNames are names (a whole base name) and suffixes of files that hold secrets by their kind.
var (
	secretBaseNames = map[string]bool{".env": true, ".netrc": true, ".npmrc": true, ".pypirc": true, ".git-credentials": true, "id_rsa": true, "id_dsa": true,
		"id_ecdsa": true, "id_ed25519": true, "credentials": true, "secrets.yml": true, "secrets.yaml": true, "secrets.json": true, ".htpasswd": true}
	secretSuffixes = []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".ppk", ".kdbx"}
)

// SecretFileName says whether a path's base name is one that holds secrets by its kind (`.env`, `id_ed25519`, `*.pem`). `.env.example` and the like are not.
func SecretFileName(p string) bool {
	b := strings.ToLower(path.Base(p))
	if secretBaseNames[b] {
		return true
	}
	if strings.HasPrefix(b, ".env.") && !strings.HasSuffix(b, ".example") && !strings.HasSuffix(b, ".sample") && !strings.HasSuffix(b, ".template") {
		return true
	}
	for _, s := range secretSuffixes {
		if strings.HasSuffix(b, s) && len(b) > len(s) {
			return true
		}
	}
	return false
}

// ScanContent says what kinds of secret the text of a file or a message holds (each kind once). A file with a NUL in its first 8 KiB is binary and is not read.
func ScanContent(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	head := data
	if len(head) > 8<<10 {
		head = head[:8<<10]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return nil
	}
	var kinds []string
	if privateKeyRe.Match(data) {
		kinds = append(kinds, FlagPrivateKey)
	}
	for _, re := range tokenRes {
		if re.Match(data) {
			kinds = append(kinds, FlagToken)
			break
		}
	}
	return kinds
}

// flagSet collects the flags of a push: one for each file and kind, at most api.MaxGossipPushFlags, and says that there were more.
type flagSet struct {
	flags []api.GossipPushFlag
	seen  map[string]bool
	extra bool
}

func (f *flagSet) add(file, kind string) {
	k := kind + "\x00" + file
	if f.seen[k] {
		return
	}
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	f.seen[k] = true
	if len(f.flags) >= api.MaxGossipPushFlags {
		f.extra = true
		return
	}
	f.flags = append(f.flags, api.GossipPushFlag{File: CleanText(file, 120), Kind: kind})
}
