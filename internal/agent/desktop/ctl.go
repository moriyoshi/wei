//go:build !windows

package desktop

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The control socket is a Unix socket in the desktop's runtime directory. The
// agent server (running as root) uses it to ask the desktop process for
// things only that process can do as the user: list and start applications,
// change the size or keyboard layout, and quit. One JSON request per
// connection, one JSON reply.

// CtlRequest is a request on the control socket.
type CtlRequest struct {
	Op      string   `json:"op"` // status, apps, launch, open, switch, close, resize, keymap, dbus, windows, capture, arrange, clipboard, quit
	App     string   `json:"app,omitempty"`
	Command []string `json:"command,omitempty"`
	Width   int      `json:"width,omitempty"`
	Height  int      `json:"height,omitempty"`
	Keymap  string   `json:"keymap,omitempty"`

	Window uint32           `json:"window,omitempty"` // capture
	Region *api.DesktopRect `json:"region,omitempty"` // capture

	Arrange *api.WindowArrange `json:"arrange,omitempty"` // arrange

	Clipboard *api.ClipboardRequest `json:"clipboard,omitempty"` // clipboard

	Find   *api.DesktopAppsQuery `json:"find,omitempty"`   // apps: a search
	Watch  *api.WindowsWatch     `json:"watch,omitempty"`  // windows: wait for a change
	Open   *api.DesktopOpen      `json:"open,omitempty"`   // open
	Switch *api.WindowSwitch     `json:"switch,omitempty"` // switch
	Close  *api.WindowClose      `json:"close,omitempty"`  // close
}

// CtlReply answers a CtlRequest.
type CtlReply struct {
	OK     bool             `json:"ok"`
	Error  string           `json:"error,omitempty"`
	Code   string           `json:"code,omitempty"` // api.CodeNoWindow, CodeFixedSize, CodeUserBusy: errors the caller tells apart
	Status *CtlStatus       `json:"status,omitempty"`
	Apps   []api.DesktopApp `json:"apps,omitempty"`

	Windows *api.DesktopWindows `json:"windows,omitempty"`
	Picture *api.DesktopCapture `json:"picture,omitempty"`
	Window  *api.DesktopWindow  `json:"window,omitempty"` // the answer to arrange

	Clipboard *api.ClipboardReply `json:"clipboard,omitempty"` // the answer to clipboard

	Found    *api.DesktopApps     `json:"found,omitempty"`    // the answer to a search
	Opened   *api.DesktopOpened   `json:"opened,omitempty"`   // open
	Switched *api.DesktopSwitched `json:"switched,omitempty"` // switch
	Closed   *api.DesktopClosed   `json:"closed,omitempty"`   // close
}

// CtlStatus describes the running desktop.
type CtlStatus struct {
	PID      int      `json:"pid"`
	Width    int      `json:"width"`
	Height   int      `json:"height"`
	Keymap   string   `json:"keymap"`
	Windows  int      `json:"windows"`
	Programs int      `json:"programs"` // processes started here and still running
	Viewers  int      `json:"viewers"`
	DBus     string   `json:"dbus,omitempty"`    // the session bus address, when there is one
	Missing  []string `json:"missing,omitempty"` // api.DesktopDep*
}

const (
	maxCtlClip    = 7 << 20 // a clipboard request or reply: 1 MiB of text, escaped
	maxCtlReply   = 4 << 20
	maxCtlPicture = api.MaxCaptureBody + 64<<10 // the reply to a capture
	ctlOpTimeout  = 20 * time.Second
	maxCtlClients = 8
)

// Peer is who must be listening on the control socket: the desktop process,
// as recorded when the agent started it.
type Peer struct {
	UID, PID int
}

// ErrWrongPeer means the control socket is not the desktop's: somebody put
// another socket in its place.
var ErrWrongPeer = errors.New("the control socket does not belong to the desktop")

