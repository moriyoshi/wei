package vdagent

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// fakeBackend is a machine's screen and clipboard in memory.
type fakeBackend struct {
	mu      sync.Mutex
	w, h    int
	sizes   [][2]int
	fail    error
	snap    func(w, h int) (int, int) // what the machine takes for a size
	seq     uint32
	text    string
	state   ClipState
	writes  []string
	started chan struct{}
	hold    chan struct{}
	pointer []pointerEvent
	// pointerHold, when set, holds Pointer until it is closed.
	pointerHold chan struct{}
}

func (f *fakeBackend) Pointer(x, y int, buttons uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pointerHold != nil {
		f.mu.Unlock()
		<-f.pointerHold
		f.mu.Lock()
	}
	f.pointer = append(f.pointer, pointerEvent{x, y, buttons})
	return nil
}

func (f *fakeBackend) SetScreen(w, h int) (int, int, error) {
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.hold != nil {
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return 0, 0, f.fail
	}
	f.sizes = append(f.sizes, [2]int{w, h})
	if f.snap != nil {
		w, h = f.snap(w, h)
	}
	f.w, f.h = w, h
	return w, h, nil
}
func (f *fakeBackend) ClipSeq() (uint32, error) { f.mu.Lock(); defer f.mu.Unlock(); return f.seq, nil }
func (f *fakeBackend) ClipRead() (string, ClipState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.text, f.state, nil
}
func (f *fakeBackend) ClipWrite(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.text, f.state = s, ClipText
	f.seq += 2
	f.writes = append(f.writes, s)
	return nil
}
func (f *fakeBackend) copy(s string, st ClipState) {
	f.mu.Lock()
	f.text, f.state = s, st
	f.seq++
	f.mu.Unlock()
}

// host is the other end of the port as QEMU's SPICE server shows it: chunks with a port number, made with the viewer's own codec.
type host struct {
	t    *testing.T
	c    net.Conn
	msgs chan message
}

func newHost(t *testing.T, o Options) (*host, *Agent, chan error) {
	a, b := net.Pipe()
	h := &host{t: t, c: b, msgs: make(chan message, 64)}
	if o.PollEvery == 0 {
		o.PollEvery = 5 * time.Millisecond
	}
	ag := New(o)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- ag.Serve(ctx, a) }()
	go func() {
		var asm assembler
		var hdr [chunkHeaderLen]byte
		data := make([]byte, maxChunkIn)
		for {
			_, n, err := readChunk(b, &hdr, data)
			if err != nil {
				close(h.msgs)
				return
			}
			ms, _ := asm.feed(data[:n])
			for _, m := range ms {
				h.msgs <- m
			}
		}
	}()
	return h, ag, done
}

func (h *host) send(port uint32, typ uint32, body []byte) {
	h.t.Helper()
	msg := spice.AgentMessage(typ, body)
	for len(msg) > 0 {
		n := min(len(msg), spice.AgentMaxData)
		c := make([]byte, 8, 8+n)
		binary.LittleEndian.PutUint32(c, port)
		binary.LittleEndian.PutUint32(c[4:], uint32(n))
		if _, err := h.c.Write(append(c, msg[:n]...)); err != nil {
			h.t.Fatal(err)
		}
		msg = msg[n:]
	}
}

func (h *host) next(typ uint32) message {
	h.t.Helper()
	for {
		select {
		case m, ok := <-h.msgs:
			if !ok {
				h.t.Fatalf("the port closed while waiting for message %d", typ)
			}
			if m.typ == typ {
				return m
			}
		case <-time.After(3 * time.Second):
			h.t.Fatalf("no message of type %d", typ)
		}
	}
}

func (h *host) none(typ uint32, d time.Duration) {
	h.t.Helper()
	deadline := time.After(d)
	for {
		select {
		case m, ok := <-h.msgs:
			if ok && m.typ == typ {
				h.t.Fatalf("an unexpected message of type %d: %x", typ, m.body)
			}
		case <-deadline:
			return
		}
	}
}

// hello does what a viewer does: it answers the agent's capabilities with its own.
func (h *host) hello(clip bool) {
	h.t.Helper()
	m := h.next(spice.AgentMsgAnnounceCapabilities)
	req, caps, err := spice.DecodeAgentCaps(m.body)
	if err != nil || !req {
		h.t.Fatalf("first message is not a capabilities request: %v %v", req, err)
	}
	if !spice.HasCap(caps, spice.AgentCapMonitorsConfig) || !spice.HasCap(caps, spice.AgentCapReply) {
		h.t.Fatalf("caps %x lack monitors config or reply", caps)
	}
	h.viewerCaps(clip)
	r := h.next(spice.AgentMsgAnnounceCapabilities)
	if req, _, _ := spice.DecodeAgentCaps(r.body); req {
		h.t.Fatal("an answer asks for an answer")
	}
}

