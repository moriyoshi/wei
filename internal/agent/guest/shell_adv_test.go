package guest

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// blockedTerm is a terminal whose shell reads nothing: Write blocks until
// Close, as a write into a full pty or pipe does.
type blockedTerm struct {
	once    sync.Once
	closed  chan struct{}
	writing chan struct{}
}

func newBlockedTerm() *blockedTerm {
	return &blockedTerm{closed: make(chan struct{}), writing: make(chan struct{}, 1)}
}
func (b *blockedTerm) Read([]byte) (int, error) { <-b.closed; return 0, io.EOF }
func (b *blockedTerm) Write(p []byte) (int, error) {
	select {
	case b.writing <- struct{}{}:
	default:
	}
	<-b.closed
	return 0, io.ErrClosedPipe
}
func (b *blockedTerm) Close() error          { b.once.Do(func() { close(b.closed) }); return nil }
func (b *blockedTerm) Resize(int, int) error { return nil }
func (b *blockedTerm) Wait() (int, error)    { <-b.closed; return 0, nil }

// The host closing a terminal's stream must end the terminal even while the
// guest is blocked writing keystrokes the shell does not read (a paste into
// a program that reads nothing): otherwise the shell, its job or process
// group and a stream slot stay for as long as the session lives.
func TestServeShellEndsWhenTheHostClosesDuringABlockedWrite(t *testing.T) {
	a, b := net.Pipe()
	srvc := make(chan *mux.Session, 1)
	go func() { s, _ := mux.Server(b, b, b, mux.Config{}); srvc <- s }()
	cli, err := mux.Client(a, a, a, mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	srv := <-srvc
	t.Cleanup(func() { cli.Close(); srv.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	term := newBlockedTerm()
	served := make(chan struct{})
	go func() {
		st, _, err := srv.Accept(ctx)
		if err != nil {
			return
		}
		serveShell(st, func(api.ShellOpen) (Terminal, error) { return term, nil }, func(string, ...any) {})
		close(served)
	}()
	st, err := cli.Open(ctx, api.MuxTargetShell)
	if err != nil {
		t.Fatal(err)
	}
	st.Write([]byte(`{"user":"u","cols":80,"rows":24}` + "\n"))
	if line, err := api.ReadShellLine(st); err != nil || string(line) != `{"ok":true}` {
		t.Fatalf("%q %v", line, err)
	}
	if err := api.WriteShellMsg(st, api.ShellData, []byte("a paste")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-term.writing:
	case <-time.After(3 * time.Second):
		t.Fatal("the keystrokes did not reach the terminal")
	}
	st.Close()
	select {
	case <-term.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the host closed the stream and the terminal is still open")
	}
	select {
	case <-served:
	case <-time.After(3 * time.Second):
		t.Fatal("serveShell did not return")
	}
}
