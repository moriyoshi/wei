// Package sshagent is the daemon's side of ssh-agent forwarding into machines (docs/ssh-agent.md,
// .agents/docs/design/ssh-agent.md): it speaks the agent protocol to a machine's programs through the guest agent's mux, applies
// a machine's policy to what they ask, has a person decide the signatures that need it, and only then talks to the real agent.
package sshagent

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/ssh"
)

// Message types of the agent protocol (draft-miller-ssh-agent) that matter here.
const (
	msgFailure           byte = 5
	msgSuccess           byte = 6
	msgRequestIdentities byte = 11
	msgIdentitiesAnswer  byte = 12
	msgSignRequest       byte = 13
	msgSignResponse      byte = 14
	msgExtension         byte = 27
	msgExtensionFailure  byte = 28
)

// Signature flags of a sign request.
const (
	flagRSASHA256 uint32 = 2
	flagRSASHA512 uint32 = 4
)

// ExtSessionBind is the one extension that is served; ExtQuery lists them.
const (
	ExtSessionBind = "session-bind@openssh.com"
	ExtQuery       = "query"
)

// Limits. A request is small: the biggest is a signature over a few hundred bytes. The answer of a real agent can hold
// many identities.
const (
	// MaxRequest bounds a message from a machine.
	MaxRequest = 64 << 10
	// MaxAnswer bounds a message from the upstream agent.
	MaxAnswer = 1 << 20
	// MaxIdentities bounds the keys that are listed to a machine.
	MaxIdentities = 256
	// MaxBinds is how many session binds one connection keeps (OpenSSH's agent keeps 16).
	MaxBinds = 16
)

// Errors of the parsers.
var (
	ErrTooLong   = errors.New("sshagent: message too long")
	ErrMalformed = errors.New("sshagent: malformed message")
)

