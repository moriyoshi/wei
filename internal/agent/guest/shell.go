package guest

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// Terminal is a shell on a pseudo terminal, which the session's target "shell"
// serves (see api/shell.go for what goes over the stream).
type Terminal interface {
	// Read returns the shell's output and io.EOF (or an error) when it has
	// ended; Write sends it keystrokes; Close ends it, and unblocks both.
	io.ReadWriteCloser
	Resize(cols, rows int) error
	// Wait returns the exit status once Read has ended.
	Wait() (int, error)
}

// ErrTerminalUnsupported is what a starter returns when this system has no
// terminal to give: the host then uses another way.
var ErrTerminalUnsupported = errors.New("no terminal on this system")

// TerminalStarter starts a shell for spec.
type TerminalStarter func(spec api.ShellOpen) (Terminal, error)

// startPlatformTerminal is the system's own (a ConPTY on Windows, a pty on
// Linux); nil where there is none.
var startPlatformTerminal TerminalStarter

// extraCapabilities are those of parts that not every build has (the desktop
// routes of Linux).
var extraCapabilities []string

// Capabilities is what this program tells the host it can do (Info, `version --json`).
func Capabilities() []string {
	c := append([]string{api.CapMux, api.CapKeymaps, api.CapLogs, api.CapOTLP, api.CapOBI, api.CapTCP, api.CapLink}, extraCapabilities...)
	if startPlatformTerminal != nil {
		c = append(c, api.CapShell)
	}
	if sshAgentSupported {
		c = append(c, api.CapSSHAgent)
	}
	if relaySupported {
		c = append(c, api.CapRelay)
	}
	return c
}

// errTooManyTerminals is the refusal when a session already carries its share.
var errTooManyTerminals = fmt.Errorf("too many terminals open in this machine (at most %d)", api.MaxTerminals)

// limitTerminals makes start refuse once max terminals it started are open.
func limitTerminals(start TerminalStarter, max int) TerminalStarter {
	if start == nil {
		return nil
	}
	var open atomic.Int32
	return func(spec api.ShellOpen) (Terminal, error) {
		if int(open.Add(1)) > max {
			open.Add(-1)
			return nil, errTooManyTerminals
		}
		t, err := start(spec)
		if err != nil {
			open.Add(-1)
			return nil, err
		}
		return &countedTerminal{Terminal: t, release: func() { open.Add(-1) }}, nil
	}
}

type countedTerminal struct {
	Terminal
	once    sync.Once
	release func()
}

func (c *countedTerminal) Close() error {
	err := c.Terminal.Close()
	c.once.Do(c.release)
	return err
}

// serveShell runs one terminal on a stream the host opened.
func serveShell(st *mux.Stream, start TerminalStarter, logf func(string, ...any)) {
	defer func() { _ = st.Close() }()
	reply := func(r api.ShellOpened) {
		b, _ := json.Marshal(r)
		_, _ = st.Write(append(b, '\n'))
	}
	// refuse answers and lets the host read the answer before the stream ends
	// (a close that crosses unread data drops it).
	refuse := func(r api.ShellOpened) {
		reply(r)
		_ = st.CloseWrite()
		_ = st.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.Copy(io.Discard, st)
	}
	_ = st.SetReadDeadline(time.Now().Add(15 * time.Second))
	line, err := api.ReadShellLine(st)
	_ = st.SetReadDeadline(time.Time{})
	if err != nil {
		logf("mux: shell header: %v", err)
		return
	}
	if start == nil { // after the header, so that the host's write has been read
		refuse(api.ShellOpened{Unsupported: true, Error: "this machine's agent has no terminal"})
		return
	}
	var spec api.ShellOpen
	if err := json.Unmarshal(line, &spec); err != nil || len(spec.User) > 256 {
		refuse(api.ShellOpened{Error: "bad terminal request"})
		return
	}
	spec.Cols, spec.Rows = clampSize(spec.Cols, 80), clampSize(spec.Rows, 24)
	term, err := start(spec)
	if errors.Is(err, ErrTerminalUnsupported) {
		refuse(api.ShellOpened{Unsupported: true, Error: err.Error()})
		return
	}
	if err != nil {
		logf("mux: shell for %q: %v", spec.User, err)
		refuse(api.ShellOpened{Error: err.Error()})
		return
	}
	var once sync.Once
	closeTerm := func() { once.Do(func() { term.Close() }) }
	defer closeTerm()
	reply(api.ShellOpened{OK: true})

	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, api.MaxShellData)
		for {
			n, err := term.Read(buf)
			if n > 0 {
				if werr := api.WriteShellMsg(st, api.ShellData, buf[:n]); werr != nil {
					closeTerm()
					return
				}
			}
			if err != nil {
				break
			}
		}
		code, _ := term.Wait()
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], uint32(int32(code)))
		_ = api.WriteShellMsg(st, api.ShellExit, b[:])
		_ = st.CloseWrite()
	}()

	// The host's side: one goroutine reads the stream, one writes the
	// keystrokes. A write into a shell that reads nothing blocks, and the
	// reader must still see the host close the stream (st.Done) and end the
	// terminal then, or the shell and a stream slot would stay for as long as
	// the session lives.
	keys := make(chan []byte, 4)
	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		defer close(keys)
		defer closeTerm()
		buf := make([]byte, api.MaxShellData)
		for {
			typ, p, err := api.ReadShellMsg(st, buf)
			if err != nil {
				return
			}
			switch typ {
			case api.ShellData:
				if len(p) == 0 {
					continue
				}
				select {
				case keys <- append([]byte(nil), p...):
				case <-st.Done():
					return
				case <-outDone:
					return
				}
			case api.ShellResize:
				if len(p) != 4 {
					logf("mux: shell: %v", fmt.Errorf("%w: resize of %d bytes", api.ErrShellMessage, len(p)))
					return
				}
				_ = term.Resize(clampSize(int(binary.LittleEndian.Uint16(p)), 80), clampSize(int(binary.LittleEndian.Uint16(p[2:])), 24))
			default:
				logf("mux: shell: %v", fmt.Errorf("%w: type %d", api.ErrShellMessage, typ))
				return
			}
		}
	}()
	go func() {
		failed := false
		for p := range keys {
			if failed {
				continue // drain, so that the reader never waits for us
			}
			if _, err := term.Write(p); err != nil {
				failed = true
				closeTerm()
			}
		}
	}()

	<-outDone
	// The shell ended and said so: the host closes the stream (a close that
	// crosses unread data drops it, so wait for the host). If it doesn't,
	// don't hold the terminal's resources for ever.
	select {
	case <-inDone:
	case <-st.Done():
	case <-time.After(10 * time.Second):
	}
}

func clampSize(n, def int) int {
	if n <= 0 {
		return def
	}
	return min(n, 1000)
}
