// Package sshsig reads and checks the SSH signature format (OpenSSH's PROTOCOL.sshsig: what `ssh-keygen -Y sign` writes and `ssh-keygen -Y verify`
// reads) for the signatures of third-party plugin packages (.agents/docs/design/third-party-plugins.md, "Install sources, integrity and authenticity").
//
// A signature is a stranger's data: the parser has a size limit, accepts one exact layout and refuses everything else naming what is wrong, and
// verification accepts one key type (Ed25519) and two hash algorithms (sha256, sha512), in the namespace the caller asks for. The package imports
// nothing of the daemon: the command line uses it too.
package sshsig

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Magic starts a signature's binary form and the data that is signed.
const Magic = "SSHSIG"

// Version is the only version of the format.
const Version = 1

// MaxBytes bounds a signature's text or binary form. An Ed25519 signature is about 300 bytes.
const MaxBytes = 8 << 10

// MaxNamespace bounds the namespace the envelope says.
const MaxNamespace = 64

// The hash algorithms of the format that are accepted.
const (
	HashSHA256 = "sha256"
	HashSHA512 = "sha512"
)

const (
	armorBegin = "-----BEGIN SSH SIGNATURE-----"
	armorEnd   = "-----END SSH SIGNATURE-----"
)

// Error is a signature that is refused, saying what is wrong with it.
type Error struct{ Reason string }

func (e *Error) Error() string { return e.Reason }

func bad(format string, a ...any) error { return &Error{Reason: fmt.Sprintf(format, a...)} }

// Envelope is a parsed signature: who signed, in which namespace, over which hash of the message, and the signature itself. Nothing in it is
// checked yet (Verify checks it).
type Envelope struct {
	Key       ssh.PublicKey
	Namespace string
	HashAlg   string
	Sig       *ssh.Signature
}

// Fingerprint is the key's SHA-256 fingerprint as OpenSSH writes it ("SHA256:...").
func Fingerprint(k ssh.PublicKey) string { return ssh.FingerprintSHA256(k) }

// KeyID is the SHA-256 of the key's wire form, in hexadecimal: a stable name for a key that is fit for a path.
func KeyID(k ssh.PublicKey) string {
	sum := sha256.Sum256(k.Marshal())
	return fmt.Sprintf("%x", sum[:])
}

// Parse reads a signature in the armored form that `ssh-keygen -Y sign` writes, or in the binary form (which starts with SSHSIG). It never
// verifies.
func Parse(b []byte) (*Envelope, error) {
	if len(b) > MaxBytes {
		return nil, bad("is longer than %d bytes, which no signature is", MaxBytes)
	}
	raw := b
	if !bytes.HasPrefix(b, []byte(Magic)) {
		var err error
		if raw, err = unarmor(b); err != nil {
			return nil, err
		}
	}
	return parseBinary(raw)
}

func unarmor(b []byte) ([]byte, error) {
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	text = strings.TrimSpace(text)
	lines := strings.Split(text, "\n")
	if len(lines) < 3 || lines[0] != armorBegin || lines[len(lines)-1] != armorEnd {
		return nil, bad("is not an SSH signature (it should begin with %q and end with %q)", armorBegin, armorEnd)
	}
	var body strings.Builder
	for _, l := range lines[1 : len(lines)-1] {
		l = strings.TrimSpace(l)
		if l == "" || len(l) > 80 {
			return nil, bad("has a line that is empty or too long between its first and last line")
		}
		body.WriteString(l)
	}
	raw, err := base64.StdEncoding.DecodeString(body.String())
	if err != nil {
		return nil, bad("is not base64 text: %v", err)
	}
	return raw, nil
}

// reader takes the SSH wire types of a signature, with every length checked.
type reader struct{ b []byte }

func (r *reader) u32() (uint32, bool) {
	if len(r.b) < 4 {
		return 0, false
	}
	v := uint32(r.b[0])<<24 | uint32(r.b[1])<<16 | uint32(r.b[2])<<8 | uint32(r.b[3])
	r.b = r.b[4:]
	return v, true
}

