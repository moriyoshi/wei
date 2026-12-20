package sshagent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
)

// Kinds of what a signature is for.
const (
	// PurposeUserauth: the data is the signature of an SSH user authentication on a connection that is bound to a host key.
	PurposeUserauth = "userauth"
	// PurposeSSHSIG: a signature of a message (ssh-keygen -Y sign, git).
	PurposeSSHSIG = "sshsig"
	// PurposeOther: anything else; the person is shown a digest.
	PurposeOther = "other"
)

// Purpose is what the daemon found a signature to be for. It is read from the data the machine sent, so it is the machine's
// word, except for the host, which is the host key of a bind that verified.
type Purpose struct {
	Kind string
	// User is the user name in a user authentication request (the machine's word).
	User string
	// HostFP and HostType are the host key the connection is bound to (userauth only).
	HostFP, HostType string
	// Namespace is the SSHSIG namespace.
	Namespace string
	// Digest is the SHA-256 of the data, in hex.
	Digest string
}

// bind is one verified session-bind of a connection.
type bind struct {
	hostBlob   []byte
	hostFP     string
	hostType   string
	sessionID  []byte
	forwarding bool
}

const userauthRequest = 50

// classify says what the data of a sign request for keyBlob is.
func classify(data, keyBlob []byte, binds []bind) Purpose {
	sum := sha256.Sum256(data)
	p := Purpose{Kind: PurposeOther, Digest: hex.EncodeToString(sum[:])}
	if rest, ok := bytes.CutPrefix(data, []byte("SSHSIG")); ok {
		r := rd{b: rest}
		ns := r.str()
		if !r.bad && len(ns) > 0 && len(ns) <= 128 {
			p.Kind, p.Namespace = PurposeSSHSIG, string(ns)
		}
		return p
	}
	r := rd{b: data}
	sid := r.str()
	if r.byte() != userauthRequest {
		return p
	}
	user, service, method := r.str(), r.str(), r.str()
	if r.byte() != 1 {
		return p
	}
	_, blob := r.str(), r.str()
	var hostBlob []byte
	switch string(method) {
	case "publickey":
	case "publickey-hostbound-v00@openssh.com":
		hostBlob = r.str()
	default:
		return p
	}
	if !r.done() || string(service) != "ssh-connection" || !bytes.Equal(blob, keyBlob) || len(user) > 256 {
		return p
	}
	// The session must be one that a bind vouched for, and the host key that a hostbound request names must be its host.
	for i := len(binds) - 1; i >= 0; i-- {
		b := binds[i]
		if b.forwarding || !bytes.Equal(b.sessionID, sid) {
			continue
		}
		if hostBlob != nil && !bytes.Equal(hostBlob, b.hostBlob) {
			return p
		}
		p.Kind, p.User, p.HostFP, p.HostType = PurposeUserauth, string(user), b.hostFP, b.hostType
		return p
	}
	return p
}