func (h *host) viewerCaps(clip bool) {
	bits := []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapSparseMonitors}
	if clip {
		bits = append(bits, spice.AgentCapClipboard, spice.AgentCapClipboardByDemand)
	}
	h.send(portServer, spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(true, spice.CapWords(bits...)))
}

func monitors(w, h uint32) []byte {
	return spice.EncodeAgentMonitorsConfig(0, []spice.AgentMonitor{{Width: w, Height: h, Depth: 32}})
}

func replyOf(m message) (typ, status uint32) {
	return binary.LittleEndian.Uint32(m.body), binary.LittleEndian.Uint32(m.body[4:])
}

func TestAnnouncesItselfAndAnswersARequestForItsCapabilities(t *testing.T) {
	h, _, _ := newHost(t, Options{Backend: &fakeBackend{}, Clipboard: true})
	m := h.next(spice.AgentMsgAnnounceCapabilities)
	_, caps, _ := spice.DecodeAgentCaps(m.body)
	for _, bit := range []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapClipboardByDemand, spice.AgentCapFileXferDisabled} {
		if !spice.HasCap(caps, bit) {
			t.Errorf("capability %d is not announced", bit)
		}
	}
	// Selections are not on offer (Windows has one clipboard), nor is anything else we don't do.
	for _, bit := range []int{spice.AgentCapClipboardSelection, spice.AgentCapDisplayConfig, spice.AgentCapAudioVolumeSync} {
		if spice.HasCap(caps, bit) {
			t.Errorf("capability %d is announced and not done", bit)
		}
	}
	// A viewer that connects later asks again.
	h.viewerCaps(false)
	r := h.next(spice.AgentMsgAnnounceCapabilities)
	if req, _, _ := spice.DecodeAgentCaps(r.body); req {
		t.Error("the answer asks for an answer")
	}
}

func TestNoClipboardCapabilityWhenTheMachineHasNone(t *testing.T) {
	h, _, _ := newHost(t, Options{Backend: &fakeBackend{}, Clipboard: false})
	m := h.next(spice.AgentMsgAnnounceCapabilities)
	_, caps, _ := spice.DecodeAgentCaps(m.body)
	if spice.HasCap(caps, spice.AgentCapClipboardByDemand) {
		t.Error("clipboard is announced")
	}
}

func TestResizeAppliesTheSizeAndReplies(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be, Clipboard: true})
	h.hello(false)
	h.send(portServer, spice.AgentMsgMonitorsConfig, monitors(1280, 720))
	typ, st := replyOf(h.next(spice.AgentMsgReply))
	if typ != spice.AgentMsgMonitorsConfig || st != 1 {
		t.Fatalf("reply %d %d", typ, st)
	}
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.sizes) != 1 || be.sizes[0] != [2]int{1280, 720} {
		t.Fatalf("sizes %v: the monitors config has height before width", be.sizes)
	}
}

// QEMU does not give a virtio-gpu machine's monitors config to the agent: the viewer sends the size in a message of
// our own (cap 50), which is applied and needs no answer.
func TestResizeHintIsAnnouncedAppliedAndNotAnswered(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be})
	m := h.next(spice.AgentMsgAnnounceCapabilities)
	if _, caps, _ := spice.DecodeAgentCaps(m.body); !spice.HasCap(caps, spice.AgentCapResizeHint) {
		t.Fatalf("caps %x lack the resize hint", caps)
	}
	h.viewerCaps(false)
	h.next(spice.AgentMsgAnnounceCapabilities)
	h.send(portServer, spice.AgentMsgResizeHint, spice.EncodeResizeHint(1111, 777))
	waitFor(t, func() bool { be.mu.Lock(); defer be.mu.Unlock(); return len(be.sizes) == 1 })
	h.none(spice.AgentMsgReply, 100*time.Millisecond)
	be.mu.Lock()
	defer be.mu.Unlock()
	if be.sizes[0] != [2]int{1111, 777} {
		t.Fatalf("sizes %v", be.sizes)
	}
}

