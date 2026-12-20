package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	gliderssh "github.com/tailscale/gliderssh"
	gossh "golang.org/x/crypto/ssh"
	"tailscale.com/tailcfg"
)

// A device's SSH server. It is our own server (gliderssh, the library of Tailscale's SSH server) and not tsnet's
// ListenSSH, whose server takes session channels only and so answers "subsystem request failed" to sftp and scp.
// What it does:
//   - it listens on the device's port 22 (the tailnet's own packet filter decides who can reach it);
//   - it asks nothing of the client (no password, no key), as Tailscale SSH does, and has a host key of its own that is kept
//     in the device's state directory;
//   - every session is tied to the peer that opened it with WhoIs, a peer that does not resolve is refused, and
//     tsnet's SSHAuthCallback (a test hook) can refuse more;
//   - shells and commands, and the sftp subsystem, become sessions on the narrow socket (session in ssh.go); every
//     other subsystem, port forwarding, agent forwarding and X11 are not offered.
type sshServer struct {
	srv *gliderssh.Server
	ln  net.Listener
}

func (s *sshServer) Close() error {
	err := s.srv.Close()
	_ = s.ln.Close()
	return err
}

// hostKey is the device's SSH host key: made once, kept in its state directory (0600), the same after a restart.
func hostKey(dir string) (gossh.Signer, error) {
	path := filepath.Join(dir, "ssh", "ssh_host_ed25519_key")
	if b, err := os.ReadFile(path); err == nil {
		return gossh.ParsePrivateKey(b)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	b := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return nil, err
	}
	return gossh.ParsePrivateKey(b)
}

// newSSHServer makes the server that handle serves: handle gets each session with the login name of the peer.
// auth, when not nil, may refuse a peer.
func newSSHServer(signer gossh.Signer, whois func(ctx context.Context, remote string) (tailcfg.NodeView, tailcfg.UserProfile, error),
	auth func(tailcfg.NodeView, tailcfg.UserProfile) bool, handle func(gliderssh.Session, string)) *gliderssh.Server {
	h := func(s gliderssh.Session) {
		s.DisablePTYEmulation() // bytes pass as they are
		node, user, err := whois(s.Context(), s.RemoteAddr().String())
		if err != nil {
			fmt.Fprintf(s.Stderr(), "wei: this device is not known on the network (%v)\r\n", err)
			_ = s.Exit(1)
			return
		}
		if auth != nil && !auth(node, user) {
			fmt.Fprint(s.Stderr(), "wei: not allowed\r\n")
			_ = s.Exit(1)
			return
		}
		handle(s, user.LoginName)
	}
	return &gliderssh.Server{
		Version:          "Tailscale",
		HostSigners:      []gliderssh.Signer{signer},
		HandshakeTimeout: 30 * time.Second,
		IdleTimeout:      0,
		Handler:          h,
		SubsystemHandlers: map[string]gliderssh.SubsystemHandler{
			"sftp": h,
		},
		// Only session channels: no direct-tcpip (port forwarding), no streamlocal, no agent forwarding.
		ChannelHandlers: map[string]gliderssh.ChannelHandler{"session": gliderssh.DefaultSessionHandler},
		RequestHandlers: map[string]gliderssh.RequestHandler{},
	}
}

// listenSSH starts the device's SSH server on its port 22.
func (n *node) listenSSH() (*sshServer, error) {
	signer, err := hostKey(n.dir)
	if err != nil {
		return nil, fmt.Errorf("host key: %w", err)
	}
	lc, err := n.srv.LocalClient()
	if err != nil {
		return nil, err
	}
	ln, err := n.srv.Listen("tcp", ":22")
	if err != nil {
		return nil, err
	}
	whois := func(ctx context.Context, remote string) (tailcfg.NodeView, tailcfg.UserProfile, error) {
		w, err := lc.WhoIs(ctx, remote)
		if err != nil {
			return tailcfg.NodeView{}, tailcfg.UserProfile{}, err
		}
		if w.Node == nil || w.UserProfile == nil {
			return tailcfg.NodeView{}, tailcfg.UserProfile{}, errors.New("no identity")
		}
		return w.Node.View(), *w.UserProfile, nil
	}
	srv := newSSHServer(signer, whois, n.srv.SSHAuthCallback, func(s gliderssh.Session, peer string) { n.session(n.ctx, s, peer) })
	go func() {
		if err := srv.Serve(ln); err != nil && n.ctx.Err() == nil && !errors.Is(err, gliderssh.ErrServerClosed) {
			n.s.o.Log.Debug("ssh server ended", "node", n.name, "error", err)
		}
	}()
	return &sshServer{srv: srv, ln: ln}, nil
}
