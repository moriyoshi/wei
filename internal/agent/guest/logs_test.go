package guest

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/journal"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// feedRunner is a journal that has n entries of size bytes, written as fast as
// they are taken, and then waits.
type feedRunner struct {
	n, size int
	started atomic.Int32
	closed  atomic.Int32
	written atomic.Int32
}

func (f *feedRunner) Unavailable() string { return "" }
func (f *feedRunner) BootID() string      { return "boot" }
func (f *feedRunner) Tail(context.Context) (*journal.Entry, error) {
	return nil, nil
}
func (f *feedRunner) Follow(ctx context.Context, a journal.Args) (journal.Proc, error) {
	f.started.Add(1)
	pr, pw := io.Pipe()
	p := &feedProc{pr: pr, pw: pw, done: make(chan struct{}), f: f}
	go func() {
		defer close(p.done)
		defer pw.Close()
		for i := 0; i < f.n; i++ {
			msg := strings.Repeat("x", f.size)
			b := []byte(fmt.Sprintf("__CURSOR=s=aa;i=%x;b=bb;m=1;t=1;x=1\n__REALTIME_TIMESTAMP=%d\n__SEQNUM=%d\n__SEQNUM_ID=aa\n_BOOT_ID=bb\nMESSAGE", i+1, 1_700_000_000_000_000+int64(i), i+1))
			b = append(b, '\n')
			var sz [8]byte
			binary.LittleEndian.PutUint64(sz[:], uint64(len(msg)))
			b = append(b, sz[:]...)
			b = append(b, msg...)
			b = append(b, "\n\n"...)
			if _, err := pw.Write(b); err != nil {
				return
			}
			f.written.Add(1)
		}
		<-ctx.Done()
	}()
	return p, nil
}

type feedProc struct {
	pr   *io.PipeReader
	pw   *io.PipeWriter
	done chan struct{}
	f    *feedRunner
	once sync.Once
}

func (p *feedProc) Read(b []byte) (int, error) { return p.pr.Read(b) }
func (p *feedProc) Wait() (string, error)      { return "", nil }
func (p *feedProc) Close() {
	p.once.Do(func() { p.f.closed.Add(1) })
	_ = p.pw.Close()
	_ = p.pr.Close()
}

func logsSession(t *testing.T, run journal.Runner) *mux.Session {
	t.Helper()
	guestIn, hostIn := io.Pipe()
	guestOut, hostOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunMux(ctx, guestIn, nopWriteCloser{hostOut}, MuxOptions{Version: "t", Logs: run,
			Dial: func() (net.Conn, error) { return nil, errors.New("no agent in this test") }})
		hostOut.Close()
		close(done)
	}()
	sess, err := mux.Client(guestOut, hostIn, closerOf(hostIn), mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if !api.HasCapability(sess.Peer.Features, api.CapLogs) {
		t.Fatalf("the program does not offer logs: %v", sess.Peer.Features)
	}
	t.Cleanup(func() { sess.Close(); cancel(); <-done })
	return sess
}

type logsHost struct {
	st *mux.Stream
	br *bufio.Reader
}

func openLogs(t *testing.T, sess *mux.Session, open api.LogsOpen) *logsHost {
	t.Helper()
	st, err := sess.Open(context.Background(), api.MuxTargetLogs)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(open)
	if _, err := st.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	return &logsHost{st: st, br: bufio.NewReader(st)}
}

func (h *logsHost) next(t *testing.T) (api.LogsMsg, int) {
	t.Helper()
	h.st.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := h.br.ReadBytes('\n')
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	var m api.LogsMsg
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	return m, len(line)
}

func (h *logsHost) ack(t *testing.T, n int64) {
	t.Helper()
	b, _ := json.Marshal(api.LogsAck{Ack: n})
	if _, err := h.st.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func TestLogsStreamCarriesEntriesAndTheHostPacesIt(t *testing.T) {
	run := &feedRunner{n: 500, size: 8 << 10}
	sess := logsSession(t, run)
	h := openLogs(t, sess, api.LogsOpen{V: 1, FromStart: true, Window: 64 << 10})
	m, n := h.next(t)
	if m.T != api.LogsHello || m.Reader != "systemd journal" {
		t.Fatalf("%+v", m)
	}
	total := n
	got := 0
	// Without acknowledgements the agent stops after the window.
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) && total < 200<<10 {
		h.st.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		line, err := h.br.ReadBytes('\n')
		if err != nil {
			break
		}
		total += len(line)
		got++
	}
	if total > 64<<10+20<<10 || got < 3 {
		t.Fatalf("%d bytes and %d entries before the first acknowledgement, with a window of 64 KiB", total, got)
	}
	if w := run.written.Load(); w > int32(got)+8 {
		t.Errorf("the journal gave %d entries (%d sent): the agent kept reading while the host took none", w, got)
	}
	// Acknowledged, it goes on, in order, to the end.
	h.st.SetReadDeadline(time.Time{})
	acked := int64(total)
	h.ack(t, acked)
	seq := got
	for seq < 500 {
		m, n := h.next(t)
		total += n
		if m.T == api.LogsEntry {
			seq++
			if len(m.Msg) != 8<<10 {
				t.Fatalf("a message of %d bytes", len(m.Msg))
			}
			if m.C == "" {
				t.Fatal("no cursor")
			}
		}
		if int64(total)-acked > 16<<10 {
			h.ack(t, int64(total))
			acked = int64(total)
		}
	}
	// The host closing the stream ends journalctl.
	h.st.Close()
	waitUntil(t, func() bool { return run.closed.Load() >= 1 }, "journalctl to end with the stream")
}

func TestOnlyOneLogsStreamAtATime(t *testing.T) {
	run := &feedRunner{n: 0}
	sess := logsSession(t, run)
	h1 := openLogs(t, sess, api.LogsOpen{V: 1})
	if m, _ := h1.next(t); m.T != api.LogsHello {
		t.Fatalf("%+v", m)
	}
	h2 := openLogs(t, sess, api.LogsOpen{V: 1})
	if m, _ := h2.next(t); m.T != api.LogsState || m.State != "failing" {
		t.Errorf("%+v", m)
	}
	h1.st.Close()
	waitUntil(t, func() bool { return logsStreams.Load() == 0 }, "the first stream to end")
	h3 := openLogs(t, sess, api.LogsOpen{V: 1})
	if m, _ := h3.next(t); m.T != api.LogsHello {
		t.Errorf("a stream after the first ended: %+v", m)
	}
}

func TestALogsStreamWithAnotherVersionIsRefusedInWords(t *testing.T) {
	sess := logsSession(t, &feedRunner{})
	h := openLogs(t, sess, api.LogsOpen{V: 99})
	if m, _ := h.next(t); m.T != api.LogsState || !strings.Contains(m.Reason, "version") {
		t.Errorf("%+v", m)
	}
}

func TestALogsStreamWithoutAJournalSaysSo(t *testing.T) {
	sess := logsSession(t, &journal.ExecRunner{Journalctl: "/nonexistent/journalctl", Dirs: []string{"/nonexistent"}})
	h := openLogs(t, sess, api.LogsOpen{V: 1})
	m, _ := h.next(t)
	if m.T != api.LogsState || m.State != "no_journal" || m.Reason == "" {
		t.Errorf("%+v", m)
	}
}