func TestResizeHintOutOfRangeOrTruncatedIsDropped(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be})
	h.hello(false)
	for _, b := range [][]byte{spice.EncodeResizeHint(10, 10), spice.EncodeResizeHint(0xffffffff, 600), {1, 2, 3}} {
		h.send(portServer, spice.AgentMsgResizeHint, b)
	}
	h.send(portServer, spice.AgentMsgMonitorsConfig, monitors(800, 600)) // a later message is still dealt with
	h.next(spice.AgentMsgReply)
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.sizes) != 1 {
		t.Fatalf("sizes %v", be.sizes)
	}
}

func TestResizeTheMachineCantDoIsAnErrorReply(t *testing.T) {
	be := &fakeBackend{fail: errors.New("nobody is signed in")}
	h, _, _ := newHost(t, Options{Backend: be})
	h.hello(false)
	h.send(portServer, spice.AgentMsgMonitorsConfig, monitors(800, 600))
	if _, st := replyOf(h.next(spice.AgentMsgReply)); st != 2 {
		t.Fatalf("status %d, want the error", st)
	}
}

func TestResizeOutOfRangeOrMalformedIsRefusedWithoutAskingTheMachine(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be})
	h.hello(false)
	for _, body := range [][]byte{
		monitors(20, 20),
		monitors(100000, 600),
		monitors(0, 0),
		spice.EncodeAgentMonitorsConfig(0, nil),
		{1, 0, 0, 0},                         // truncated
		{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0}, // four billion monitors
	} {
		h.send(portServer, spice.AgentMsgMonitorsConfig, body)
		if _, st := replyOf(h.next(spice.AgentMsgReply)); st != 2 {
			t.Fatalf("body %x: status %d", body, st)
		}
	}
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.sizes) != 0 {
		t.Fatalf("the machine was asked for %v", be.sizes)
	}
}

func TestResizeTheLastAskWinsAndTheReadLoopIsNotHeldUp(t *testing.T) {
	be := &fakeBackend{started: make(chan struct{}, 8), hold: make(chan struct{})}
	h, _, _ := newHost(t, Options{Backend: be})
	h.hello(false)
	h.send(portServer, spice.AgentMsgMonitorsConfig, monitors(800, 600))
	<-be.started // the first is in the machine's hands
	h.send(portServer, spice.AgentMsgMonitorsConfig, monitors(900, 700))
	h.send(portServer, spice.AgentMsgMonitorsConfig, monitors(1000, 800))
	// the agent still answers capability requests while the machine is busy
	h.viewerCaps(false)
	h.next(spice.AgentMsgAnnounceCapabilities)
	close(be.hold)
	h.next(spice.AgentMsgReply)
	h.next(spice.AgentMsgReply)
	be.mu.Lock()
	defer be.mu.Unlock()
	last := be.sizes[len(be.sizes)-1]
	if last != [2]int{1000, 800} {
		t.Fatalf("sizes %v: the last ask must be the one that is applied", be.sizes)
	}
	if len(be.sizes) > 3 {
		t.Fatalf("sizes %v", be.sizes)
	}
}

func TestNoReplyUnlessTheViewerAnnouncedReplies(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be})
	h.next(spice.AgentMsgAnnounceCapabilities)
	h.send(portServer, spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(false, spice.CapWords(spice.AgentCapMonitorsConfig)))
	h.send(portServer, spice.AgentMsgMonitorsConfig, monitors(800, 600))
	h.none(spice.AgentMsgReply, 100*time.Millisecond)
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.sizes) != 1 {
		t.Fatalf("sizes %v", be.sizes)
	}
}

func TestClipboardFromTheViewerIsAskedForAndSetOnlyAfterTheViewerAskedForSharing(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be, Clipboard: true})
	h.hello(false) // sharing off: no by-demand capability
	h.send(portServer, spice.AgentMsgClipboardGrab, spice.EncodeClipboardGrab(false, spice.ClipboardUTF8Text))
	h.none(spice.AgentMsgClipboardRequest, 100*time.Millisecond)
	h.send(portServer, spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, []byte("sneaky")))
	time.Sleep(50 * time.Millisecond)
	if len(be.writes) != 0 {
		t.Fatal("the clipboard was set with sharing off")
	}
	h.viewerCaps(true) // the switch is turned on
	h.next(spice.AgentMsgAnnounceCapabilities)
	h.send(portServer, spice.AgentMsgClipboardGrab, spice.EncodeClipboardGrab(false, spice.ClipboardUTF8Text))
	req := h.next(spice.AgentMsgClipboardRequest)
	if binary.LittleEndian.Uint32(req.body) != spice.ClipboardUTF8Text {
		t.Fatalf("request %x", req.body)
	}
	h.send(portServer, spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, []byte("héllo\nwörld")))
	waitFor(t, func() bool { be.mu.Lock(); defer be.mu.Unlock(); return len(be.writes) == 1 })
	if be.writes[0] != "héllo\nwörld" {
		t.Fatalf("set %q", be.writes[0])
	}
	// An unasked-for clipboard message is not taken.
	h.send(portServer, spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, []byte("unasked")))
	time.Sleep(50 * time.Millisecond)
	be.mu.Lock()
	n := len(be.writes)
	be.mu.Unlock()
	if n != 1 {
		t.Fatal("text nobody asked for was set")
	}
}

