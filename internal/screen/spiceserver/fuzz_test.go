package spiceserver_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
)

var (
	fuzzOnce sync.Once
	fuzzSrv  *spiceserver.Server
	fuzzComp *compositor.Compositor
)

func fuzzEnv(t *testing.T) (*spiceserver.Server, *compositor.Compositor) {
	fuzzOnce.Do(func() {
		dir, _ := os.MkdirTemp("", "spf")
		comp := compositor.New(compositor.Config{Width: 640, Height: 480, Fonts: []string{}}, nil)
		srv := spiceserver.New(comp, spiceserver.Options{})
		sock := filepath.Join(dir, "spice")
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		go comp.Run(ctx)
		go srv.Serve(ctx, l)
		c := &probe.Client{Dial: func() (net.Conn, error) { return net.Dial("unix", sock) },
			AgentCaps: append(clipCaps(), spice.AgentCapTextInput), AgentIn: make(chan probe.AgentMsg, 1<<16)}
		if err := c.Connect(); err != nil {
			t.Fatal(err)
		}
		c.StartAgent()
		time.Sleep(200 * time.Millisecond)
		go func() {
			for range c.AgentIn {
			}
		}()
		fuzzSrv, fuzzComp = srv, comp
	})
	return fuzzSrv, fuzzComp
}

// FuzzAgentMessage feeds arbitrary agent messages from the viewer to the
// session. They may be refused; they may not panic or hang.
func FuzzAgentMessage(f *testing.F) {
	f.Add(spice.AgentMsgClipboardGrab, u32(1))
	f.Add(spice.AgentMsgClipboard, append(u32(1), "text"...))
	f.Add(spice.AgentMsgClipboardRequest, u32(1))
	f.Add(spice.AgentMsgClipboardRelease, []byte{})
	f.Add(spice.AgentMsgTextPreedit, append(u32(0, 3), "abc"...))
	f.Add(spice.AgentMsgTextCommit, []byte("日本語"))
	f.Add(spice.AgentMsgMonitorsConfig, spice.EncodeAgentMonitorsConfig(0, []spice.AgentMonitor{{Width: 800, Height: 600, Depth: 32}}))
	f.Add(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(true, spice.CapWords(3, 5, 48)))
	f.Fuzz(func(t *testing.T, typ uint32, data []byte) {
		srv, _ := fuzzEnv(t)
		done := make(chan struct{})
		go func() { srv.TestAgentMessage(typ, data); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			// a clipboard request waits for the viewer for up to a few seconds
			t.Fatalf("message %#x of %d bytes did not return", typ, len(data))
		}
	})
}