// ReadMessage reads one message and returns its body, the type byte first. A length above max is refused before anything is
// allocated; an empty message is malformed.
func ReadMessage(r io.Reader, max int) ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[:])
	if n == 0 {
		return nil, fmt.Errorf("%w: length 0", ErrMalformed)
	}
	if int64(n) > int64(max) {
		return nil, fmt.Errorf("%w: %d bytes", ErrTooLong, n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return b, nil
}

// WriteMessage writes body (type byte first) with its length, in one write.
func WriteMessage(w io.Writer, body []byte) error {
	b := make([]byte, 4+len(body))
	binary.BigEndian.PutUint32(b, uint32(len(body)))
	copy(b[4:], body)
	_, err := w.Write(b)
	return err
}

// rd reads the fields of a message body.
type rd struct {
	b   []byte
	bad bool
}

func (r *rd) byte() byte {
	if len(r.b) < 1 {
		r.bad = true
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

func (r *rd) u32() uint32 {
	if len(r.b) < 4 {
		r.bad = true
		r.b = nil
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *rd) str() []byte {
	n := r.u32()
	if r.bad || uint64(n) > uint64(len(r.b)) {
		r.bad = true
		r.b = nil
		return nil
	}
	v := r.b[:n:n]
	r.b = r.b[n:]
	return v
}

func (r *rd) done() bool { return !r.bad && len(r.b) == 0 }

// wr builds a message body.
type wr struct{ b []byte }

func (w *wr) byte(v byte) *wr { w.b = append(w.b, v); return w }
func (w *wr) u32(v uint32) *wr {
	w.b = binary.BigEndian.AppendUint32(w.b, v)
	return w
}
func (w *wr) str(v []byte) *wr {
	w.u32(uint32(len(v)))
	w.b = append(w.b, v...)
	return w
}
func (w *wr) bytes() []byte { return w.b }

var failureBody = []byte{msgFailure}

// SignRequest is a parsed SIGN_REQUEST.
type SignRequest struct {
	Blob  []byte
	Data  []byte
	Flags uint32
}

// ParseSignRequest parses the body of a SIGN_REQUEST (type byte first). Trailing bytes are an error.
func ParseSignRequest(body []byte) (SignRequest, error) {
	r := rd{b: body}
	if r.byte() != msgSignRequest {
		return SignRequest{}, ErrMalformed
	}
	s := SignRequest{Blob: r.str(), Data: r.str(), Flags: r.u32()}
	if !r.done() {
		return SignRequest{}, ErrMalformed
	}
	return s, nil
}

// BuildSignRequest is the inverse, for tests and for clients of the package.
func BuildSignRequest(blob, data []byte, flags uint32) []byte {
	return (&wr{}).byte(msgSignRequest).str(blob).str(data).u32(flags).bytes()
}

// Identity is one key of an identities answer.
type Identity struct {
	Blob    []byte
	Comment string
}

// ParseIdentitiesAnswer parses the body of an IDENTITIES_ANSWER. More than MaxAnswerKeys keys is an error.
func ParseIdentitiesAnswer(body []byte) ([]Identity, error) {
	r := rd{b: body}
	if r.byte() != msgIdentitiesAnswer {
		return nil, ErrMalformed
	}
	n := r.u32()
	if r.bad || n > 4096 {
		return nil, ErrMalformed
	}
	ids := make([]Identity, 0, min(int(n), 64))
	for i := uint32(0); i < n; i++ {
		blob := r.str()
		c := r.str()
		if r.bad {
			return nil, ErrMalformed
		}
		ids = append(ids, Identity{Blob: blob, Comment: string(c)})
	}
	if !r.done() {
		return nil, ErrMalformed
	}
	return ids, nil
}

// BuildIdentitiesAnswer builds the body of an IDENTITIES_ANSWER.
func BuildIdentitiesAnswer(ids []Identity) []byte {
	w := (&wr{}).byte(msgIdentitiesAnswer).u32(uint32(len(ids)))
	for _, id := range ids {
		w.str(id.Blob).str([]byte(id.Comment))
	}
	return w.bytes()
}

// SessionBind is a parsed session-bind@openssh.com extension, not yet verified.
type SessionBind struct {
	HostKey    []byte
	SessionID  []byte
	Signature  []byte
	Forwarding bool
}

// ParseExtension reads the name of an EXTENSION request and returns the rest.
func ParseExtension(body []byte) (name string, rest []byte, err error) {
	r := rd{b: body}
	if r.byte() != msgExtension {
		return "", nil, ErrMalformed
	}
	n := r.str()
	if r.bad || len(n) > 128 {
		return "", nil, ErrMalformed
	}
	return string(n), r.b, nil
}

// ParseSessionBind parses what follows the extension's name.
func ParseSessionBind(rest []byte) (SessionBind, error) {
	r := rd{b: rest}
	b := SessionBind{HostKey: r.str(), SessionID: r.str(), Signature: r.str()}
	f := r.byte()
	if !r.done() || f > 1 || len(b.SessionID) == 0 || len(b.SessionID) > 1024 {
		return SessionBind{}, ErrMalformed
	}
	b.Forwarding = f == 1
	return b, nil
}

// BuildSessionBind builds an EXTENSION request of session-bind (tests, and clients of the package).
func BuildSessionBind(hostKey, sessionID, sig []byte, forwarding bool) []byte {
	f := byte(0)
	if forwarding {
		f = 1
	}
	return (&wr{}).byte(msgExtension).str([]byte(ExtSessionBind)).str(hostKey).str(sessionID).str(sig).byte(f).bytes()
}

// VerifyBind checks the bind's signature: the host key signed the session identifier. It returns the host key.
func (b SessionBind) Verify() (ssh.PublicKey, error) {
	pk, err := ssh.ParsePublicKey(b.HostKey)
	if err != nil {
		return nil, fmt.Errorf("host key: %w", err)
	}
	r := rd{b: b.Signature}
	format, blob := r.str(), r.str()
	if r.bad {
		return nil, ErrMalformed
	}
	sig := &ssh.Signature{Format: string(format), Blob: append([]byte(nil), blob...)}
	// What follows the blob (rest) is the signature's own extra fields; OpenSSH puts none for host keys.
	if err := pk.Verify(b.SessionID, sig); err != nil {
		return nil, fmt.Errorf("the host key's signature of the session does not verify: %w", err)
	}
	return pk, nil
}

// Fingerprint is the SHA-256 fingerprint of a key blob, as ssh-keygen prints it ("SHA256:...").
func Fingerprint(blob []byte) string {
	h := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(h[:])
}

// ValidFingerprint reports whether s has the shape of a SHA256 fingerprint.
func ValidFingerprint(s string) bool {
	rest, ok := cutPrefix(s, "SHA256:")
	if !ok || len(rest) != 43 {
		return false
	}
	b, err := base64.RawStdEncoding.DecodeString(rest)
	return err == nil && len(b) == sha256.Size && base64.RawStdEncoding.EncodeToString(b) == rest
}

func cutPrefix(s, p string) (string, bool) {
	if len(s) >= len(p) && s[:len(p)] == p {
		return s[len(p):], true
	}
	return s, false
}
