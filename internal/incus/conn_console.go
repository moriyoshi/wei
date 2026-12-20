package incus

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	client "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

// consoleCloseWait bounds how long Channel waits for Incus's side of a
// connection to finish after the caller has gone: closing the console ends
// every connection, so this only guards against a stuck socket.
const consoleCloseWait = 5 * time.Second

type vgaConsole struct {
	connect func(io.ReadWriteCloser) error
	op      client.Operation

	disconnect chan bool
	done       chan struct{}

	mu      sync.Mutex
	control *websocket.Conn
	closed  bool
}

// OpenVGAConsole implements API. Incus's operation holds the console: the
// control socket stays open for the life of the session, and Incus ends the
// operation when it is closed.
func (c *Conn) OpenVGAConsole(ctx context.Context, name string, force bool) (Console, error) {
	vc := &vgaConsole{disconnect: make(chan bool), done: make(chan struct{})}
	err := c.call(func(s client.InstanceServer) error {
		args := &client.InstanceConsoleArgs{
			ConsoleDisconnect: vc.disconnect,
			Control: func(conn *websocket.Conn) {
				vc.mu.Lock()
				vc.control = conn
				closed := vc.closed
				vc.mu.Unlock()
				if closed {
					_ = conn.Close()
				}
				// The control socket carries nothing we need; it ends when
				// Incus ends the operation (the machine stopped, or the
				// console was taken over).
				defer close(vc.done)
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			},
		}
		op, f, err := s.ConsoleInstanceDynamic(name, api.InstanceConsolePost{Type: "vga", Force: force}, args)
		if err != nil {
			return err
		}
		vc.op, vc.connect = op, f
		return nil
	})
	if err != nil {
		return nil, err
	}
	return vc, nil
}

// Channel implements Console.
func (v *vgaConsole) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	res := make(chan error, 1)
	go func() { res <- v.connect(rw) }()
	select {
	case err := <-res:
		_ = rw.Close()
		return err
	case <-ctx.Done():
		// Closing our side ends the copy towards Incus, and closes the
		// websocket with a close frame, which makes Incus end its side.
		_ = rw.Close()
		select {
		case <-res: //nolint:errcheck // waits for the copy to end; its error is of no use here
		case <-time.After(consoleCloseWait):
		}
		return ctx.Err()
	}
}

// Done implements Console.
func (v *vgaConsole) Done() <-chan struct{} { return v.done }

// Close implements Console.
func (v *vgaConsole) Close() {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	v.closed = true
	ctl := v.control
	v.mu.Unlock()
	close(v.disconnect) // the client library says goodbye on the control socket and closes it
	if ctl != nil {
		_ = ctl.Close()
	}
	if v.op != nil {
		// Best effort: the operation ends by itself once its control socket
		// is gone, but a cancel frees it at once.
		go func() { _ = v.op.Cancel() }()
	}
}
