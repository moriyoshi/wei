package sshagent

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"io"
	"net"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/moriyoshi/wei/internal/plugin/sshsig"
)

// ringUpstream is an agent that serves a keyring made in the test: it stands for the person's own agent, which no test touches.
type ringUpstream struct{ ring agent.Agent }

func (u ringUpstream) Open(context.Context) (io.ReadWriteCloser, error) {
	a, b := net.Pipe()
	go func() { _ = agent.ServeAgent(u.ring, b); _ = b.Close() }()
	return a, nil
}

func ringWith(t *testing.T) (agent.Agent, ssh.PublicKey, ssh.PublicKey) {
	t.Helper()
	ring := agent.NewKeyring()
	_, ed, _ := ed25519.GenerateKey(rand.Reader)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err := ring.Add(agent.AddedKey{PrivateKey: ed, Comment: "the ed25519 key"}); err != nil {
		t.Fatal(err)
	}
	if err := ring.Add(agent.AddedKey{PrivateKey: ec, Comment: "the ecdsa key"}); err != nil {
		t.Fatal(err)
	}
	keys, _ := ring.List()
	var edPub, ecPub ssh.PublicKey
	for _, k := range keys {
		pk, _ := ssh.ParsePublicKey(k.Blob)
		if pk.Type() == ssh.KeyAlgoED25519 {
			edPub = pk
		} else {
			ecPub = pk
		}
	}
	return ring, edPub, ecPub
}

func TestTheDaemonSignsCommitsWithItsAgentsEd25519KeyAndNoOther(t *testing.T) {
	ring, edPub, ecPub := ringWith(t)
	s := &Service{global: ringUpstream{ring}}
	keys, err := s.SigningKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Fingerprint != ssh.FingerprintSHA256(edPub) || keys[0].Comment != "the ed25519 key" {
		t.Fatalf("only the Ed25519 key signs commits: %+v", keys)
	}
	msg := []byte("tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\n\nhello\n")
	armored, err := s.SignSSHSIG(context.Background(), keys[0].Fingerprint, "git", msg)
	if err != nil {
		t.Fatal(err)
	}
	env, err := sshsig.Parse(armored)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Verify("git", msg); err != nil {
		t.Errorf("the signature does not verify: %v", err)
	}
	if env.Verify("git", append(msg, 'x')) == nil || env.Verify("file", msg) == nil {
		t.Error("the signature holds for other bytes or another namespace")
	}
	if sshsig.Fingerprint(env.Key) != keys[0].Fingerprint {
		t.Error("another key signed")
	}
	// a key that is not offered, one of another type, an empty namespace
	for name, fp := range map[string]string{"the ecdsa key": ssh.FingerprintSHA256(ecPub), "no such key": "SHA256:" + strings.Repeat("A", 43), "none": ""} {
		if _, err := s.SignSSHSIG(context.Background(), fp, "git", msg); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
	if _, err := s.SignSSHSIG(context.Background(), keys[0].Fingerprint, "", msg); err == nil {
		t.Error("signed with no namespace")
	}
}

func TestWithNoAgentTheDaemonSaysSoAndSignsNothing(t *testing.T) {
	s := &Service{}
	if _, err := s.SigningKeys(context.Background()); err != ErrNoAgent {
		t.Errorf("%v", err)
	}
	if _, err := s.SignSSHSIG(context.Background(), "SHA256:x", "git", []byte("x")); err != ErrNoAgent {
		t.Errorf("%v", err)
	}
}