func TestClipboardOfTheViewerOfOtherTypesOrBadTextIsNotTaken(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be, Clipboard: true})
	h.hello(true)
	// a grab of an image: no request
	h.send(portServer, spice.AgentMsgClipboardGrab, spice.EncodeClipboardGrab(false, 2, 3))
	h.none(spice.AgentMsgClipboardRequest, 80*time.Millisecond)
	for _, data := range [][]byte{{0xff, 0xfe, 'x'}, []byte(strings.Repeat("a", MaxClipboardText+1))} {
		h.send(portServer, spice.AgentMsgClipboardGrab, spice.EncodeClipboardGrab(false, spice.ClipboardUTF8Text))
		h.next(spice.AgentMsgClipboardRequest)
		h.send(portServer, spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, data))
		time.Sleep(50 * time.Millisecond)
	}
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.writes) != 0 {
		t.Fatalf("%d writes of text that is bad", len(be.writes))
	}
}

func TestClipboardOfTheMachineIsOfferedWhenItChangesAndGivenWhenAsked(t *testing.T) {
	be := &fakeBackend{}
	be.copy("old", ClipText)
	h, _, _ := newHost(t, Options{Backend: be, Clipboard: true})
	h.hello(true)
	time.Sleep(40 * time.Millisecond) // the first look is the baseline: what was there is not offered
	h.none(spice.AgentMsgClipboardGrab, 40*time.Millisecond)
	be.copy("copied in the machine", ClipText)
	g := h.next(spice.AgentMsgClipboardGrab)
	if ts, _ := spice.DecodeClipboardGrab(false, g.body); len(ts) != 1 || ts[0] != spice.ClipboardUTF8Text {
		t.Fatalf("grab %x", g.body)
	}
	h.send(portServer, spice.AgentMsgClipboardRequest, spice.EncodeClipboardRequest(false, spice.ClipboardUTF8Text))
	d := h.next(spice.AgentMsgClipboard)
	typ, data, err := spice.DecodeClipboardData(false, d.body)
	if err != nil || typ != spice.ClipboardUTF8Text || string(data) != "copied in the machine" {
		t.Fatalf("data %d %q %v", typ, data, err)
	}
	// An image, or a secret, is not offered, and what was offered is released.
	be.copy("hunter2", ClipPrivate)
	h.next(spice.AgentMsgClipboardRelease)
	// a request for something that isn't text, or for text that has gone, is answered with nothing
	h.send(portServer, spice.AgentMsgClipboardRequest, spice.EncodeClipboardRequest(false, 2))
	if typ, _, _ := spice.DecodeClipboardData(false, h.next(spice.AgentMsgClipboard).body); typ != spice.ClipboardNone {
		t.Fatal("something was given for a type that isn't text")
	}
	h.send(portServer, spice.AgentMsgClipboardRequest, spice.EncodeClipboardRequest(false, spice.ClipboardUTF8Text))
	if typ, _, _ := spice.DecodeClipboardData(false, h.next(spice.AgentMsgClipboard).body); typ != spice.ClipboardNone {
		t.Fatal("a private text was given")
	}
}

func TestWhatTheViewerPutOnTheClipboardIsNotSentBackAsNews(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be, Clipboard: true})
	h.hello(true)
	time.Sleep(30 * time.Millisecond)
	h.send(portServer, spice.AgentMsgClipboardGrab, spice.EncodeClipboardGrab(false, spice.ClipboardUTF8Text))
	h.next(spice.AgentMsgClipboardRequest)
	h.send(portServer, spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, []byte("from the browser")))
	h.none(spice.AgentMsgClipboardGrab, 150*time.Millisecond)
}

