//go:build !js

package spice

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
)

// ServerKey is a link key pair for the server side.
type ServerKey struct {
	Priv *rsa.PrivateKey
	DER  []byte
}

// NewServerKey generates a 1024 bit key and its 162 byte public key encoding.
func NewServerKey() (*ServerKey, error) {
	priv, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, err
	}
	return &ServerKey{Priv: priv, DER: der}, nil
}

// DecryptTicket decrypts a client ticket and returns the password.
func (k *ServerKey) DecryptTicket(ct []byte) (string, error) {
	pt, err := rsa.DecryptOAEP(sha1.New(), nil, k.Priv, ct, nil)
	if err != nil {
		return "", err
	}
	for i, c := range pt {
		if c == 0 {
			pt = pt[:i]
			break
		}
	}
	return string(pt), nil
}
