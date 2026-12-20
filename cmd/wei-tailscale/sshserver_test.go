package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
	gliderssh "github.com/tailscale/gliderssh"
	gossh "golang.org/x/crypto/ssh"
	"tailscale.com/tailcfg"
)

type seen struct {
	user, cmd, sub, peer string
}

// startSSH runs the device's SSH server object (the one the program uses: newSSHServer) on a loopback port, with a stand-in
// for WhoIs, and returns a real SSH client connected to it.
func startSSH(t *testing.T, whoErr error, handle func(gliderssh.Session, string)) *gossh.Client {
	t.Helper()
	signer, err := hostKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	whois := func(context.Context, string) (tailcfg.NodeView, tailcfg.UserProfile, error) {
		return tailcfg.NodeView{}, tailcfg.UserProfile{LoginName: "alice@example.com"}, whoErr
	}
	srv := newSSHServer(signer, whois, nil, handle)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	c, err := gossh.Dial("tcp", ln.Addr().String(), &gossh.ClientConfig{User: "dev", HostKeyCallback: gossh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// The host key is made once and is the same afterwards, and only its owner can read it.
func TestHostKeyIsKept(t *testing.T) {
	d := t.TempDir()
	a, err := hostKey(d)
	if err != nil {
		t.Fatal(err)
	}
	b, err := hostKey(d)
	if err != nil || !bytes.Equal(a.PublicKey().Marshal(), b.PublicKey().Marshal()) {
		t.Fatalf("the key changed: %v", err)
	}
	st, err := os.Stat(filepath.Join(d, "ssh", "ssh_host_ed25519_key"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
}

// A command and the sftp subsystem reach the handler, with the user and the peer's login name.
func TestSSHServerPassesCommandsAndSFTP(t *testing.T) {
	got := make(chan seen, 4)
	c := startSSH(t, nil, func(s gliderssh.Session, peer string) {
		got <- seen{user: s.User(), cmd: s.RawCommand(), sub: s.Subsystem(), peer: peer}
		_ = s.Exit(0)
	})
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Run("echo hi"); err != nil {
		t.Fatal(err)
	}
	if v := <-got; v.user != "dev" || v.cmd != "echo hi" || v.sub != "" || v.peer != "alice@example.com" {
		t.Fatalf("%+v", v)
	}
	sess2, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess2.RequestSubsystem("sftp"); err != nil {
		t.Fatalf("the sftp subsystem was refused: %v", err)
	}
	if v := <-got; v.sub != "sftp" || v.user != "dev" {
		t.Fatalf("%+v", v)
	}
}

// Real SFTP over that server (a stand-in for the machine's sftp-server serves the session): a binary file goes in and
// comes out unchanged.
func TestSSHServerCarriesSFTPOfBinaryFiles(t *testing.T) {
	dir := t.TempDir()
	c := startSSH(t, nil, func(s gliderssh.Session, _ string) {
		if s.Subsystem() != "sftp" {
			_ = s.Exit(2)
			return
		}
		srv, err := sftp.NewServer(s)
		if err != nil {
			_ = s.Exit(1)
			return
		}
		err = srv.Serve()
		if err != nil && !errors.Is(err, io.EOF) {
			_ = s.Exit(1)
			return
		}
		_ = s.Exit(0)
	})
	sc, err := sftp.NewClient(c)
	if err != nil {
		t.Fatalf("sftp client: %v", err)
	}
	defer sc.Close()
	data := make([]byte, 300000)
	for i := range data {
		data[i] = byte(i * 31)
	}
	f, err := sc.Create(filepath.Join(dir, "x.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	f.Close()
	back, err := os.ReadFile(filepath.Join(dir, "x.bin"))
	if err != nil || !bytes.Equal(back, data) {
		t.Fatalf("what was written is not what was sent: %d bytes %v", len(back), err)
	}
	g, err := sc.Open(filepath.Join(dir, "x.bin"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(g)
	if !bytes.Equal(got, data) {
		t.Fatalf("what was read is not what is there: %d bytes", len(got))
	}
}

// What is not offered is refused by the server itself: other subsystems, port forwarding, a peer that does not resolve.
func TestSSHServerRefusesWhatIsNotOffered(t *testing.T) {
	c := startSSH(t, nil, func(s gliderssh.Session, _ string) { _ = s.Exit(0) })
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.RequestSubsystem("netconf"); err == nil {
		t.Fatal("an unknown subsystem was accepted")
	}
	if conn, err := c.Dial("tcp", "127.0.0.1:1"); err == nil {
		conn.Close()
		t.Fatal("port forwarding (direct-tcpip) was accepted")
	}
	if ok, _, err := c.SendRequest("tcpip-forward", true, gossh.Marshal(struct {
		Addr string
		Port uint32
	}{"127.0.0.1", 0})); err == nil && ok {
		t.Fatal("remote port forwarding was accepted")
	}

	called := false
	c2 := startSSH(t, errors.New("no such peer"), func(gliderssh.Session, string) { called = true })
	sess2, err := c2.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	sess2.Stderr = &out
	err = sess2.Run("x")
	var ee *gossh.ExitError
	if !errors.As(err, &ee) || ee.ExitStatus() != 1 || called || !bytes.Contains(out.Bytes(), []byte("not known")) {
		t.Fatalf("a peer that is not known got through: %v %q called=%v", err, out.String(), called)
	}
}

// The name the network gave: the first label of the MagicDNS name (the network may have added a number).
func TestAssignedName(t *testing.T) {
	for _, c := range []struct{ dns, host, want string }{
		{"web-1-shop-1.tail1234.ts.net.", "web-1-shop", "web-1-shop-1"},
		{"web-1-shop.tail1234.ts.net", "x", "web-1-shop"},
		{"", "web-1-shop", "web-1-shop"},
	} {
		if got := assignedName(c.dns, c.host); got != c.want {
			t.Errorf("assignedName(%q, %q) = %q, want %q", c.dns, c.host, got, c.want)
		}
	}
}