func TestFileTransferAndOtherThingsAreNotAnswered(t *testing.T) {
	h, _, _ := newHost(t, Options{Backend: &fakeBackend{}})
	h.hello(false)
	h.send(portServer, spice.AgentMsgMouseState, make([]byte, 12))
	h.send(portServer, MsgFileXferStart, []byte("whatever"))
	h.send(portServer, 9999, []byte("x"))
	h.send(portServer, spice.AgentMsgDisplayConfig, make([]byte, 8))
	if _, st := replyOf(h.next(spice.AgentMsgReply)); st != 2 {
		t.Fatal("display config was not refused")
	}
	// and it is still alive
	h.viewerCaps(false)
	h.next(spice.AgentMsgAnnounceCapabilities)
}

func TestAMessageTooLargeIsSkippedWithoutBeingHeld(t *testing.T) {
	h, _, _ := newHost(t, Options{Backend: &fakeBackend{}})
	h.hello(false)
	// a message that says it has 3 MiB, sent in chunks of 2048
	const total = 3 << 20
	hdr := make([]byte, headerLen)
	binary.LittleEndian.PutUint32(hdr, 1)
	binary.LittleEndian.PutUint32(hdr[4:], 4242)
	binary.LittleEndian.PutUint32(hdr[16:], total)
	var wr io.Writer = h.c
	chunk := func(b []byte) {
		c := make([]byte, 8, 8+len(b))
		binary.LittleEndian.PutUint32(c, portServer)
		binary.LittleEndian.PutUint32(c[4:], uint32(len(b)))
		if _, err := wr.Write(append(c, b...)); err != nil {
			t.Fatal(err)
		}
	}
	chunk(hdr)
	pad := make([]byte, 2048)
	for sent := 0; sent < total; sent += len(pad) {
		chunk(pad)
	}
	h.send(portServer, spice.AgentMsgMonitorsConfig, monitors(800, 600))
	h.next(spice.AgentMsgReply)
}

func TestAStreamThatIsNotTheProtocolEndsTheConnection(t *testing.T) {
	for name, bad := range map[string][]byte{
		"protocol 7":      u32s(7, 6, 0, 0, 0),
		"absurd size":     u32s(1, 6, 0, 0, 0xffffffff),
		"chunk too large": nil,
	} {
		t.Run(name, func(t *testing.T) {
			h, _, done := newHost(t, Options{Backend: &fakeBackend{}})
			h.next(spice.AgentMsgAnnounceCapabilities)
			var c []byte
			if bad == nil {
				c = u32s(portServer, 1<<30)
			} else {
				c = append(u32s(portServer, uint32(len(bad))), bad...)
			}
			go h.c.Write(c)
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("no error")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the connection did not end")
			}
		})
	}
}

func TestAMessageSplitOverChunksAndTwoMessagesInOne(t *testing.T) {
	var a assembler
	m := spice.AgentMessage(77, []byte("0123456789"))
	m2 := spice.AgentMessage(78, nil)
	all := append(append([]byte{}, m...), m2...)
	var got []message
	for i := 0; i < len(all); i += 3 {
		ms, err := a.feed(all[i:min(i+3, len(all))])
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, ms...)
	}
	if len(got) != 2 || got[0].typ != 77 || string(got[0].body) != "0123456789" || got[1].typ != 78 || len(got[1].body) != 0 {
		t.Fatalf("%+v", got)
	}
	a = assembler{}
	got, _ = a.feed(all)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestOurEncodingIsTheViewersDecoding(t *testing.T) {
	// what we send is read by the viewer's codec
	c := encode(spice.AgentMsgClipboard, append(u32s(1), "hi"...))
	var a assembler
	var ms []message
	for _, ch := range c {
		ms, _ = a.feed(ch[chunkHeaderLen:])
	}
	if len(ms) != 1 {
		t.Fatal("no message")
	}
	if typ, data, err := spice.DecodeClipboardData(false, ms[0].body); err != nil || typ != 1 || string(data) != "hi" {
		t.Fatalf("%d %q %v", typ, data, err)
	}
	// a long message is chunked at 2048 bytes and every chunk is for the viewer's port
	long := encode(spice.AgentMsgClipboard, make([]byte, 10000))
	for i, ch := range long {
		if binary.LittleEndian.Uint32(ch) != portClient || len(ch)-chunkHeaderLen > maxChunkData {
			t.Fatalf("chunk %d: port %d, %d bytes", i, binary.LittleEndian.Uint32(ch), len(ch))
		}
	}
	req, w, err := parseCaps(capsBody(true, CapMonitorsConfig, CapFileXferDisabled))
	if err != nil || !req || !hasCap(w, 1) || !hasCap(w, 13) || hasCap(w, 3) {
		t.Fatal(w, err)
	}
	if ww, hh, err := monitorsFirst(monitors(1234, 567)); err != nil || ww != 1234 || hh != 567 {
		t.Fatal(ww, hh, err)
	}
}