// checkPeer reads the credentials of the process that listens on conn
// (SO_PEERCRED) and compares them with want. The agent runs as root and the
// directory of the socket belongs to the user, so the user can replace the
// socket by a link to any other socket; nothing is written before this passes.
func checkPeer(conn net.Conn, want Peer) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return ErrWrongPeer
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var gerr error
	if err := rc.Control(func(fd uintptr) {
		cred, gerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if gerr != nil {
		return gerr
	}
	if int(cred.Uid) != want.UID || int(cred.Pid) != want.PID {
		return fmt.Errorf("%w (uid %d pid %d, expected uid %d pid %d)", ErrWrongPeer, cred.Uid, cred.Pid, want.UID, want.PID)
	}
	return nil
}

// CtlDo sends one request to the control socket at path, after checking that
// peer is the one listening.
func CtlDo(ctx context.Context, path string, peer Peer, req CtlRequest, timeout time.Duration) (*CtlReply, error) {
	max := maxCtlReply
	if req.Op == "capture" {
		max = maxCtlPicture
	}
	if req.Op == "clipboard" {
		max = maxCtlClip
	}
	return ctlDo(ctx, path, peer, req, timeout, max)
}

func ctlDo(ctx context.Context, path string, peer Peer, req CtlRequest, timeout time.Duration, maxReply int) (*CtlReply, error) {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := checkPeer(conn, peer); err != nil {
		return nil, err
	}
	dl := time.Now().Add(timeout)
	if cd, ok := ctx.Deadline(); ok && cd.Before(dl) {
		dl = cd
	}
	_ = conn.SetDeadline(dl)
	b, _ := json.Marshal(req)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	line, err := io.ReadAll(io.LimitReader(conn, int64(maxReply)+1))
	if err != nil {
		return nil, err
	}
	if len(line) > maxReply {
		return nil, errors.New("control reply is too large")
	}
	var rep CtlReply
	if err := json.Unmarshal(line, &rep); err != nil {
		return nil, fmt.Errorf("control reply: %w", err)
	}
	return &rep, nil
}

// serveCtl answers requests until ctx ends. handle runs one request.
func serveCtl(ctx context.Context, l net.Listener, handle func(CtlRequest) CtlReply, logf func(string, ...any)) {
	go func() { <-ctx.Done(); l.Close() }()
	sem := make(chan struct{}, maxCtlClients)
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		select {
		case sem <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		go func() {
			defer func() { <-sem; conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(ctlOpTimeout))
			br := bufio.NewReaderSize(conn, 4096)
			line, err := readLine(br, maxCtlClip)
			var rep CtlReply
			var req CtlRequest
			if err != nil {
				rep = CtlReply{Error: "bad request: " + err.Error()}
			} else if err := json.Unmarshal(line, &req); err != nil {
				rep = CtlReply{Error: "bad request: " + err.Error()}
			} else {
				_ = conn.SetDeadline(time.Now().Add(opTimeout(req)))
				func() {
					defer func() {
						if x := recover(); x != nil {
							logf("control request %q panicked: %v", req.Op, x)
							rep = CtlReply{Error: "internal error"}
						}
					}()
					rep = handle(req)
				}()
			}
			b, _ := json.Marshal(rep)
			_ = conn.SetWriteDeadline(time.Now().Add(ctlOpTimeout))
			_, _ = conn.Write(b)
		}()
	}
}

// opTimeout is how long the desktop may take over a request: ops that wait for
// a program or for a change are given their wait and some time to finish.
func opTimeout(r CtlRequest) time.Duration {
	wait := time.Duration(0)
	switch {
	case r.Op == "open" && r.Open != nil:
		wait = time.Duration(r.Open.WaitMS) * time.Millisecond
		if wait == 0 {
			wait = api.DefaultOpenWaitMS * time.Millisecond
		}
		wait += openExitGrace
	case r.Op == "close" && r.Close != nil:
		wait = time.Duration(r.Close.WaitMS) * time.Millisecond
		if wait == 0 {
			wait = api.DefaultCloseWaitMS * time.Millisecond
		}
	case r.Op == "windows" && r.Watch != nil:
		wait = time.Duration(r.Watch.WaitMS) * time.Millisecond
	case r.Op == "switch":
		wait = 5 * time.Second
	}
	return ctlOpTimeout + wait
}

func readLine(br *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	for {
		frag, err := br.ReadSlice('\n')
		out = append(out, frag...)
		if len(out) > max {
			return nil, errors.New("line too long")
		}
		if err == nil {
			return out, nil
		}
		if err != bufio.ErrBufferFull {
			if len(out) > 0 && err == io.EOF {
				return out, nil
			}
			return nil, err
		}
	}
}
