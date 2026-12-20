package pulse

import (
	"net"
	"testing"
)

// fuzzConn makes an authorized connection with one stream, and drops what is sent to it.
func fuzzConn(t testing.TB) (*Server, *conn) {
	s := New(Config{MaxClients: 4, MaxStreams: 4})
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	c := &conn{s: s, nc: b, out: make(chan []byte, 1<<16), done: make(chan struct{}), version: protocolVersion, authorized: true,
		props: map[string]string{}, streams: map[uint32]*stream{}}
	s.clients[c] = struct{}{}
	c.idx = s.newIdx()
	return s, c
}

func seedPackets() [][]byte {
	cl := &tc{tag: 1}
	ss := sampleSpec{Format: fmtS16LE, Channels: 2, Rate: 44100}
	return [][]byte{
		cl.createBuild(ss, defAttrs, false, nil, "x").b,
		cl.cmd(cmdGetSinkInfoList).b,
		cl.cmd(cmdGetSinkInfo).u32(invalidIndex).str("desktop").b,
		cl.cmd(cmdSetSinkInputVolume).u32(1).cvolume([]uint32{0x8000, 0x8000}).b,
		cl.cmd(cmdSetSinkMute).u32(0).nullStr().boolean(true).b,
		cl.cmd(cmdSetPlaybackBufferAttr).u32(1).u32(4096).u32(2048).u32(1024).u32(512).boolean(false).boolean(false).b,
		cl.cmd(cmdSetClientName).proplist("application.name", "x").b,
		cl.cmd(cmdUpdateClientProplist).u32(0).proplist("a", "b").b,
		cl.cmd(cmdDrainPlaybackStream).u32(1).b,
		cl.cmd(cmdGetPlaybackLatency).u32(1).timeval(1, 2).b,
		cl.cmd(cmdSubscribe).u32(subMaskAll).b,
		cl.cmd(cmdCorkPlaybackStream).u32(1).boolean(true).b,
		cl.cmd(cmdUpdatePlaybackRate).u32(1).u32(22050).b,
	}
}

// FuzzPacket feeds arbitrary command packets to a connection that has a stream. Nothing may panic, and what the server holds
// stays bounded.
func FuzzPacket(f *testing.F) {
	for _, p := range seedPackets() {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p []byte) {
		s, c := fuzzConn(t)
		s.mu.Lock()
		defer s.mu.Unlock()
		// A stream to work on.
		cl := &tc{tag: 1}
		c.handlePacket(cl.createBuild(sampleSpec{Format: fmtS16LE, Channels: 2, Rate: 44100}, defAttrs, false, nil, "x").b)
		c.handlePacket(p)
		c.handlePacket(p)
		for _, st := range c.streams {
			st.write(make([]byte, 4096), seekRelative, 0)
		}
		for i := 0; i < 3; i++ {
			for _, st := range s.streams {
				st.step(s.mix)
			}
		}
		if s.queuedTotal > maxQueuedTotal || len(s.streams) > 4 {
			t.Fatalf("queued %d, streams %d", s.queuedTotal, len(s.streams))
		}
	})
}

// FuzzTagReader reads every kind of value from arbitrary bytes.
func FuzzTagReader(f *testing.F) {
	for _, p := range seedPackets() {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p []byte) {
		for k := 0; k < 12; k++ {
			r := newReader(p)
			switch k {
			case 0:
				r.u32()
				r.str()
			case 1:
				r.proplist()
			case 2:
				r.formatInfo()
			case 3:
				r.channelMap()
			case 4:
				r.cvolume()
			case 5:
				r.sampleSpec()
			case 6:
				r.arbitrary()
			case 7:
				r.timeval()
			case 8:
				r.usec()
			case 9:
				r.s64()
			case 10:
				r.boolean()
			case 11:
				r.u8()
				r.u64()
				r.volume()
			}
			if r.i > len(p) || r.i < 0 {
				t.Fatalf("read position %d of %d", r.i, len(p))
			}
		}
	})
}

// FuzzData feeds audio data of any format, length and seek to a stream.
func FuzzData(f *testing.F) {
	f.Add(uint8(fmtS16LE), uint8(2), uint32(44100), []byte{1, 2, 3, 4, 5, 6, 7})
	f.Add(uint8(fmtF32LE), uint8(1), uint32(8000), []byte{0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, format, channels uint8, rate uint32, data []byte) {
		s, c := fuzzConn(t)
		s.mu.Lock()
		defer s.mu.Unlock()
		cl := &tc{tag: 1}
		ss := sampleSpec{Format: format, Channels: channels, Rate: rate}
		c.handlePacket(cl.createBuild(ss, defAttrs, false, nil, "x").b)
		for _, st := range c.streams {
			st.write(data, seekRelative, 1<<40)
			for i := 0; i < 5; i++ {
				st.step(s.mix)
			}
		}
	})
}
