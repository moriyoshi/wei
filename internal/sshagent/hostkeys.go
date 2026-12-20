package sshagent

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // known_hosts hashed names are HMAC-SHA1; that is the file format, not our choice
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
)

// knownHost is one line of a known_hosts file that names a host key.
type knownHost struct {
	patterns []string // as written, lower case; "!x" negates
	salt     []byte   // a hashed name: the salt, and hash holds the HMAC of the name
	hash     []byte
	revoked  bool
	fp       string
}

// parseKnownHosts reads a known_hosts file. Lines it can't use (comments, @cert-authority lines, keys of a kind it does not know) are
// skipped: a line that names no key it can parse names no host.
func parseKnownHosts(r io.Reader) ([]knownHost, error) {
	var out []knownHost
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Fields(line)
		marker := ""
		if strings.HasPrefix(f[0], "@") {
			marker, f = f[0], f[1:]
		}
		if marker == "@cert-authority" || len(f) < 3 {
			continue
		}
		kh := knownHost{revoked: marker == "@revoked"}
		if marker != "" && marker != "@revoked" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(f[2])
		if err != nil {
			continue
		}
		pk, err := ssh.ParsePublicKey(raw)
		if err != nil {
			continue
		}
		kh.fp = Fingerprint(pk.Marshal())
		if strings.HasPrefix(f[0], "|1|") {
			parts := strings.Split(f[0], "|") // "", "1", salt, hash
			if len(parts) != 4 {
				continue
			}
			salt, e1 := base64.StdEncoding.DecodeString(parts[2])
			hash, e2 := base64.StdEncoding.DecodeString(parts[3])
			if e1 != nil || e2 != nil {
				continue
			}
			kh.salt, kh.hash = salt, hash
		} else {
			kh.patterns = strings.Split(strings.ToLower(f[0]), ",")
		}
		out = append(out, kh)
	}
	return out, sc.Err()
}

// matches reports whether the line names host (a bare name, lower case).
func (k knownHost) matches(host string) bool {
	if k.hash != nil {
		m := hmac.New(sha1.New, k.salt)
		m.Write([]byte(host))
		return hmac.Equal(m.Sum(nil), k.hash)
	}
	hit := false
	for _, p := range k.patterns {
		neg := strings.HasPrefix(p, "!")
		p = strings.TrimPrefix(p, "!")
		if glob(p, host) {
			if neg {
				return false
			}
			hit = true
		}
	}
	return hit
}

// KnownHosts is a set of known_hosts files that bare names are resolved in.
type KnownHosts struct {
	Files []string
}

// Lookup returns the fingerprints that the files give a name, without those of @revoked lines. Files that don't exist are skipped;
// one that can't be read is an error.
func (k KnownHosts) Lookup(name string) ([]string, error) {
	name = strings.ToLower(name)
	var fps, revoked []string
	for _, f := range k.Files {
		fh, err := os.Open(f)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		lines, err := parseKnownHosts(io.LimitReader(fh, 8<<20))
		fh.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		for _, l := range lines {
			if !l.matches(name) {
				continue
			}
			if l.revoked {
				revoked = append(revoked, l.fp)
			} else {
				fps = append(fps, l.fp)
			}
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, fp := range fps {
		if seen[fp] || contains(revoked, fp) {
			continue
		}
		seen[fp] = true
		out = append(out, fp)
	}
	return out, nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// HostEntry is a resolved entry of `hosts`: the names a person gave it and the keys (by fingerprint) that count as those hosts.
type HostEntry struct {
	Names        []string `json:"names"`
	Fingerprints []string `json:"fingerprints"`
}

// validName reports whether s is acceptable as a name in an entry: the characters of a host name or address, and the wildcards of
// known_hosts patterns.
func validHostName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '-', c == '_', c == '*', c == '?', c == ':':
		default:
			return false
		}
	}
	return true
}

// ParseHostEntry turns one line of `hosts` into an entry. A bare name is looked up in kh. The error names what is wrong in the
// line; an entry that resolves to no key is an error as well (the caller decides whether that is a refusal or a problem).
func ParseHostEntry(line string, kh KnownHosts) (HostEntry, error) {
	f := strings.Fields(line)
	if len(f) == 0 || len(f) > 4 {
		return HostEntry{}, fmt.Errorf("%q is not a host entry: write a name, `name SHA256:...` or `name key-type base64-key`", line)
	}
	var e HostEntry
	for _, n := range strings.Split(strings.ToLower(f[0]), ",") {
		if !validHostName(n) {
			return HostEntry{}, fmt.Errorf("%q is not a host name", n)
		}
		e.Names = append(e.Names, n)
	}
	if len(e.Names) > 16 {
		return HostEntry{}, fmt.Errorf("at most 16 names in an entry")
	}
	switch len(f) {
	case 1:
		for _, n := range e.Names {
			if strings.ContainsAny(n, "*?") {
				return HostEntry{}, fmt.Errorf("%q: a pattern needs a key (`%s SHA256:...`)", n, n)
			}
			fps, err := kh.Lookup(n)
			if err != nil {
				return HostEntry{}, err
			}
			for _, fp := range fps {
				if !contains(e.Fingerprints, fp) {
					e.Fingerprints = append(e.Fingerprints, fp)
				}
			}
		}
		if len(e.Fingerprints) == 0 {
			return HostEntry{}, fmt.Errorf("no host key is known for %s: give one (`%s SHA256:...`) or add the host to a known_hosts file", strings.Join(e.Names, ","), e.Names[0])
		}
	case 2:
		if !ValidFingerprint(f[1]) {
			return HostEntry{}, fmt.Errorf("%q is not a SHA256 fingerprint (SHA256: and 43 characters, as ssh-keygen -l prints it)", f[1])
		}
		e.Fingerprints = []string{f[1]}
	default:
		raw, err := base64.StdEncoding.DecodeString(f[2])
		if err != nil {
			return HostEntry{}, fmt.Errorf("the key is not base64")
		}
		pk, err := ssh.ParsePublicKey(raw)
		if err != nil {
			return HostEntry{}, fmt.Errorf("the key can't be read: %v", err)
		}
		if pk.Type() != f[1] {
			return HostEntry{}, fmt.Errorf("the key is %s, not %s", pk.Type(), f[1])
		}
		e.Fingerprints = []string{Fingerprint(pk.Marshal())}
	}
	return e, nil
}

// glob matches s against a pattern with `*` (any run, including none) and `?` (one character), as known_hosts does. It takes time
// proportional to len(p)*len(s) at most: a pattern is the file's and a name is the machine's, and neither may make it slow.
func glob(p, s string) bool {
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(s) {
		switch {
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, si
			pi++
		case pi < len(p) && (p[pi] == '?' || p[pi] == s[si]):
			pi++
			si++
		case star >= 0:
			pi = star + 1
			mark++
			si = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}
