package sshagent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The command line's side of the lease protocol (the daemon's is Service.ServeLease): the person's own agent is offered to the
// daemon for as long as the command line wants, and a relay hands the connections of an ssh client to the daemon.

// DialAgent connects to the agent a command line offers: the socket $SSH_AUTH_SOCK names (or, on Windows, the named pipe of the
// OpenSSH agent service).
type DialAgent func(ctx context.Context) (io.ReadWriteCloser, error)

// LocalAgent returns a DialAgent for the agent named by sock (a Unix socket, or a named pipe on Windows), or nil when sock is empty.
func LocalAgent(sock string) DialAgent {
	if sock == "" {
		return nil
	}
	if strings.HasPrefix(sock, `\\.\pipe\`) {
		return func(context.Context) (io.ReadWriteCloser, error) { return os.OpenFile(sock, os.O_RDWR, 0) }
	}
	return func(ctx context.Context) (io.ReadWriteCloser, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
}

// Offer is an agent offered to the daemon.
type Offer struct {
	// ID is the lease the daemon named.
	ID   string
	sess *mux.Session
}

// Done is closed when the offer ended (the daemon closed it, or the connection broke).
func (o *Offer) Done() <-chan struct{} { return o.sess.Done() }

// Close withdraws the offer.
func (o *Offer) Close() error { return o.sess.Close() }

// OfferAgent takes conn (the lease WebSocket as a net.Conn) as the daemon's lease for the agent that dial reaches, and serves the streams
// the daemon opens. It returns once the daemon has named the lease.
func OfferAgent(ctx context.Context, conn net.Conn, dial DialAgent) (*Offer, error) {
	br := bufio.NewReaderSize(conn, 4096)
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	line, err := br.ReadSlice('\n')
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return nil, fmt.Errorf("the daemon did not name the lease: %w", err)
	}
	var l struct {
		Lease string `json:"lease"`
	}
	if err := json.Unmarshal(line, &l); err != nil || !strings.HasPrefix(l.Lease, "ls_") {
		return nil, errors.New("the daemon's answer to the offer is not a lease")
	}
	sess, err := mux.Server(br, conn, conn, mux.Config{Agent: "wei-cli"})
	if err != nil {
		return nil, err
	}
	o := &Offer{ID: l.Lease, sess: sess}
	go func() {
		for {
			st, target, err := sess.Accept(ctx)
			if err != nil {
				_ = sess.Close()
				return
			}
			if target != "agent" {
				_ = st.Close()
				continue
			}
			go func() {
				defer func() { _ = st.Close() }()
				c, err := dial(ctx)
				if err != nil {
					return
				}
				defer c.Close()
				pipe(st, c)
			}()
		}
	}()
	return o, nil
}

// pipe copies both ways until one side ends, then closes both.
func pipe(a, b io.ReadWriteCloser) {
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst io.Writer, src io.Reader) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		_ = a.Close()
		_ = b.Close()
	}
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
}

// Relay is a Unix socket in a folder that only its owner can enter: the SSH_AUTH_SOCK of an ssh client that the command line starts.
// Each connection to it is handed to connect (a connection to the daemon, as a program of the machine would make).
type Relay struct {
	// Path is the socket.
	Path string
	dir  string
	ln   net.Listener
}

// NewRelay makes the relay and starts serving it.
func NewRelay(ctx context.Context, connect func(context.Context) (io.ReadWriteCloser, error)) (*Relay, error) {
	dir, err := os.MkdirTemp("", "wei-agent-")
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	path := dir + "/agent.sock"
	ln, err := net.Listen("unix", path)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	r := &Relay{Path: path, dir: dir, ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				up, err := connect(ctx)
				if err != nil {
					return
				}
				defer up.Close()
				pipe(c, up)
			}()
		}
	}()
	return r, nil
}

// Close stops the relay and removes its socket.
func (r *Relay) Close() {
	_ = r.ln.Close()
	_ = os.RemoveAll(r.dir)
}