func (r *reader) str() ([]byte, bool) {
	n, ok := r.u32()
	if !ok || uint64(n) > uint64(len(r.b)) {
		return nil, false
	}
	s := r.b[:n]
	r.b = r.b[n:]
	return s, true
}

func parseBinary(raw []byte) (*Envelope, error) {
	if len(raw) < len(Magic) || string(raw[:len(Magic)]) != Magic {
		return nil, bad("does not begin with %s", Magic)
	}
	r := &reader{b: raw[len(Magic):]}
	v, ok := r.u32()
	if !ok {
		return nil, bad("is cut short before its version")
	}
	if v != Version {
		return nil, bad("has version %d, and only version %d is understood", v, Version)
	}
	keyBlob, ok := r.str()
	if !ok {
		return nil, bad("is cut short in its public key")
	}
	ns, ok := r.str()
	if !ok {
		return nil, bad("is cut short in its namespace")
	}
	reserved, ok := r.str()
	if !ok {
		return nil, bad("is cut short before its hash algorithm")
	}
	hash, ok := r.str()
	if !ok {
		return nil, bad("is cut short in its hash algorithm")
	}
	sigBlob, ok := r.str()
	if !ok {
		return nil, bad("is cut short in its signature")
	}
	if len(r.b) != 0 {
		return nil, bad("has %d bytes after its signature", len(r.b))
	}
	if len(reserved) != 0 {
		return nil, bad("has a reserved field that is not empty")
	}
	if len(ns) == 0 || len(ns) > MaxNamespace || !printable(ns) {
		return nil, bad("has a namespace that is empty, longer than %d bytes or not printable text", MaxNamespace)
	}
	key, err := ssh.ParsePublicKey(keyBlob)
	if err != nil {
		return nil, bad("has a public key that is not understood: %v", err)
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(sigBlob, &sig); err != nil {
		return nil, bad("has a signature that is not understood: %v", err)
	}
	return &Envelope{Key: key, Namespace: string(ns), HashAlg: string(hash), Sig: &sig}, nil
}

func printable(b []byte) bool {
	for _, c := range b {
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

// signedData is what the signature is made over: the preamble, the namespace, the reserved field, the hash algorithm and the hash of the message.
func signedData(namespace, hashAlg string, msg []byte) ([]byte, error) {
	var sum []byte
	switch hashAlg {
	case HashSHA256:
		h := sha256.Sum256(msg)
		sum = h[:]
	case HashSHA512:
		h := sha512.Sum512(msg)
		sum = h[:]
	default:
		return nil, bad("uses the hash algorithm %q, and only sha256 and sha512 are accepted", hashAlg)
	}
	var out []byte
	out = append(out, Magic...)
	for _, s := range [][]byte{[]byte(namespace), nil, []byte(hashAlg), sum} {
		out = append(out, byte(len(s)>>24), byte(len(s)>>16), byte(len(s)>>8), byte(len(s)))
		out = append(out, s...)
	}
	return out, nil
}

// Verify checks that the envelope is a signature of msg, made in namespace, by an Ed25519 key. It refuses another namespace (a signature made for
// another purpose, such as git commits or files, must not pass as a plugin's), another key type, another hash algorithm and a signature that does not
// verify, each saying which.
func (e *Envelope) Verify(namespace string, msg []byte) error {
	if e.Namespace != namespace {
		return bad("was made in the namespace %q, and a plugin package's is %q", clip(e.Namespace), namespace)
	}
	if e.Key.Type() != ssh.KeyAlgoED25519 {
		return bad("is made by a key of type %s, and only %s is accepted", clip(e.Key.Type()), ssh.KeyAlgoED25519)
	}
	if e.Sig == nil || e.Sig.Format != ssh.KeyAlgoED25519 {
		return bad("has a signature format that is not %s", ssh.KeyAlgoED25519)
	}
	data, err := signedData(e.Namespace, e.HashAlg, msg)
	if err != nil {
		return err
	}
	if err := e.Key.Verify(data, e.Sig); err != nil {
		return bad("does not verify: it was not made by its key over these bytes")
	}
	return nil
}

func clip(s string) string {
	if len(s) > 40 {
		s = s[:40] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return '?'
		}
		return r
	}, s)
}

// Sign makes a signature of msg in the armored form, as `ssh-keygen -Y sign -n namespace` does (hashAlg is sha256 or sha512). It is how the tests of
// the verifier and the end-to-end scenarios make signed packages; a publisher uses ssh-keygen.
func Sign(s ssh.Signer, namespace, hashAlg string, msg []byte) ([]byte, error) {
	if namespace == "" {
		return nil, errors.New("sshsig: the namespace is empty")
	}
	data, err := signedData(namespace, hashAlg, msg)
	if err != nil {
		return nil, err
	}
	sig, err := s.Sign(rand.Reader, data)
	if err != nil {
		return nil, err
	}
	var out []byte
	out = append(out, Magic...)
	out = append(out, 0, 0, 0, Version)
	for _, f := range [][]byte{s.PublicKey().Marshal(), []byte(namespace), nil, []byte(hashAlg), ssh.Marshal(sig)} {
		out = append(out, byte(len(f)>>24), byte(len(f)>>16), byte(len(f)>>8), byte(len(f)))
		out = append(out, f...)
	}
	return Armor(out), nil
}

// Armor is the text form of a binary signature: base64 in lines of 70 characters between the markers.
func Armor(raw []byte) []byte {
	enc := base64.StdEncoding.EncodeToString(raw)
	var b strings.Builder
	b.WriteString(armorBegin + "\n")
	for len(enc) > 70 {
		b.WriteString(enc[:70] + "\n")
		enc = enc[70:]
	}
	b.WriteString(enc + "\n" + armorEnd + "\n")
	return []byte(b.String())
}

// MaxKeyLine bounds a public key's line (a key file of OpenSSH has one line).
const MaxKeyLine = 2048

// MaxComment bounds the comment kept with a key.
const MaxComment = 80

// ParseKey reads one public key written as an OpenSSH `authorized_keys` or `.pub` line: `ssh-ed25519 AAAA... comment`. Options before the key (a
// `command=` that would mean something to sshd) are refused, not skipped, and so are other key types, a second line and anything that is not text.
// The returned comment is the line's own comment, cleaned and cut.
func ParseKey(text string) (key ssh.PublicKey, comment string, err error) {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if text == "" {
		return nil, "", bad("is empty")
	}
	if len(text) > MaxKeyLine {
		return nil, "", bad("is longer than %d bytes", MaxKeyLine)
	}
	if strings.ContainsAny(text, "\n\r\x00") {
		return nil, "", bad("has more than one line: give one public key")
	}
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return nil, "", bad("is not a public key line (it is `ssh-ed25519 AAAA... comment`)")
	}
	if fields[0] != ssh.KeyAlgoED25519 {
		return nil, "", bad("is not an %s key (its first word is %q): only Ed25519 keys sign packages", ssh.KeyAlgoED25519, clip(fields[0]))
	}
	blob, derr := base64.StdEncoding.DecodeString(fields[1])
	if derr != nil {
		return nil, "", bad("has a key that is not base64 text")
	}
	key, err = ssh.ParsePublicKey(blob)
	if err != nil {
		return nil, "", bad("has a key that is not understood: %v", err)
	}
	if key.Type() != ssh.KeyAlgoED25519 {
		return nil, "", bad("is not an %s key", ssh.KeyAlgoED25519)
	}
	if len(fields) > 2 {
		comment = clean(strings.Join(fields[2:], " "))
	}
	return key, comment, nil
}

func clean(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.ToValidUTF8(s, "") {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || (r >= 0x200b && r <= 0x200f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2060 && r <= 0x206f) || r == 0xfeff || (r >= 0xe000 && r <= 0xf8ff) {
			continue
		}
		if n++; n > MaxComment {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// AuthorizedKey is the one-line form of a key without a comment, as it is stored: `ssh-ed25519 AAAA...`.
func AuthorizedKey(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}
