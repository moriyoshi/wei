package sshagent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/moriyoshi/wei/internal/plugin/sshsig"
)

// The daemon's own use of its agent: the commits that Gossip publishes are signed with a key of the agent the daemon was told about (`ssh_agent.socket` or
// `ssh_agent.command`), never one a machine or a plugin holds. The same agent serves the machines that forward it, under their policies; this is the daemon's
// own request, made after the push's policy and a person (or a rule) let a push go (internal/gossipremote), and it signs in the SSH signature format,
// in the namespace `git`, as `ssh-keygen -Y sign -n git` does.

// SigningKey is a key of the daemon's agent that can sign commits.
type SigningKey struct {
	// Fingerprint is as `ssh-add -l` writes it (`SHA256:...`); Type is `ssh-ed25519`; Comment is the agent's, which is the person's own words.
	Fingerprint, Type, Comment string
}

// ErrNoAgent says that the daemon has no agent of its own.
var ErrNoAgent = errors.New("the daemon has no SSH agent: name one in its configuration (ssh_agent.socket or ssh_agent.command)")

// signAgent opens the daemon's agent for one request.
func (s *Service) signAgent(ctx context.Context) (agent.ExtendedAgent, func(), error) {
	if s.global == nil {
		return nil, nil, ErrNoAgent
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	c, err := s.global.Open(ctx)
	cancel()
	if err != nil {
		return nil, nil, fmt.Errorf("the daemon's SSH agent does not answer: %w", err)
	}
	return agent.NewClient(c), func() { _ = c.Close() }, nil
}

// SigningKeys lists the keys of the daemon's agent that sign commits: Ed25519 keys (the signature format of a commit is the one `ssh-keygen -Y sign` makes, and
// this is the one key type this daemon makes it for).
func (s *Service) SigningKeys(ctx context.Context) ([]SigningKey, error) {
	ag, done, err := s.signAgent(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	keys, err := ag.List()
	if err != nil {
		return nil, fmt.Errorf("the daemon's SSH agent did not list its keys: %w", err)
	}
	var out []SigningKey
	for _, k := range keys {
		pk, err := ssh.ParsePublicKey(k.Blob)
		if err != nil || pk.Type() != ssh.KeyAlgoED25519 {
			continue
		}
		out = append(out, SigningKey{Fingerprint: ssh.FingerprintSHA256(pk), Type: pk.Type(), Comment: cleanText(k.Comment, 80)})
	}
	return out, nil
}

// SignSSHSIG signs msg with the agent's key of that fingerprint in the namespace, in the armored form that Git puts in a commit's `gpgsig` header. The key
// must be one of SigningKeys. The agent does the signing: the private key is never in this process.
func (s *Service) SignSSHSIG(ctx context.Context, fingerprint, namespace string, msg []byte) ([]byte, error) {
	if namespace == "" {
		return nil, errors.New("a signature has a namespace")
	}
	ag, done, err := s.signAgent(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	signers, err := ag.Signers()
	if err != nil {
		return nil, fmt.Errorf("the daemon's SSH agent did not list its keys: %w", err)
	}
	for _, sg := range signers {
		if sg.PublicKey().Type() != ssh.KeyAlgoED25519 || ssh.FingerprintSHA256(sg.PublicKey()) != fingerprint {
			continue
		}
		sig, err := sshsig.Sign(sg, namespace, sshsig.HashSHA512, msg)
		if err != nil {
			return nil, fmt.Errorf("the daemon's SSH agent did not sign: %w", err)
		}
		return sig, nil
	}
	return nil, fmt.Errorf("the daemon's SSH agent has no Ed25519 key %s", strings.TrimSpace(fingerprint))
}
