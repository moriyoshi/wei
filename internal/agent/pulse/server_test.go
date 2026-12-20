package pulse

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTagstructWireFormat(t *testing.T) {
	// Bytes as pulsecore/tagstruct.c writes them.
	w := new(tagWriter).u32(5).u8(7).str("ab").nullStr().boolean(true).boolean(false).sampleSpec(sampleSpec{Format: fmtS16LE, Channels: 2, Rate: 44100}).
		usec(1).s64(-1).channelMap([]uint8{1, 2}).cvolume([]uint32{0x10000}).volume(3)
	want := []byte{
		'L', 0, 0, 0, 5,
		'B', 7,
		't', 'a', 'b', 0,
		'N',
		'1', '0',
		'a', 3, 2, 0, 0, 0xac, 0x44,
		'U', 0, 0, 0, 0, 0, 0, 0, 1,
		'r', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
		'm', 2, 1, 2,
		'v', 1, 0, 1, 0, 0,
		'V', 0, 0, 0, 3,
	}
	if !bytes.Equal(w.b, want) {
		t.Fatalf("got  %x\nwant %x", w.b, want)
	}
	r := newReader(want)
	if r.u32() != 5 || r.u8() != 7 {
		t.Fatal("ints")
	}
	if s, ok := r.str(); s != "ab" || !ok {
		t.Fatal("str")
	}
	if _, ok := r.str(); ok {
		t.Fatal("null str")
	}
	if !r.boolean() || r.boolean() {
		t.Fatal("bool")
	}
	if ss := r.sampleSpec(); ss.Rate != 44100 || ss.Channels != 2 {
		t.Fatal("ss")
	}
	if r.usec() != 1 || r.s64() != -1 {
		t.Fatal("64")
	}
	if m := r.channelMap(); len(m) != 2 {
		t.Fatal("map")
	}
	if v := r.cvolume(); len(v) != 1 || v[0] != 0x10000 {
		t.Fatal("vol")
	}
	if r.volume() != 3 || !r.done() {
		t.Fatalf("end: %v", r.err)
	}
}

