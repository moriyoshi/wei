package pulse

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// tc is a client written to libpulse's behaviour: it speaks the native protocol the way libpulse does (AUTH with a version and a
// cookie, then SET_CLIENT_NAME, then streams), and keeps the events the server sends by itself.
type tc struct {
	t       *testing.T
	nc      net.Conn
	br      *bufio.Reader
	tag     uint32
	version uint32
	events  [][]byte // packets that were not the reply to what we waited for
}

// newServer returns a server with no clock: tests play with srv.tick().
func newServer(t *testing.T) *Server {
	t.Helper()
	return New(Config{Logf: t.Logf, User: "tester", Host: "box"})
}

func dial(t *testing.T, s *Server) *tc {
	t.Helper()
	a, b := net.Pipe()
	go s.ServeConn(b)
	c := &tc{t: t, nc: a, br: bufio.NewReader(a), tag: 1, version: protocolVersion}
	t.Cleanup(func() { a.Close() })
	return c
}

// connect does what pa_context_connect does.
func connect(t *testing.T, s *Server, name string) *tc {
	c := dial(t, s)
	w := new(tagWriter).u32(cmdAuth).u32(c.next()).u32(protocolVersion | 0x80000000 | 0x40000000)
	w.raw8(tagArbitrary)
	w.raw32(cookieLength)
	w.b = append(w.b, make([]byte, cookieLength)...)
	c.sendRaw(w.b)
	r := c.waitReply(c.tag - 1)
	if v := r.u32(); v != protocolVersion || !r.done() { // no SHM or memfd flag back
		t.Fatalf("auth reply version %#x", v)
	}
	w = new(tagWriter).u32(cmdSetClientName).u32(c.next()).proplist("application.name", name, "application.process.binary", "test")
	r = c.call(w)
	if idx := r.u32(); idx == 0 || !r.done() {
		t.Fatalf("client index %d", idx)
	}
	return c
}

func (c *tc) next() uint32 { c.tag++; return c.tag - 1 }