func TestRunStandsAsideWhenThePortIsHeldAndLogsOnce(t *testing.T) {
	var mu sync.Mutex
	var logs []string
	ag := New(Options{Backend: &fakeBackend{}, Logf: func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, f)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	opens := 0
	ag.Run(ctx, func() (io.ReadWriteCloser, error) { opens++; return nil, errors.New("access denied") }, 10*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if opens < 3 {
		t.Fatalf("opened %d times", opens)
	}
	if len(logs) != 1 {
		t.Fatalf("%d log lines for the same failure: %v", len(logs), logs)
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func mouseBody(x, y, buttons uint32) []byte {
	b := make([]byte, 13) // x, y, buttons and the display, as spice-server writes it
	binary.LittleEndian.PutUint32(b, x)
	binary.LittleEndian.PutUint32(b[4:], y)
	binary.LittleEndian.PutUint32(b[8:], buttons)
	return b
}

// spice-server hands the pointer of a client-mode console to the agent as soon as one has the channel open, and to
// nobody else: an agent that does nothing with it leaves the pointer dead (JOURNAL 2026-12-20, the mouse that stopped).
func TestPointerStateIsGivenToTheBackend(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be})
	h.hello(false)
	h.send(portServer, spice.AgentMsgMouseState, mouseBody(100, 50, 0))
	h.send(portServer, spice.AgentMsgMouseState, mouseBody(100, 50, ButtonLeft))
	h.send(portServer, spice.AgentMsgMouseState, mouseBody(100, 50, 0))
	waitFor(t, func() bool { be.mu.Lock(); defer be.mu.Unlock(); return len(be.pointer) == 3 })
	be.mu.Lock()
	defer be.mu.Unlock()
	if be.pointer[1] != (pointerEvent{100, 50, ButtonLeft}) || be.pointer[2].buttons != 0 {
		t.Fatalf("%v", be.pointer)
	}
}

func TestPointerMovesAreJoinedButClicksAreNot(t *testing.T) {
	be := &fakeBackend{pointerHold: make(chan struct{})}
	h, _, _ := newHost(t, Options{Backend: be})
	h.hello(false)
	h.send(portServer, spice.AgentMsgMouseState, mouseBody(1, 1, 0)) // taken by the backend, which waits
	waitFor(t, func() bool { return true })
	time.Sleep(50 * time.Millisecond)
	for i := uint32(2); i < 200; i++ { // a flood of moves
		h.send(portServer, spice.AgentMsgMouseState, mouseBody(i, i, 0))
	}
	h.send(portServer, spice.AgentMsgMouseState, mouseBody(300, 300, ButtonLeft))
	h.send(portServer, spice.AgentMsgMouseState, mouseBody(300, 300, 0))
	close(be.pointerHold)
	waitFor(t, func() bool { be.mu.Lock(); defer be.mu.Unlock(); return len(be.pointer) >= 4 })
	time.Sleep(50 * time.Millisecond)
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.pointer) != 4 { // the first, the last move, the press and the release
		t.Fatalf("%d events: %v", len(be.pointer), be.pointer)
	}
	if be.pointer[1] != (pointerEvent{199, 199, 0}) || be.pointer[2].buttons != ButtonLeft || be.pointer[3].buttons != 0 {
		t.Fatalf("%v", be.pointer)
	}
}

func TestPointerOutOfRangeOrTruncatedIsDropped(t *testing.T) {
	be := &fakeBackend{}
	h, _, _ := newHost(t, Options{Backend: be})
	h.hello(false)
	h.send(portServer, spice.AgentMsgMouseState, mouseBody(0xffffffff, 5, 0))
	h.send(portServer, spice.AgentMsgMouseState, []byte{1, 2, 3})
	h.send(portServer, spice.AgentMsgMouseState, mouseBody(7, 8, 0))
	waitFor(t, func() bool { be.mu.Lock(); defer be.mu.Unlock(); return len(be.pointer) == 1 })
	be.mu.Lock()
	defer be.mu.Unlock()
	if be.pointer[0] != (pointerEvent{7, 8, 0}) {
		t.Fatalf("%v", be.pointer)
	}
}