func TestTagReaderRefusesWhatIsBroken(t *testing.T) {
	for name, b := range map[string][]byte{
		"short u32":             {'L', 0, 0},
		"wrong tag":             {'B', 1},
		"string without nul":    {'t', 'a', 'b'},
		"huge arbitrary":        {'x', 0xff, 0xff, 0xff, 0xff},
		"channel map too long":  append([]byte{'m', 200}, make([]byte, 200)...),
		"proplist unterminated": {'P', 't', 'k', 0, 'L', 0, 0, 0, 2, 'x', 0, 0, 0, 2, 'v', 0},
	} {
		r := newReader(b)
		switch name {
		case "short u32", "wrong tag":
			r.u32()
		case "string without nul":
			r.str()
		case "huge arbitrary":
			r.arbitrary()
		case "channel map too long":
			r.channelMap()
		default:
			r.proplist()
		}
		if r.err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestAuthRequiredAndVersion(t *testing.T) {
	s := newServer(t)
	c := dial(t, s)
	if code := c.callErr(c.cmd(cmdGetServerInfo)); code != errAccess {
		t.Fatalf("before auth: %d", code)
	}
	w := c.cmd(cmdAuth).u32(7)
	w.raw8(tagArbitrary)
	w.raw32(cookieLength)
	w.b = append(w.b, make([]byte, cookieLength)...)
	if code := c.callErr(w); code != errVersion {
		t.Fatalf("version 7: %d", code)
	}
}

func TestInfoCommands(t *testing.T) {
	s := newServer(t)
	c := connect(t, s, "pactl")

	r := c.call(c.cmd(cmdGetServerInfo))
	r.str() // name
	r.str() // version
	if u, _ := r.str(); u != "tester" {
		t.Fatalf("user %q", u)
	}
	if h, _ := r.str(); h != "box" {
		t.Fatalf("host %q", h)
	}
	if ss := r.sampleSpec(); ss != stereo48 {
		t.Fatalf("default spec %+v", ss)
	}
	if n, _ := r.str(); n != "desktop" {
		t.Fatalf("default sink %q", n)
	}
	if n, _ := r.str(); n != "desktop.monitor" {
		t.Fatalf("default source %q", n)
	}
	r.u32()
	r.channelMap()
	if !r.done() {
		t.Fatalf("server info: %v", r.err)
	}

	// The sink list has exactly one sink, and it parses to its end the way pactl reads it.
	r = c.call(c.cmd(cmdGetSinkInfoList))
	checkSink := func(r *tagReader) {
		if r.u32() != 0 {
			t.Fatal("sink index")
		}
		if n, _ := r.str(); n != "desktop" {
			t.Fatalf("sink name %q", n)
		}
		if d, _ := r.str(); d != "Desktop" {
			t.Fatalf("description %q", d)
		}
		r.sampleSpec()
		r.channelMap()
		r.u32() // module
		if v := r.cvolume(); len(v) != 2 {
			t.Fatal("volume")
		}
		r.boolean() // mute
		r.u32()     // monitor source
		if n, _ := r.str(); n != "desktop.monitor" {
			t.Fatalf("monitor %q", n)
		}
		r.usec()
		r.str() // driver
		r.u32() // flags
		r.proplist()
		r.usec()
		r.volume()
		r.u32() // state
		r.u32() // steps
		r.u32() // card
		if r.u32() != 0 {
			t.Fatal("ports")
		}
		r.str()          // active port
		if r.u8() != 1 { // formats
			t.Fatal("formats")
		}
		r.formatInfo()
	}
	checkSink(r)
	if !r.done() {
		t.Fatalf("sink list: %v eof=%v", r.err, r.eof())
	}
	r = c.call(c.cmd(cmdGetSinkInfo).u32(invalidIndex).str("@DEFAULT_SINK@"))
	checkSink(r)
	r = c.call(c.cmd(cmdGetSinkInfo).u32(invalidIndex).nullStr())
	checkSink(r)
	if code := c.callErr(c.cmd(cmdGetSinkInfo).u32(invalidIndex).str("alsa_output.pci")); code != errNoEntity {
		t.Fatalf("unknown sink: %d", code)
	}
	r = c.call(c.cmd(cmdGetSourceInfoList))
	if r.u32() != 0 {
		t.Fatal("source index")
	}
	if n, _ := r.str(); n != "desktop.monitor" {
		t.Fatalf("source %q", n)
	}
	r = c.call(c.cmd(cmdLookupSink).str("desktop"))
	if r.u32() != 0 {
		t.Fatal("lookup")
	}
	if code := c.callErr(c.cmd(cmdLookupSource).str("mic")); code != errNoEntity {
		t.Fatalf("lookup source: %d", code)
	}
	// pactl list: the lists that are empty come back empty.
	for _, cmd := range []uint32{cmdGetModuleInfoList, cmdGetCardInfoList, cmdGetSampleInfoList, cmdGetSourceOutputInfoList, cmdGetSinkInputInfoList} {
		if r := c.call(c.cmd(cmd)); !r.done() {
			t.Fatalf("command %d: not empty", cmd)
		}
	}
	r = c.call(c.cmd(cmdGetClientInfoList))
	r.u32()
	if n, _ := r.str(); n != "pactl" {
		t.Fatalf("client %q", n)
	}
	r = c.call(c.cmd(cmdStat))
	r.u32()
	// What is not supported says so by its code, and an unknown command by its own.
	for _, cmd := range []uint32{cmdCreateRecordStream, cmdCreateUploadStream, cmdLoadModule, cmdKillClient} {
		if code := c.callErr(c.cmd(cmd)); code != errNotSupported {
			t.Errorf("command %d: error %d", cmd, code)
		}
	}
	if code := c.callErr(c.cmd(cmdMax + 7)); code != errCommand {
		t.Errorf("unknown command: %d", code)
	}
}

// An S16 stereo stream at 48 kHz plays into the output as it is.
func TestPlaysStereo48(t *testing.T) {
	s := newServer(t)
	out := s.collect()
	c := connect(t, s, "paplay")
	st := c.create(stereo48, attrs{invalidIndex, invalidIndex, 0, invalidIndex}, false, "tone")
	if st.missing != st.tlength || st.tlength == 0 {
		t.Fatalf("initial request %d, tlength %d", st.missing, st.tlength)
	}
	data := bytes.Repeat(s16le(1000, -2000), ChunkFrames*3)
	c.sendData(st.idx, data)
	settle()
	for i := 0; i < 3; i++ {
		s.tick()
	}
	l, r := out.frames()
	if len(l) != 3*ChunkFrames {
		t.Fatalf("%d frames", len(l))
	}
	for i := range l {
		if absDiff(l[i], 999) > 2 || absDiff(r[i], -1999) > 2 {
			t.Fatalf("frame %d: %d,%d", i, l[i], r[i])
		}
	}
	// The queue ran dry: the client hears about it, and nothing more is sent.
	s.tick()
	if out.n() != 3 {
		t.Fatalf("%d chunks", out.n())
	}
	c.drainEvents(50 * time.Millisecond)
	if len(c.takeEvents(cmdUnderflow)) != 1 {
		t.Fatalf("underflow events: %d", len(c.takeEvents(cmdUnderflow)))
	}
}

func absDiff(a, b int16) int { return int(math.Abs(float64(a) - float64(b))) }

func TestMixesTwoStreamsAndMonoBecomesStereo(t *testing.T) {
	s := newServer(t)
	out := s.collect()
	a := connect(t, s, "a")
	b := connect(t, s, "b")
	sa := a.create(stereo48, attrs{invalidIndex, invalidIndex, 0, invalidIndex}, false, "a")
	sb := b.create(sampleSpec{Format: fmtS16LE, Channels: 1, Rate: 48000}, attrs{invalidIndex, invalidIndex, 0, invalidIndex}, false, "b")
	a.sendData(sa.idx, bytes.Repeat(s16le(3000, 0), ChunkFrames))
	b.sendData(sb.idx, bytes.Repeat(s16le(1000), ChunkFrames))
	settle()
	s.tick()
	l, r := out.frames()
	if len(l) != ChunkFrames {
		t.Fatalf("%d frames", len(l))
	}
	if absDiff(l[100], 3999) > 3 || absDiff(r[100], 999) > 3 {
		t.Fatalf("mix: %d,%d (want 4000,1000)", l[100], r[100])
	}
}

func TestResamples44100To48000(t *testing.T) {
	s := newServer(t)
	out := s.collect()
	c := connect(t, s, "mpv")
	ss := sampleSpec{Format: fmtS16LE, Channels: 2, Rate: 44100}
	st := c.create(ss, attrs{invalidIndex, invalidIndex, 0, invalidIndex}, false, "x")
	// 100 ms of a 441 Hz sine
	const frames = 4410
	data := make([]byte, 0, frames*4)
	for i := 0; i < frames; i++ {
		v := int16(10000 * math.Sin(2*math.Pi*441*float64(i)/44100))
		data = append(data, s16le(v, v)...)
	}
	c.sendData(st.idx, data)
	settle()
	for i := 0; i < 8; i++ {
		s.tick()
	}
	l, _ := out.frames()
	// 100 ms at 48 kHz is 4800 frames, give or take the partial chunk at the end.
	if len(l) < 4800-ChunkFrames || len(l) > 4800+ChunkFrames {
		t.Fatalf("%d frames out, want about 4800", len(l))
	}
	// The pitch is 441 Hz: count zero crossings in 4700 frames (43 periods: about 86 crossings).
	cross := 0
	for i := 1; i < 4700; i++ {
		if (l[i-1] < 0) != (l[i] < 0) {
			cross++
		}
	}
	if cross < 84 || cross > 88 {
		t.Fatalf("%d zero crossings in 4700 frames: wrong pitch", cross)
	}
	var peak int16
	for _, v := range l {
		if v > peak {
			peak = v
		}
	}
	if peak < 9500 || peak > 10100 {
		t.Fatalf("peak %d", peak)
	}
}

func TestDownsamples96000(t *testing.T) {
	s := newServer(t)
	out := s.collect()
	c := connect(t, s, "x")
	st := c.create(sampleSpec{Format: fmtF32LE, Channels: 1, Rate: 96000}, attrs{invalidIndex, invalidIndex, 0, invalidIndex}, false, "x")
	data := make([]byte, 0, 9600*4)
	for i := 0; i < 9600; i++ {
		data = append(data, f32le(0.5)...)
	}
	c.sendData(st.idx, data)
	settle()
	for i := 0; i < 8; i++ {
		s.tick()
	}
	l, _ := out.frames()
	if len(l) < 4800-ChunkFrames || len(l) > 4800+ChunkFrames {
		t.Fatalf("%d frames, want about 4800 (100 ms)", len(l))
	}
	if absDiff(l[10], 16383) > 3 {
		t.Fatalf("level %d", l[10])
	}
}

func f32le(v float32) []byte {
	b := make([]byte, 4)
	u := math.Float32bits(v)
	b[0], b[1], b[2], b[3] = byte(u), byte(u>>8), byte(u>>16), byte(u>>24)
	return b
}

func TestSampleFormats(t *testing.T) {
	for _, c := range []struct {
		name string
		f    uint8
		b    []byte
		want float32
	}{
		{"u8", fmtU8, []byte{192}, 0.5},
		{"s16le", fmtS16LE, []byte{0x00, 0x40}, 0.5},
		{"s16be", fmtS16BE, []byte{0x40, 0x00}, 0.5},
		{"s32le", fmtS32LE, []byte{0, 0, 0, 0x40}, 0.5},
		{"s32be", fmtS32BE, []byte{0x40, 0, 0, 0}, 0.5},
		{"s24le", fmtS24LE, []byte{0, 0, 0x40}, 0.5},
		{"s24be", fmtS24BE, []byte{0x40, 0, 0}, 0.5},
		{"s24-32le", fmtS24_32LE, []byte{0, 0, 0x40, 0}, 0.5},
		{"s24le negative", fmtS24LE, []byte{0, 0, 0xc0}, -0.5},
		{"f32le", fmtF32LE, f32le(0.25), 0.25},
		{"f32 nan", fmtF32LE, f32le(float32(math.NaN())), 0},
	} {
		if got := sample(c.f, c.b); math.Abs(float64(got-c.want)) > 1e-4 {
			t.Errorf("%s: %v want %v", c.name, got, c.want)
		}
	}
}

func TestVolumeAndMute(t *testing.T) {
	s := newServer(t)
	out := s.collect()
	c := connect(t, s, "x")
	st := c.create(stereo48, attrs{invalidIndex, invalidIndex, 0, invalidIndex}, false, "x")
	// play makes one chunk and returns its level, and whether one was sent.
	play := func() (int16, bool) {
		before := out.n()
		c.sendData(st.idx, bytes.Repeat(s16le(20000, 20000), ChunkFrames))
		settle()
		s.tick()
		if out.n() == before {
			return 0, false
		}
		l, _ := out.frames()
		return l[len(l)-1], true
	}
	if v, ok := play(); !ok || absDiff(v, 19999) > 2 {
		t.Fatalf("plain: %d %v", v, ok)
	}
	// 50 % is a gain of 0.125 on PulseAudio's cubic scale.
	c.call(c.cmd(cmdSetSinkInputVolume).u32(st.idx).cvolume([]uint32{0x8000, 0x8000}))
	if v, ok := play(); !ok || absDiff(v, 2500) > 5 {
		t.Fatalf("stream volume: %d %v", v, ok)
	}
	c.call(c.cmd(cmdSetSinkInputVolume).u32(st.idx).cvolume([]uint32{0x10000, 0x10000}))
	c.call(c.cmd(cmdSetSinkVolume).u32(invalidIndex).str("desktop").cvolume([]uint32{0x8000, 0x8000}))
	if v, ok := play(); !ok || absDiff(v, 2500) > 5 {
		t.Fatalf("sink volume: %d %v", v, ok)
	}
	c.call(c.cmd(cmdSetSinkMute).u32(0).nullStr().boolean(true))
	if v, _ := play(); v != 0 {
		t.Fatal("a muted sink sent sound")
	}
	c.call(c.cmd(cmdSetSinkMute).u32(0).nullStr().boolean(false))
	c.call(c.cmd(cmdSetSinkInputMute).u32(st.idx).boolean(true))
	if v, _ := play(); v != 0 {
		t.Fatal("a muted stream sent sound")
	}
	// Silence is not sent for ever.
	n := out.n()
	for i := 0; i < 2*silenceChunks; i++ {
		play()
	}
	if got := out.n() - n; got > silenceChunks+1 {
		t.Fatalf("%d chunks of silence were sent", got)
	}
	// The sink reports what was set.
	r := c.call(c.cmd(cmdGetSinkInfo).u32(0).nullStr())
	r.u32()
	r.str()
	r.str()
	r.sampleSpec()
	r.channelMap()
	r.u32()
	if v := r.cvolume(); v[0] != 0x8000 {
		t.Fatalf("sink volume reads %x", v)
	}
}

func TestFlowControl(t *testing.T) {
	s := newServer(t)
	_ = s.collect()
	c := connect(t, s, "x")
	// 10 ms of target buffer is too little to be taken; a request is 5 ms.
	st := c.create(stereo48, attrs{maxlength: 8192, tlength: 4096, prebuf: 0, minreq: 1024}, false, "x")
	if st.tlength != 4096 || st.mr != 1024 || st.maxlength != 8192 {
		t.Fatalf("attrs %+v", st)
	}
	// Fill the target; nothing is asked for until the sink has taken a request's worth.
	c.sendData(st.idx, make([]byte, 4096))
	settle()
	c.drainEvents(30 * time.Millisecond)
	if n := len(c.takeEvents(cmdRequest)); n != 0 {
		t.Fatalf("%d requests while full", n)
	}
	s.tick() // 960 frames = 3840 bytes taken
	c.drainEvents(50 * time.Millisecond)
	reqs := c.takeEvents(cmdRequest)
	if len(reqs) != 1 {
		t.Fatalf("%d requests after a chunk", len(reqs))
	}
	if reqs[0].u32() != st.idx {
		t.Fatal("request for another stream")
	}
	if n := reqs[0].u32(); n < 3000 || n > 4096 {
		t.Fatalf("asked for %d bytes", n)
	}
}

func TestWritingTooMuchOverflowsAndIsBounded(t *testing.T) {
	s := newServer(t)
	c := connect(t, s, "x")
	st := c.create(stereo48, attrs{maxlength: 16384, tlength: 8192, prebuf: invalidIndex, minreq: invalidIndex}, true, "x")
	for i := 0; i < 5; i++ {
		c.sendData(st.idx, make([]byte, 16384))
	}
	settle()
	c.drainEvents(50 * time.Millisecond)
	if len(c.takeEvents(cmdOverflow)) == 0 {
		t.Fatal("no overflow event")
	}
	s.mu.Lock()
	held := s.queuedTotal
	s.mu.Unlock()
	if held > 16384 {
		t.Fatalf("holds %d bytes of a stream whose maximum is 16384", held)
	}
	if _, _, dropped := s.Stats(); dropped < 4*16384 {
		t.Fatalf("dropped %d", dropped)
	}
}

func TestPrebufStartedUnderflowAndDrain(t *testing.T) {
	s := newServer(t)
	out := s.collect()
	c := connect(t, s, "x")
	st := c.create(stereo48, attrs{invalidIndex, 40000, 20000, 4000}, false, "x")
	if st.prebuf != 20000 {
		t.Fatalf("prebuf %d", st.prebuf)
	}
	// Less than the prebuffer: nothing plays.
	c.sendData(st.idx, bytes.Repeat(s16le(5000, 5000), 2000)) // 8000 bytes
	settle()
	s.tick()
	if out.n() != 0 {
		t.Fatal("played before the prebuffer was full")
	}
	// A drain makes it play what there is, and is answered when it is out.
	w := c.cmd(cmdDrainPlaybackStream).u32(st.idx)
	c.sendRaw(w.b)
	settle()
	for i := 0; i < 3; i++ {
		s.tick()
	}
	c.waitReply(c.tag - 1)
	if len(c.takeEvents(cmdStarted)) != 1 {
		t.Fatal("no STARTED event")
	}
	if out.n() != 3 {
		t.Fatalf("%d chunks, want 3", out.n())
	}
	if len(c.takeEvents(cmdUnderflow)) != 0 {
		t.Fatal("a drained stream is not an underflow")
	}
}

func TestCorkStopsPlayingAndLatencyCountsBytes(t *testing.T) {
	s := newServer(t)
	out := s.collect()
	c := connect(t, s, "x")
	st := c.create(stereo48, attrs{invalidIndex, invalidIndex, 0, invalidIndex}, false, "x")
	c.sendData(st.idx, make([]byte, 3840*4))
	settle()
	s.tick()
	c.call(c.cmd(cmdCorkPlaybackStream).u32(st.idx).boolean(true))
	s.tick()
	s.tick()
	if out.n() != 1 {
		t.Fatalf("a corked stream played: %d chunks", out.n())
	}
	lat := func() (running bool, w, rd int64, playing uint64) {
		r := c.call(c.cmd(cmdGetPlaybackLatency).u32(st.idx).timeval(10, 20))
		r.usec()
		r.usec()
		running = r.boolean()
		if sec, us := r.timeval(); sec != 10 || us != 20 {
			t.Fatalf("the client's time was not echoed: %d %d", sec, us)
		}
		r.timeval()
		w, rd = r.s64(), r.s64()
		r.u64()
		playing = r.u64()
		if !r.done() {
			t.Fatal(r.err)
		}
		return
	}
	run, w, rd, pf := lat()
	if run || w != 3840*4 || rd != 3840 || pf != 3840 {
		t.Fatalf("latency: running=%v write=%d read=%d playing_for=%d", run, w, rd, pf)
	}
	c.call(c.cmd(cmdCorkPlaybackStream).u32(st.idx).boolean(false))
	s.tick()
	run, _, rd, _ = lat()
	if !run || rd != 3840*2 {
		t.Fatalf("after uncork: running=%v read=%d", run, rd)
	}
	// Flush drops what is queued: the read index jumps to the write index.
	c.call(c.cmd(cmdFlushPlaybackStream).u32(st.idx))
	_, w, rd, _ = lat()
	if rd != w {
		t.Fatalf("flush: read %d write %d", rd, w)
	}
	// Delete.
	c.call(c.cmd(cmdDeletePlaybackStream).u32(st.idx))
	if _, n, _ := s.Stats(); n != 0 {
		t.Fatalf("%d streams after delete", n)
	}
	if code := c.callErr(c.cmd(cmdGetPlaybackLatency).u32(st.idx).timeval(0, 0)); code != errNoEntity {
		t.Fatalf("latency of a deleted stream: %d", code)
	}
}

func TestSubscribeEvents(t *testing.T) {
	s := newServer(t)
	a := connect(t, s, "watcher")
	a.call(a.cmd(cmdSubscribe).u32(subSinkInput | subSink))
	b := connect(t, s, "player")
	st := b.create(stereo48, defAttrs, false, "x")
	b.call(b.cmd(cmdDeletePlaybackStream).u32(st.idx))
	a.drainEvents(100 * time.Millisecond)
	evs := a.takeEvents(cmdSubscribeEvent)
	if len(evs) != 2 {
		t.Fatalf("%d events", len(evs))
	}
	if e := evs[0].u32(); e != evSinkInput|evNew {
		t.Fatalf("first event %#x", e)
	}
	if evs[0].u32() != st.idx {
		t.Fatal("index")
	}
	if e := evs[1].u32(); e != evSinkInput|evRemove {
		t.Fatalf("second event %#x", e)
	}
}

func TestLimits(t *testing.T) {
	s := New(Config{Logf: t.Logf, MaxClients: 2, MaxStreams: 3})
	c := connect(t, s, "a")
	d := connect(t, s, "b")
	// A third client is not served at all.
	e := dial(t, s)
	e.nc.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := e.br.ReadByte(); err == nil {
		t.Fatal("a third client was served")
	}
	for i := 0; i < 3; i++ {
		c.create(stereo48, defAttrs, true, "x")
	}
	if code := d.callErr(d.createBuild(stereo48, defAttrs, true, nil, "x")); code != errTooLarge {
		t.Fatalf("the fourth stream: error %d", code)
	}
	// Bad requests are refused with a reason, and keep the connection.
	for name, ss := range map[string]sampleSpec{
		"no channels": {Format: fmtS16LE, Channels: 0, Rate: 48000},
		"9 channels":  {Format: fmtS16LE, Channels: 9, Rate: 48000},
		"rate zero":   {Format: fmtS16LE, Channels: 2, Rate: 0},
		"huge rate":   {Format: fmtS16LE, Channels: 2, Rate: 4000000},
		"bad format":  {Format: 99, Channels: 2, Rate: 48000},
	} {
		if code := d.callErr(d.createBuild(ss, defAttrs, true, nil, "x")); code != errInvalid {
			t.Errorf("%s: error %d", name, code)
		}
	}
	if code := d.callErr(d.createBuild(sampleSpec{Format: fmtALaw, Channels: 1, Rate: 8000}, defAttrs, true, nil, "x")); code != errNotSupported {
		t.Errorf("a-law: error %d", code)
	}
	c.call(c.cmd(cmdStat))
}

func TestBrokenClientsEndOnlyThemselves(t *testing.T) {
	s := newServer(t)
	good := connect(t, s, "good")
	out := s.collect()
	st := good.create(stereo48, attrs{invalidIndex, invalidIndex, 0, invalidIndex}, false, "x")

	closed := func(c *tc) bool {
		c.nc.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err := c.br.ReadByte()
		return err != nil
	}
	// A frame larger than allowed.
	c := dial(t, s)
	hdr := make([]byte, descriptorLen)
	hdr[0], hdr[1] = 0x7f, 0xff
	hdr[4], hdr[5], hdr[6], hdr[7] = 0xff, 0xff, 0xff, 0xff
	c.nc.Write(hdr)
	if !closed(c) {
		t.Error("an oversized frame was accepted")
	}
	// A frame that says its data is in shared memory.
	c = dial(t, s)
	hdr = make([]byte, descriptorLen)
	hdr[3] = 8
	hdr[19] = 0
	hdr[16] = 0x80
	c.nc.Write(hdr)
	if !closed(c) {
		t.Error("a shared memory frame was accepted")
	}
	// A command that is not a tagstruct.
	c = dial(t, s)
	c.sendRaw([]byte{1, 2, 3})
	if !closed(c) {
		t.Error("garbage was accepted")
	}
	// A command cut short, after the authentication.
	c = connect(t, s, "bad")
	c.sendRaw(new(tagWriter).u32(cmdSetSinkVolume).u32(c.next()).u32(0).b)
	if !closed(c) {
		t.Error("a short command was accepted")
	}
	// The good client plays on.
	good.sendData(st.idx, bytes.Repeat(s16le(100, 100), ChunkFrames))
	settle()
	s.tick()
	if out.n() != 1 {
		t.Fatal("the good client was disturbed")
	}
	// Whatever is left of the broken ones goes away.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if n, _, _ := s.Stats(); n == 1 {
			break
		}
		if time.Now().After(deadline) {
			n, _, _ := s.Stats()
			t.Fatalf("%d clients are left", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAClientThatDoesNotReadIsClosed(t *testing.T) {
	s := newServer(t)
	c := connect(t, s, "deaf")
	// Every STAT is answered, and the answers are never read.
	for i := 0; i < maxOutQueue+50; i++ {
		w := c.cmd(cmdStat)
		f := make([]byte, descriptorLen+len(w.b))
		f[3] = byte(len(w.b))
		f[4], f[5], f[6], f[7] = 0xff, 0xff, 0xff, 0xff
		copy(f[descriptorLen:], w.b)
		c.nc.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.nc.Write(f); err != nil {
			break
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if n, _, _ := s.Stats(); n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the client that does not read is still served")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestClockPlaysInRealTime(t *testing.T) {
	s := newServer(t)
	out := s.collect()
	ctx, cancel := contextWithCancel(t)
	defer cancel()
	go s.RunClock(ctx)
	c := connect(t, s, "x")
	st := c.create(stereo48, attrs{invalidIndex, invalidIndex, 0, invalidIndex}, false, "x")
	c.sendData(st.idx, make([]byte, 3840*10)) // 200 ms of silence still plays (the stream is running)
	start := time.Now()
	deadline := start.Add(3 * time.Second)
	for out.n() < 10 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		c.drainEvents(time.Millisecond)
	}
	if out.n() < 10 {
		t.Fatalf("%d chunks in 3 s", out.n())
	}
	if el := time.Since(start); el < 150*time.Millisecond || el > 600*time.Millisecond {
		t.Fatalf("10 chunks (200 ms) took %v", el)
	}
}

func TestListenReplacesStaleSocketAndRespectsLiveOne(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rt", "pulse", "native")
	a := newServer(t)
	if err := a.Listen(path); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Dir(path)); fi.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v", fi.Mode().Perm())
	}
	ctx, cancel := contextWithCancel(t)
	go a.Serve(ctx)
	// Someone else's server is there: not ours to take.
	b := newServer(t)
	if err := b.Listen(path); err != ErrInUse {
		t.Fatalf("a live socket: %v", err)
	}
	cancel()
	time.Sleep(50 * time.Millisecond)
	// A socket left behind (nobody listens) is replaced.
	l, _ := net.Listen("unix", filepath.Join(dir, "stale"))
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	c := newServer(t)
	if err := c.Listen(filepath.Join(dir, "stale")); err != nil {
		t.Fatalf("a stale socket: %v", err)
	}
	// A file in the way is not removed.
	os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o600)
	if err := newServer(t).Listen(filepath.Join(dir, "file")); err == nil {
		t.Fatal("a file was replaced")
	}
}

func TestServesOverARealSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pulse", "native")
	s := newServer(t)
	s.cfg.AllowPeer = PeerIsUser
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := contextWithCancel(t)
	defer cancel()
	go s.Serve(ctx)
	nc, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	c := &tc{t: t, nc: nc, br: newBufReader(nc), tag: 1}
	w := new(tagWriter).u32(cmdAuth).u32(c.next()).u32(protocolVersion)
	w.raw8(tagArbitrary)
	w.raw32(cookieLength)
	w.b = append(w.b, make([]byte, cookieLength)...)
	c.sendRaw(w.b)
	c.waitReply(1)
	if !s.Available() {
		t.Fatal("not available")
	}
}

func contextWithCancel(t *testing.T) (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

func newBufReader(r io.Reader) *bufio.Reader { return bufio.NewReader(r) }

// GStreamer's pulsesink probes with a stream that names a format and sends an empty sample spec, and then plays with one whose
// format names the spec. Both have to be answered with the spec that was chosen.
func TestStreamsCreatedByFormat(t *testing.T) {
	s := newServer(t)
	c := connect(t, s, "gst")
	create := func(ss sampleSpec, props ...string) *tagReader {
		w := c.cmd(cmdCreatePlaybackStream).sampleSpec(ss).channelMap(nil).u32(invalidIndex).nullStr().u32(invalidIndex).boolean(true).
			u32(invalidIndex).u32(invalidIndex).u32(invalidIndex).u32(0).cvolume(nil)
		for i := 0; i < 7; i++ {
			w.boolean(false)
		}
		w.boolean(false).boolean(true).proplist("media.name", "probe")
		w.boolean(true).boolean(false).boolean(false).boolean(false).boolean(false).boolean(false).boolean(false)
		w.u8(1).formatInfoPCM(props...)
		return c.call(w)
	}
	reply := func(r *tagReader) (sampleSpec, []uint8, formatInfo) {
		r.u32()
		r.u32()
		r.u32()
		r.u32()
		r.u32()
		r.u32()
		r.u32()
		ss := r.sampleSpec()
		m := r.channelMap()
		r.u32()
		r.str()
		r.boolean()
		r.usec()
		f := r.formatInfo()
		if !r.done() {
			t.Fatalf("reply: %v", r.err)
		}
		return ss, m, f
	}
	ss, m, f := reply(create(sampleSpec{}))
	if ss != stereo48 || len(m) != 2 || f.Encoding != encodingPCM {
		t.Fatalf("bare pcm: %+v %v %+v", ss, m, f)
	}
	ss, m, f = reply(create(sampleSpec{}, "format.sample_format", `"float32le"`, "format.rate", "22050", "format.channels", "1"))
	if ss != (sampleSpec{Format: fmtF32LE, Channels: 1, Rate: 22050}) || len(m) != 1 {
		t.Fatalf("named: %+v %v", ss, m)
	}
	if f.Props["format.rate"] != "22050" || f.Props["format.sample_format"] != `"float32le"` {
		t.Fatalf("the reply does not name what was chosen: %v", f.Props)
	}
	// A range is not a value: the sink's own is taken.
	ss, _, _ = reply(create(sampleSpec{}, "format.rate", `{ "min": 1, "max": 384000 }`))
	if ss.Rate != 48000 {
		t.Fatalf("range: %+v", ss)
	}
}
