package manifest

import (
	"io"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/pkgfile"
	"github.com/moriyoshi/wei/internal/plugin/sshsig"
)

// Signer is the key that signed a package, once the signature was checked: it says who made the signature, not whether anyone trusts them (the daemon's
// trust list says that).
type Signer struct {
	// Fingerprint is the key's SHA-256 fingerprint as OpenSSH writes it ("SHA256:..."), KeyType its type, Key its one-line form without a comment, and ID
	// the SHA-256 of its wire form in hexadecimal (the trust list's name for it).
	Fingerprint string `json:"fingerprint"`
	KeyType     string `json:"key_type"`
	Key         string `json:"key"`
	ID          string `json:"id"`
}

// VerifySignature checks the signature a package carries against what it covers. A package with no signature is (nil, nil); one whose signature can't
// be read, was made for another purpose (another namespace), by a key that is not accepted, or does not verify over the package as it is, is refused naming
// /plugin.sig. A signature that verifies proves that whoever holds the key signed these bytes; it says nothing of whether the key is trusted.
func VerifySignature(c *pkgfile.Contents) (*Signer, error) {
	if c.Signature == nil {
		return nil, nil
	}
	e, err := sshsig.Parse(c.Signature)
	if err != nil {
		return nil, merr(api.CodeSignatureInvalid, "/"+pkgfile.SignatureFile, "the signature %s", err.Error())
	}
	if err := e.Verify(pkgfile.SignatureNamespace, c.Payload); err != nil {
		return nil, merr(api.CodeSignatureInvalid, "/"+pkgfile.SignatureFile, "the signature %s", err.Error())
	}
	return &Signer{Fingerprint: sshsig.Fingerprint(e.Key), KeyType: e.Key.Type(), Key: sshsig.AuthorizedKey(e.Key), ID: sshsig.KeyID(e.Key)}, nil
}

// Payload reads a package and returns what its signature is made over (pkgfile.PayloadOf), which a publisher signs with
// `ssh-keygen -Y sign -n wei-plugin`.
func Payload(r io.Reader) ([]byte, error) {
	c, err := pkgfile.Scan(r, pkgfile.Limits{})
	if err != nil {
		return nil, err
	}
	return c.Payload, nil
}

// Attach writes the package src to dst with the signature sig (an SSH signature of its payload, as `ssh-keygen -Y sign -n wei-plugin` writes it) as
// plugin.sig, replacing one it has. The signature is checked first, against the package it is attached to: one that does not verify (made over other
// bytes, in another namespace, by another type of key) is refused and nothing is written. The signer is returned.
func Attach(src io.ReadSeeker, sig []byte, dst io.Writer) (*Signer, error) {
	c, err := pkgfile.Scan(src, pkgfile.Limits{})
	if err != nil {
		return nil, err
	}
	probe := *c
	probe.Signature = sig
	signer, err := VerifySignature(&probe)
	if err != nil {
		return nil, err
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if err := pkgfile.WithSignature(src, sig, dst, pkgfile.Limits{}); err != nil {
		return nil, err
	}
	return signer, nil
}