func (c *tc) sendRaw(p []byte) {
	f := make([]byte, descriptorLen+len(p))
	binary.BigEndian.PutUint32(f, uint32(len(p)))
	binary.BigEndian.PutUint32(f[4:], invalidIndex)
	copy(f[descriptorLen:], p)
	c.nc.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.nc.Write(f); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

func (c *tc) sendData(ch uint32, p []byte) {
	f := make([]byte, descriptorLen+len(p))
	binary.BigEndian.PutUint32(f, uint32(len(p)))
	binary.BigEndian.PutUint32(f[4:], ch)
	copy(f[descriptorLen:], p)
	c.nc.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.nc.Write(f); err != nil {
		c.t.Fatalf("write data: %v", err)
	}
}

// readPacket reads one packet frame, with a timeout.
func (c *tc) readPacket(d time.Duration) ([]byte, bool) {
	c.nc.SetReadDeadline(time.Now().Add(d))
	var h [descriptorLen]byte
	if _, err := io.ReadFull(c.br, h[:]); err != nil {
		return nil, false
	}
	n := binary.BigEndian.Uint32(h[:])
	p := make([]byte, n)
	if _, err := io.ReadFull(c.br, p); err != nil {
		return nil, false
	}
	return p, true
}

// waitReply reads until the reply (or error) to tag, keeping the rest as events.
func (c *tc) waitReply(tag uint32) *tagReader {
	for {
		p, ok := c.readPacket(5 * time.Second)
		if !ok {
			c.t.Fatalf("no reply to tag %d", tag)
		}
		r := newReader(p)
		cmd, tg := r.u32(), r.u32()
		if (cmd == cmdReply || cmd == cmdError) && tg == tag {
			if cmd == cmdError {
				code := r.u32()
				c.t.Fatalf("tag %d: error %d", tag, code)
			}
			return r
		}
		c.events = append(c.events, p)
	}
}

// waitErr is waitReply for a command that must fail; it returns the error code.
func (c *tc) waitErr(tag uint32) uint32 {
	for {
		p, ok := c.readPacket(5 * time.Second)
		if !ok {
			c.t.Fatalf("no reply to tag %d", tag)
		}
		r := newReader(p)
		cmd, tg := r.u32(), r.u32()
		if cmd == cmdError && tg == tag {
			return r.u32()
		}
		if cmd == cmdReply && tg == tag {
			c.t.Fatalf("tag %d: wanted an error", tag)
		}
		c.events = append(c.events, p)
	}
}

// call sends a command whose tag is the writer's second field. Commands are built with new(tagWriter).u32(cmd).u32(c.next()).
func (c *tc) call(w *tagWriter) *tagReader {
	c.sendRaw(w.b)
	return c.waitReply(binary.BigEndian.Uint32(w.b[6:]))
}

func (c *tc) callErr(w *tagWriter) uint32 {
	c.sendRaw(w.b)
	return c.waitErr(binary.BigEndian.Uint32(w.b[6:]))
}

func (c *tc) cmd(cmd uint32) *tagWriter { return new(tagWriter).u32(cmd).u32(c.next()) }

// drainEvents reads what the server has sent by itself, for a moment.
func (c *tc) drainEvents(d time.Duration) {
	for {
		p, ok := c.readPacket(d)
		if !ok {
			return
		}
		c.events = append(c.events, p)
	}
}

// takeEvents returns the events of a command and forgets them.
func (c *tc) takeEvents(cmd uint32) []*tagReader {
	var out []*tagReader
	var keep [][]byte
	for _, p := range c.events {
		r := newReader(p)
		if r.u32() == cmd {
			r.u32() // tag
			out = append(out, r)
		} else {
			keep = append(keep, p)
		}
	}
	c.events = keep
	return out
}

type attrs struct{ maxlength, tlength, prebuf, minreq uint32 }

var defAttrs = attrs{invalidIndex, invalidIndex, invalidIndex, invalidIndex}

type tstream struct {
	idx, missing                   uint32
	maxlength, tlength, prebuf, mr uint32
	ss                             sampleSpec
	cmap                           []uint8
}

// create sends CREATE_PLAYBACK_STREAM as libpulse's version 35 does.
func (c *tc) createBuild(ss sampleSpec, a attrs, corked bool, vol []uint32, name string) *tagWriter {
	if vol == nil {
		vol = make([]uint32, ss.Channels)
		for i := range vol {
			vol[i] = volumeNorm
		}
	}
	w := c.cmd(cmdCreatePlaybackStream).sampleSpec(ss).channelMap(defaultMap(int(ss.Channels))).u32(invalidIndex).nullStr().u32(a.maxlength).boolean(corked).
		u32(a.tlength).u32(a.prebuf).u32(a.minreq).u32(0).cvolume(vol)
	for i := 0; i < 7; i++ {
		w.boolean(false)
	}
	w.boolean(false).boolean(false).proplist("media.name", name, "application.name", "test")
	w.boolean(true).boolean(false)                 // volume_set, early_requests
	w.boolean(false).boolean(false).boolean(false) // muted_set, dont_inhibit_auto_suspend, fail_on_suspend
	w.boolean(false)                               // relative volume
	w.boolean(false)                               // passthrough
	// As pa_format_info_from_sample_spec does.
	w.u8(1).formatInfoPCM("format.sample_format", `"`+formatName(ss.Format)+`"`, "format.rate", fmt.Sprint(ss.Rate), "format.channels", fmt.Sprint(ss.Channels))
	return w
}

func (c *tc) create(ss sampleSpec, a attrs, corked bool, name string) tstream {
	r := c.call(c.createBuild(ss, a, corked, nil, name))
	var st tstream
	st.idx = r.u32()
	if si := r.u32(); si != st.idx {
		c.t.Fatalf("sink input %d != channel %d", si, st.idx)
	}
	st.missing = r.u32()
	st.maxlength, st.tlength, st.prebuf, st.mr = r.u32(), r.u32(), r.u32(), r.u32()
	st.ss = r.sampleSpec()
	st.cmap = r.channelMap()
	if sink := r.u32(); sink != 0 {
		c.t.Fatalf("sink %d", sink)
	}
	if n, _ := r.str(); n != "desktop" {
		c.t.Fatalf("sink name %q", n)
	}
	if r.boolean() {
		c.t.Fatal("suspended")
	}
	r.usec()
	if f := r.formatInfo(); f.Encoding != encodingPCM {
		c.t.Fatal("format")
	}
	if !r.done() {
		c.t.Fatalf("create reply: %v left over", r.err)
	}
	return st
}

var stereo48 = sampleSpec{Format: fmtS16LE, Channels: 2, Rate: 48000}

func s16le(vals ...int16) []byte {
	b := make([]byte, 2*len(vals))
	for i, v := range vals {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
	}
	return b
}

// collector gathers what the server mixes.
type collector struct {
	mu     sync.Mutex
	chunks [][]byte
}

func (s *Server) collect() *collector {
	c := &collector{}
	s.AddListener(func(b []byte) {
		c.mu.Lock()
		c.chunks = append(c.chunks, append([]byte(nil), b...))
		c.mu.Unlock()
	})
	return c
}

func (c *collector) n() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.chunks) }

// frames returns all collected frames as left/right pairs.
func (c *collector) frames() (l, r []int16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ch := range c.chunks {
		for i := 0; i+3 < len(ch); i += 4 {
			l = append(l, int16(binary.LittleEndian.Uint16(ch[i:])))
			r = append(r, int16(binary.LittleEndian.Uint16(ch[i+2:])))
		}
	}
	return
}

// settle gives the server's connection goroutines time to take what the client wrote (the pipe is synchronous, so a write that
// returned has been read; the command is handled right after).
func settle() { time.Sleep(30 * time.Millisecond) }
