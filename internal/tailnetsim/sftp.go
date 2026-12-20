package tailnetsim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// binaryFile is n bytes that hold every byte value, a zero and line ends among them, from a fixed seed: a text-mode
// transfer or a shell in the way would change it.
func binaryFile(n int64) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(7)).Read(b)
	for i := 0; i < len(b) && i < 256; i++ {
		b[i] = byte(i)
	}
	return b
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// peerSFTP: the peer signs in to target:port (Tailscale SSH, user r.Data), asks for the sftp subsystem, and with an SFTP
// client writes the file r.B (r.Bytes of binary data), reads it back, lists its folder and compares. The text is
// "sha256=<hash> bytes=<n>" of what was written. When the machine can't give SFTP the error holds what the machine said
// on the session's error stream and the exit status.
func (s *Sim) peerSFTP(ctx context.Context, r Request) Response {
	fail := func(f string, a ...any) Response { return Response{Error: fmt.Sprintf(f, a...)} }
	p, err := s.peer(r.Peer)
	if err != nil {
		return fail("%v", err)
	}
	port := r.Port
	if port == 0 {
		port = 22
	}
	c, err := p.srv.Dial(ctx, "tcp", net.JoinHostPort(r.Target, strconv.Itoa(port)))
	if err != nil {
		return fail("tcp %s:%d: %v", r.Target, port, err)
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	cc, chans, reqs, err := ssh.NewClientConn(c, r.Target, &ssh.ClientConfig{User: r.Data, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err != nil {
		return fail("ssh %s: %v", r.Target, err)
	}
	cl := ssh.NewClient(cc, chans, reqs)
	defer func() { _ = cl.Close() }()
	sess, err := cl.NewSession()
	if err != nil {
		return fail("session: %v", err)
	}
	// RequestSubsystem does not start the copying of Stderr that Run and Start do, so the pipe is read here.
	var stderr bytes.Buffer
	errPipe, _ := sess.StderrPipe()
	errDone := make(chan struct{})
	go func() { _, _ = io.Copy(&stderr, errPipe); close(errDone) }()
	said := func() string {
		select {
		case <-errDone:
		case <-time.After(3 * time.Second):
		}
		return strings.TrimSpace(stderr.String())
	}
	w, _ := sess.StdinPipe()
	rd, _ := sess.StdoutPipe()
	if err := sess.RequestSubsystem("sftp"); err != nil {
		return fail("the sftp subsystem was refused: %v; the machine said %q", err, said())
	}
	sc, err := sftp.NewClientPipe(rd, w)
	if err != nil {
		w.Close()
		return fail("sftp did not start: %v; the machine said %q", err, said())
	}
	defer func() { _ = sc.Close() }()
	data := binaryFile(r.Bytes)
	f, err := sc.Create(r.B)
	if err != nil {
		return fail("create %s: %v", r.B, err)
	}
	if _, err := f.Write(data); err != nil {
		return fail("write: %v", err)
	}
	if err := f.Close(); err != nil {
		return fail("close: %v", err)
	}
	st, err := sc.Stat(r.B)
	if err != nil || st.Size() != int64(len(data)) {
		return fail("stat %s: %v %v", r.B, st, err)
	}
	g, err := sc.Open(r.B)
	if err != nil {
		return fail("open: %v", err)
	}
	back, err := io.ReadAll(g)
	_ = g.Close()
	if err != nil || !bytes.Equal(back, data) {
		return fail("what was read back is not what was written (%d bytes, sum %s, wanted %s): %v", len(back), sum(back), sum(data), err)
	}
	ents, err := sc.ReadDir(path.Dir(r.B))
	found := false
	for _, e := range ents {
		found = found || e.Name() == path.Base(r.B)
	}
	if err != nil || !found {
		return fail("the folder listing lacks %s: %v", r.B, err)
	}
	// A path the user may not write is refused with a status, not a hang.
	if _, err := sc.Create("/proc/sftp-test-not-allowed"); err == nil {
		return fail("creating a file in /proc was allowed")
	}
	return Response{Text: fmt.Sprintf("sha256=%s bytes=%d", sum(data), len(data))}
}

// peerSCP runs the real scp and sftp programs of this computer against target:port through the peer, with a local
// forwarder in this process's namespace: Dir "scp" copies r.Bytes of binary data to r.B with scp and back, "sftp" does
// the same with `sftp -b`. Both need the machine's sftp-server (scp has used SFTP since OpenSSH 9). The text is
// "sha256=<hash> bytes=<n>" of the file that came back, which the scenario compares with the machine's own sum.
func (s *Sim) peerSCP(ctx context.Context, r Request) Response {
	fail := func(f string, a ...any) Response { return Response{Error: fmt.Sprintf(f, a...)} }
	p, err := s.peer(r.Peer)
	if err != nil {
		return fail("%v", err)
	}
	port := r.Port
	if port == 0 {
		port = 22
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail("forwarder: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				t, err := p.srv.Dial(ctx, "tcp", net.JoinHostPort(r.Target, strconv.Itoa(port)))
				if err != nil {
					return
				}
				defer t.Close()
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(t, c); done <- struct{}{} }()
				go func() { _, _ = io.Copy(c, t); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	dir, err := os.MkdirTemp("", "tnsim-scp")
	if err != nil {
		return fail("%v", err)
	}
	defer os.RemoveAll(dir)
	data := binaryFile(r.Bytes)
	src, back := filepath.Join(dir, "src.bin"), filepath.Join(dir, "back.bin")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		return fail("%v", err)
	}
	fport := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	opts := []string{"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "BatchMode=yes", "-o", "LogLevel=ERROR"}
	dest := r.Data + "@127.0.0.1"
	run := func(name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(out.String()))
		}
		return nil
	}
	switch r.Dir {
	case "scp":
		if err := run("scp", append(append([]string{"-P", fport}, opts...), src, dest+":"+r.B)...); err != nil {
			return fail("%v", err)
		}
		if err := run("scp", append(append([]string{"-P", fport}, opts...), dest+":"+r.B, back)...); err != nil {
			return fail("%v", err)
		}
	case "sftp":
		batch := filepath.Join(dir, "batch")
		if err := os.WriteFile(batch, []byte("put "+src+" "+r.B+"\nget "+r.B+" "+back+"\nls "+path.Dir(r.B)+"\n"), 0o600); err != nil {
			return fail("%v", err)
		}
		if err := run("sftp", append(append([]string{"-P", fport, "-b", batch}, opts...), dest)...); err != nil {
			return fail("%v", err)
		}
	default:
		return fail("peer_scp: dir is scp or sftp")
	}
	got, err := os.ReadFile(back)
	if err != nil {
		return fail("%v", err)
	}
	if !bytes.Equal(got, data) {
		return fail("the file that came back is not the one that went (%d bytes, sum %s, wanted %s)", len(got), sum(got), sum(data))
	}
	return Response{Text: fmt.Sprintf("sha256=%s bytes=%d", sum(got), len(got))}
}
