package host

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/journal"
)

// stubJournal gives n entries and then waits for the end.
type stubJournal struct {
	n       int
	started atomic.Int32
	closed  atomic.Int32
}

func (s *stubJournal) Unavailable() string                          { return "" }
func (s *stubJournal) BootID() string                               { return "bb" }
func (s *stubJournal) Tail(context.Context) (*journal.Entry, error) { return nil, nil }
func (s *stubJournal) Follow(ctx context.Context, _ journal.Args) (journal.Proc, error) {
	s.started.Add(1)
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		for i := 1; i <= s.n; i++ {
			msg := fmt.Sprintf("entry %d", i)
			b := []byte(fmt.Sprintf("__CURSOR=s=aa;i=%x;b=bb;m=1;t=1;x=1\n__REALTIME_TIMESTAMP=%d\n__SEQNUM=%d\n__SEQNUM_ID=aa\n_BOOT_ID=bb\nMESSAGE\n", i, 1_700_000_000_000_000+int64(i), i))
			var sz [8]byte
			binary.LittleEndian.PutUint64(sz[:], uint64(len(msg)))
			b = append(append(append(b, sz[:]...), msg...), "\n\n"...)
			if _, err := pw.Write(b); err != nil {
				return
			}
		}
		<-ctx.Done()
	}()
	return &stubProc{pr: pr, s: s}, nil
}

type stubProc struct {
	pr *io.PipeReader
	s  *stubJournal
}

func (p *stubProc) Read(b []byte) (int, error) { return p.pr.Read(b) }
func (p *stubProc) Wait() (string, error)      { return "", nil }
func (p *stubProc) Close()                     { p.s.closed.Add(1); _ = p.pr.Close() }

func TestOpenLogsOverTheSession(t *testing.T) {
	g := newRealGuest(t)
	g.journal = &stubJournal{n: 5}
	c := muxClient(t, g, "")
	lc, err := c.OpenLogs(bg(), api.LogsOpen{FromStart: true})
	if err != nil {
		t.Fatal(err)
	}
	defer lc.Close()
	m, n, err := lc.Next()
	if err != nil || m.T != api.LogsHello || n == 0 {
		t.Fatalf("%+v %v", m, err)
	}
	var texts []string
	for len(texts) < 5 {
		m, _, err := lc.Next()
		if err != nil {
			t.Fatal(err)
		}
		if m.T == api.LogsEntry {
			texts = append(texts, m.Msg)
		}
	}
	if strings.Join(texts, ",") != "entry 1,entry 2,entry 3,entry 4,entry 5" {
		t.Errorf("%v", texts)
	}
	if err := lc.Ack(); err != nil {
		t.Error(err)
	}
	// One exec for the session, and none for the logs.
	if g.muxExecs.Load() != 1 || g.execs.Load() != 1 {
		t.Errorf("execs %d, mux %d", g.execs.Load(), g.muxExecs.Load())
	}
}

// An upgrade of the agent retires the session: the logs stream ends with it, so that the
// follower opens one on the new session.
func TestRetiringTheSessionEndsTheLogsStream(t *testing.T) {
	g := newRealGuest(t)
	sj := &stubJournal{}
	g.journal = sj
	c := muxClient(t, g, "")
	lc, err := c.OpenLogs(bg(), api.LogsOpen{})
	if err != nil {
		t.Fatal(err)
	}
	if m, _, err := lc.Next(); err != nil || m.T != api.LogsHello {
		t.Fatalf("%+v %v", m, err)
	}
	c.RetireSession(0, "upgrade")
	done := make(chan error, 1)
	go func() {
		for {
			if _, _, err := lc.Next(); err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived the session")
	}
	waitFor(t, func() bool { return sj.closed.Load() == sj.started.Load() })
}

func TestOpenLogsWithTheSessionOffIsUnsupported(t *testing.T) {
	g := newRealGuest(t)
	c := NewClient(g, "i", Options{Mux: MuxOff})
	t.Cleanup(c.Close)
	if _, err := c.OpenLogs(bg(), api.LogsOpen{}); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Errorf("%v", err)
	}
}

// Other traffic of a Linux machine goes through an exec each when the session is on automatic, but the logs
// are a stream that lives as long as the machine does: they open the session even then, and exec stays for the rest.
func TestOpenLogsOpensTheSessionEvenOnAutomaticForLinux(t *testing.T) {
	g := newRealGuest(t)
	g.journal = &stubJournal{n: 1}
	c := NewClient(g, "i", Options{Mux: MuxAuto, MuxLossDelay: 30 * time.Millisecond})
	t.Cleanup(c.Close)
	c.guestOS = func(context.Context) (api.GuestOS, error) { return api.OSLinux, nil }
	lc, err := c.OpenLogs(bg(), api.LogsOpen{FromStart: true})
	if err != nil {
		t.Fatal(err)
	}
	defer lc.Close()
	if m, _, err := lc.Next(); err != nil || m.T != api.LogsHello {
		t.Fatalf("%+v %v", m, err)
	}
	if g.muxExecs.Load() != 1 {
		t.Errorf("the session was not opened: %d", g.muxExecs.Load())
	}
}
