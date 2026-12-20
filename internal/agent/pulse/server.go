package pulse

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Bounds. The programs of the desktop are the clients, and they are not trusted more than that: a broken or hostile one ends only
// its own connection, and cannot make the server hold more than these.
const (
	DefaultMaxClients = 32
	DefaultMaxStreams = 64
	// maxPacket bounds a command (a proplist at most 64 KiB per value, a few of them).
	maxPacket = 256 << 10
	// maxFrame bounds a frame of audio data.
	maxFrame = 1 << 20
	// maxStreamBuffer bounds one stream's queue; maxQueuedTotal all of them.
	maxStreamBuffer = 2 << 20
	maxQueuedTotal  = 32 << 20
	maxPerClient    = 16 // streams of one client
	maxRate         = 384000
	maxOutQueue     = 512 // frames waiting to be written to a client that does not read
	authTimeout     = 30 * time.Second
	writeTimeout    = 10 * time.Second
	sinkLatencyUs   = 20000
	silenceChunks   = 25 // half a second
)

// Config configures a Server.
type Config struct {
	Logf func(string, ...any)
	// User and Host are what the server says about itself (pactl info).
	User, Host string
	// MaxClients and MaxStreams default to 32 and 64.
	MaxClients, MaxStreams int
	// AllowPeer, when set, decides from the socket's peer whether it may connect (the desktop allows its user's programs).
	AllowPeer func(net.Conn) bool
}

// Server is the sound server.
type Server struct {
	cfg Config

	mu        sync.Mutex
	clients   map[*conn]struct{}
	streams   map[uint32]*stream
	nextIdx   uint32
	sinkVol   []uint32
	sinkMute  bool
	listeners map[int]func([]byte)
	nextL     int
	ln        net.Listener
	wake      chan struct{}
	mix       []float32
	out       []byte
	// queuedTotal is the bytes held in all queues; dropped counts bytes refused for want of room.
	queuedTotal int
	dropped     int64
	started     time.Time
	silent      int // chunks of silence in a row
}

// New makes a server that is not listening yet.
func New(cfg Config) *Server {
	if cfg.MaxClients <= 0 {
		cfg.MaxClients = DefaultMaxClients
	}
	if cfg.MaxStreams <= 0 {
		cfg.MaxStreams = DefaultMaxStreams
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Server{cfg: cfg, clients: map[*conn]struct{}{}, streams: map[uint32]*stream{}, nextIdx: 1,
		sinkVol: []uint32{volumeNorm, volumeNorm}, listeners: map[int]func([]byte){}, wake: make(chan struct{}, 1),
		mix: make([]float32, ChunkFrames*OutChannels), out: make([]byte, ChunkBytes), started: time.Now()}
}

// ErrInUse says another sound server owns the socket.
var ErrInUse = errors.New("another sound server is listening on the socket")

// Listen listens on the unix socket at path, in a directory of mode 0700 that it makes. A socket that nothing listens on is stale and
// is replaced; one that answers belongs to a running sound server, which is left alone (ErrInUse).
func (s *Server) Listen(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("%s is in the way and is not a socket", path)
		}
		if c, err := net.DialTimeout("unix", path, 300*time.Millisecond); err == nil {
			c.Close()
			return ErrInUse
		}
		_ = os.Remove(path)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	_ = os.Chmod(path, 0o600)
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()
	return nil
}

// Available says whether the server is listening.
func (s *Server) Available() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ln != nil
}

// Serve accepts clients until ctx ends or the listener fails, and runs the clock.
func (s *Server) Serve(ctx context.Context) {
	s.mu.Lock()
	ln := s.ln
	s.mu.Unlock()
	if ln == nil {
		return
	}
	go s.RunClock(ctx)
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				s.cfg.Logf("sound: accept: %v", err)
			}
			break
		}
		if s.cfg.AllowPeer != nil && !s.cfg.AllowPeer(nc) {
			nc.Close()
			continue
		}
		go s.ServeConn(nc)
	}
	s.closeAll()
}

func (s *Server) closeAll() {
	s.mu.Lock()
	cs := make([]*conn, 0, len(s.clients))
	for c := range s.clients {
		cs = append(cs, c)
	}
	s.mu.Unlock()
	for _, c := range cs {
		c.close()
	}
}

// AddListener registers the receiver of the mixed sound: interleaved S16LE chunks of ChunkBytes, 48 kHz stereo. deliver is called
// from the clock's goroutine, must not block and may not keep the chunk. Nothing is mixed to an output nobody listens on, but the
// clock runs and the streams play (their programs need the time).
func (s *Server) AddListener(deliver func([]byte)) (remove func()) {
	s.mu.Lock()
	id := s.nextL
	s.nextL++
	s.listeners[id] = deliver
	s.mu.Unlock()
	return func() { s.mu.Lock(); delete(s.listeners, id); s.mu.Unlock() }
}

// Stats reports what the server holds, for tests and the log.
func (s *Server) Stats() (clients, streams int, dropped int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clients), len(s.streams), s.dropped
}

func (s *Server) newIdx() uint32 {
	i := s.nextIdx
	s.nextIdx++
	if s.nextIdx == invalidIndex {
		s.nextIdx = 1
	}
	return i
}

// RunClock mixes a chunk every 20 ms while any stream exists, on a monotonic clock.
func (s *Server) RunClock(ctx context.Context) {
	for ctx.Err() == nil {
		s.mu.Lock()
		n := len(s.streams)
		s.mu.Unlock()
		if n == 0 {
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			}
			continue
		}
		next := time.Now()
		for ctx.Err() == nil {
			next = next.Add(ChunkFrames * time.Second / OutRate)
			d := time.Until(next)
			if d < -200*time.Millisecond {
				next = time.Now() // a stall: do not play catch-up
			} else if d > 0 {
				t := time.NewTimer(d)
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			}
			if !s.tick() {
				break
			}
		}
	}
}

// tick plays one chunk. It reports whether any stream is left.
func (s *Server) tick() bool {
	s.mu.Lock()
	for i := range s.mix {
		s.mix[i] = 0
	}
	any := false
	for _, st := range s.streams {
		if st.step(s.mix) {
			any = true
		}
	}
	var dl []func([]byte)
	if any && len(s.listeners) > 0 {
		gl, gr := gain(s.sinkVol[0]), gain(s.sinkVol[len(s.sinkVol)-1])
		if s.sinkMute {
			gl, gr = 0, 0
		}
		silent := true
		for i := 0; i < ChunkFrames; i++ {
			l, r := toS16(s.mix[2*i]*gl), toS16(s.mix[2*i+1]*gr)
			if l != 0 || r != 0 {
				silent = false
			}
			binary.LittleEndian.PutUint16(s.out[4*i:], uint16(l))
			binary.LittleEndian.PutUint16(s.out[4*i+2:], uint16(r))
		}
		// Silence is sent for half a second after the last sound and then not at all: the viewer's buffer runs dry and plays
		// silence by itself, and fills again when sound resumes.
		if silent {
			s.silent++
		} else {
			s.silent = 0
		}
		if s.silent <= silenceChunks {
			for _, d := range s.listeners {
				dl = append(dl, d)
			}
		}
	}
	left := len(s.streams) > 0
	s.mu.Unlock()
	for _, d := range dl {
		d(s.out)
	}
	return left
}

// ---- connections ----

type conn struct {
	s          *Server
	nc         net.Conn
	out        chan []byte
	done       chan struct{}
	once       sync.Once
	version    uint32
	authorized bool
	idx        uint32
	props      map[string]string
	sub        uint32
	streams    map[uint32]*stream
}

func (c *conn) close() { c.once.Do(func() { close(c.done); c.nc.Close() }) }

// sendPacket queues a command packet for the client. A client that does not read is closed.
func (c *conn) sendPacket(p []byte) {
	f := make([]byte, descriptorLen+len(p))
	binary.BigEndian.PutUint32(f[0:], uint32(len(p)))
	binary.BigEndian.PutUint32(f[4:], invalidIndex)
	copy(f[descriptorLen:], p)
	select {
	case c.out <- f:
	default:
		c.s.cfg.Logf("sound: a client does not read; closing it")
		c.close()
	}
}

func (c *conn) writer() {
	for {
		select {
		case <-c.done:
			return
		case f := <-c.out:
			_ = c.nc.SetWriteDeadline(time.Now().Add(writeTimeout))
			if _, err := c.nc.Write(f); err != nil {
				c.close()
				return
			}
		}
	}
}

// ServeConn serves one client until it ends. The server's lock is taken for each command.
func (s *Server) ServeConn(nc net.Conn) {
	c := &conn{s: s, nc: nc, out: make(chan []byte, maxOutQueue), done: make(chan struct{}), version: protocolVersion, props: map[string]string{}, streams: map[uint32]*stream{}}
	s.mu.Lock()
	if len(s.clients) >= s.cfg.MaxClients {
		s.mu.Unlock()
		nc.Close()
		return
	}
	s.clients[c] = struct{}{}
	c.idx = s.newIdx()
	s.mu.Unlock()
	go c.writer()
	defer func() {
		c.close()
		s.mu.Lock()
		c.cleanup()
		s.mu.Unlock()
	}()
	br := bufio.NewReaderSize(nc, 64<<10)
	_ = nc.SetReadDeadline(time.Now().Add(authTimeout))
	var buf []byte
	var d [descriptorLen]byte
	for {
		if _, err := io.ReadFull(br, d[:]); err != nil {
			return
		}
		length := binary.BigEndian.Uint32(d[0:])
		channel := binary.BigEndian.Uint32(d[4:])
		offHi, offLo := binary.BigEndian.Uint32(d[8:]), binary.BigEndian.Uint32(d[12:])
		flags := binary.BigEndian.Uint32(d[16:])
		if flags&flagSHMMask != 0 || length == 0 || length > maxFrame {
			return // shared memory is not offered; a frame that size is not sound
		}
		if channel == invalidIndex && (flags != 0 || length > maxPacket) {
			return
		}
		if cap(buf) < int(length) {
			buf = make([]byte, length)
		}
		p := buf[:length]
		if _, err := io.ReadFull(br, p); err != nil {
			return
		}
		s.mu.Lock()
		var ok bool
		if channel == invalidIndex {
			ok = c.handlePacket(p)
		} else {
			ok = true
			c.handleData(channel, int(flags&flagSeekMask), int64(uint64(offHi)<<32|uint64(offLo)), p)
		}
		auth := c.authorized
		s.mu.Unlock()
		if !ok {
			return
		}
		if auth {
			_ = nc.SetReadDeadline(time.Time{})
		}
	}
}

func (c *conn) cleanup() {
	s := c.s
	for _, st := range c.streams {
		c.removeStream(st)
	}
	if _, ok := s.clients[c]; ok {
		delete(s.clients, c)
		s.event(subClient, evClient|evRemove, c.idx)
	}
}

func (c *conn) removeStream(st *stream) {
	s := c.s
	st.release()
	delete(c.streams, st.idx)
	delete(s.streams, st.idx)
	s.event(subSinkInput, evSinkInput|evRemove, st.idx)
}

// event tells the clients that subscribed to the facility.
func (s *Server) event(mask uint32, ev uint32, idx uint32) {
	for c := range s.clients {
		if c.sub&mask != 0 && c.authorized {
			c.sendPacket(new(tagWriter).u32(cmdSubscribeEvent).u32(invalidIndex).u32(ev).u32(idx).b)
		}
	}
}

func (c *conn) handleData(channel uint32, seek int, off int64, p []byte) {
	if !c.authorized {
		return
	}
	if st := c.streams[channel]; st != nil {
		st.write(p, seek, off)
	}
}

// ---- commands ----

func (c *conn) reply(tag uint32) *tagWriter { return new(tagWriter).u32(cmdReply).u32(tag) }

func (c *conn) sendErr(tag uint32, code uint32) {
	c.sendPacket(new(tagWriter).u32(cmdError).u32(tag).u32(code).b)
}

func (c *conn) ack(tag uint32) { c.sendPacket(c.reply(tag).b) }

// sinkState is 0 (running) when a stream plays, else 1 (idle).
func (s *Server) sinkState() uint32 {
	for _, st := range s.streams {
		if st.playing && !st.corked {
			return 0
		}
	}
	return 1
}

func isOurSink(name string, set bool) bool {
	return !set || name == "" || name == "desktop" || name == "@DEFAULT_SINK@"
}

func isOurSource(name string, set bool) bool {
	return !set || name == "" || name == "desktop.monitor" || name == "@DEFAULT_SOURCE@" || name == "@DEFAULT_MONITOR@"
}

// handlePacket runs one command. It returns false when the client broke the protocol and has to go.
func (c *conn) handlePacket(p []byte) bool {
	r := newReader(p)
	cmd := r.u32()
	tag := r.u32()
	if r.err != nil {
		return false
	}
	if cmd == cmdAuth {
		return c.cmdAuth(tag, r)
	}
	if !c.authorized {
		c.sendErr(tag, errAccess)
		return true
	}
	s := c.s
	bad := func() bool { return false }
	switch cmd {
	case cmdSetClientName:
		var props map[string]string
		if c.version < 13 {
			n, _ := r.str()
			props = map[string]string{"application.name": cleanText(n)}
		} else {
			props = r.proplist()
		}
		if !r.done() {
			return bad()
		}
		isNew := c.props["application.name"] == ""
		c.props = props
		w := c.reply(tag)
		if c.version >= 13 {
			w.u32(c.idx)
		}
		c.sendPacket(w.b)
		if isNew {
			s.event(subClient, evClient|evNew, c.idx)
		} else {
			s.event(subClient, evClient|evChange, c.idx)
		}
	case cmdCreatePlaybackStream:
		return c.createPlayback(tag, r)
	case cmdDeletePlaybackStream:
		ch := r.u32()
		if !r.done() {
			return bad()
		}
		st := c.streams[ch]
		if st == nil {
			c.sendErr(tag, errNoEntity)
			return true
		}
		c.removeStream(st)
		c.ack(tag)
	case cmdLookupSink, cmdLookupSource:
		name, ok := r.str()
		if !r.done() || !ok {
			return bad()
		}
		if (cmd == cmdLookupSink && isOurSink(name, true)) || (cmd == cmdLookupSource && isOurSource(name, true)) {
			c.sendPacket(c.reply(tag).u32(0).b)
		} else {
			c.sendErr(tag, errNoEntity)
		}
	case cmdDrainPlaybackStream, cmdFlushPlaybackStream, cmdTriggerPlaybackStream, cmdPrebufPlaybackStream:
		idx := r.u32()
		if !r.done() {
			return bad()
		}
		st := c.streams[idx]
		if st == nil {
			c.sendErr(tag, errNoEntity)
			return true
		}
		switch cmd {
		case cmdDrainPlaybackStream:
			if st.queued() == 0 {
				c.ack(tag)
				return true
			}
			st.drains = append(st.drains, tag)
			st.forceStart = true
			return true
		case cmdFlushPlaybackStream:
			st.flush()
			st.topUp()
		case cmdTriggerPlaybackStream:
			st.forceStart = true
		case cmdPrebufPlaybackStream:
			st.playing = false
		}
		c.ack(tag)
	case cmdStat:
		if !r.done() {
			return bad()
		}
		c.sendPacket(c.reply(tag).u32(uint32(len(s.streams))).u32(uint32(s.queuedTotal)).u32(0).u32(0).u32(0).b)
	case cmdGetPlaybackLatency:
		idx := r.u32()
		sec, usec := r.timeval()
		if !r.done() {
			return bad()
		}
		st := c.streams[idx]
		if st == nil {
			c.sendErr(tag, errNoEntity)
			return true
		}
		now := time.Now()
		w := c.reply(tag).usec(sinkLatencyUs).usec(0).boolean(st.playing && !st.corked).
			timeval(sec, usec).timeval(uint32(now.Unix()), uint32(now.Nanosecond()/1000)).s64(st.writeIdx).s64(st.readIdx)
		if c.version >= 13 {
			w.u64(st.underrunFor).u64(st.playingFor)
		}
		c.sendPacket(w.b)
	case cmdGetServerInfo:
		if !r.done() {
			return bad()
		}
		w := c.reply(tag).str("Desktop sound server (PulseAudio protocol)").str("1").str(s.cfg.User).str(s.cfg.Host).
			sampleSpec(outSpec).str("desktop").str("desktop.monitor").u32(uint32(s.started.Unix()))
		if c.version >= 15 {
			w.channelMap([]uint8{posFL, posFR})
		}
		c.sendPacket(w.b)
	case cmdGetSinkInfo, cmdGetSourceInfo:
		idx := r.u32()
		name, set := r.str()
		if !r.done() {
			return bad()
		}
		ours := idx == 0 || (idx == invalidIndex && ((cmd == cmdGetSinkInfo && isOurSink(name, set)) || (cmd == cmdGetSourceInfo && isOurSource(name, set))))
		if (idx != invalidIndex && set) || !ours {
			c.sendErr(tag, errNoEntity)
			return true
		}
		w := c.reply(tag)
		if cmd == cmdGetSinkInfo {
			c.putSink(w)
		} else {
			c.putSource(w)
		}
		c.sendPacket(w.b)
	case cmdGetSinkInfoList, cmdGetSourceInfoList, cmdGetClientInfoList, cmdGetSinkInputInfoList:
		if !r.done() {
			return bad()
		}
		w := c.reply(tag)
		switch cmd {
		case cmdGetSinkInfoList:
			c.putSink(w)
		case cmdGetSourceInfoList:
			c.putSource(w)
		case cmdGetClientInfoList:
			for cl := range s.clients {
				if cl.authorized {
					cl.putClient(w, c.version)
				}
			}
		case cmdGetSinkInputInfoList:
			for _, st := range s.streams {
				st.put(w, c.version)
			}
		}
		c.sendPacket(w.b)
	case cmdGetModuleInfoList, cmdGetSourceOutputInfoList, cmdGetSampleInfoList, cmdGetCardInfoList:
		if !r.done() {
			return bad()
		}
		c.ack(tag)
	case cmdGetClientInfo:
		idx := r.u32()
		if !r.done() {
			return bad()
		}
		for cl := range s.clients {
			if cl.idx == idx && cl.authorized {
				w := c.reply(tag)
				cl.putClient(w, c.version)
				c.sendPacket(w.b)
				return true
			}
		}
		c.sendErr(tag, errNoEntity)
	case cmdGetSinkInputInfo:
		idx := r.u32()
		if !r.done() {
			return bad()
		}
		if st := s.streams[idx]; st != nil {
			w := c.reply(tag)
			st.put(w, c.version)
			c.sendPacket(w.b)
		} else {
			c.sendErr(tag, errNoEntity)
		}
	case cmdGetModuleInfo, cmdGetSourceOutputInfo:
		r.u32()
		if !r.done() {
			return bad()
		}
		c.sendErr(tag, errNoEntity)
	case cmdGetSampleInfo, cmdGetCardInfo:
		r.u32()
		r.str()
		if !r.done() {
			return bad()
		}
		c.sendErr(tag, errNoEntity)
	case cmdSubscribe:
		m := r.u32()
		if !r.done() {
			return bad()
		}
		if m&^subMaskAll != 0 {
			c.sendErr(tag, errInvalid)
			return true
		}
		c.sub = m
		c.ack(tag)
	case cmdSetSinkVolume, cmdSetSinkInputVolume:
		idx := r.u32()
		var name string
		var set bool
		if cmd == cmdSetSinkVolume {
			name, set = r.str()
		}
		v := r.cvolume()
		if !r.done() {
			return bad()
		}
		if len(v) == 0 || len(v) > maxChannels || !volumesValid(v) {
			c.sendErr(tag, errInvalid)
			return true
		}
		if cmd == cmdSetSinkVolume {
			if (idx != invalidIndex) == set || (idx != invalidIndex && idx != 0) || !isOurSink(name, set) {
				c.sendErr(tag, errNoEntity)
				return true
			}
			s.sinkVol = append(s.sinkVol[:0], v...)
			if len(s.sinkVol) == 1 {
				s.sinkVol = append(s.sinkVol, v[0])
			}
			s.event(subSink, evSink|evChange, 0)
		} else {
			st := s.streams[idx]
			if st == nil {
				c.sendErr(tag, errNoEntity)
				return true
			}
			st.vol = v
			s.event(subSinkInput, evSinkInput|evChange, st.idx)
		}
		c.ack(tag)
	case cmdSetSinkMute, cmdSetSinkInputMute:
		idx := r.u32()
		var name string
		var set bool
		if cmd == cmdSetSinkMute {
			name, set = r.str()
		}
		m := r.boolean()
		if !r.done() {
			return bad()
		}
		if cmd == cmdSetSinkMute {
			if (idx != invalidIndex) == set || (idx != invalidIndex && idx != 0) || !isOurSink(name, set) {
				c.sendErr(tag, errNoEntity)
				return true
			}
			s.sinkMute = m
			s.event(subSink, evSink|evChange, 0)
		} else {
			st := s.streams[idx]
			if st == nil {
				c.sendErr(tag, errNoEntity)
				return true
			}
			st.mute = m
			s.event(subSinkInput, evSinkInput|evChange, st.idx)
		}
		c.ack(tag)
	case cmdCorkPlaybackStream:
		idx := r.u32()
		b := r.boolean()
		if !r.done() {
			return bad()
		}
		st := c.streams[idx]
		if st == nil {
			c.sendErr(tag, errNoEntity)
			return true
		}
		st.corked = b
		s.event(subSinkInput, evSinkInput|evChange, st.idx)
		c.ack(tag)
	case cmdSetDefaultSink, cmdSetDefaultSource:
		name, set := r.str()
		if !r.done() || !set {
			return bad()
		}
		if (cmd == cmdSetDefaultSink && isOurSink(name, true)) || (cmd == cmdSetDefaultSource && isOurSource(name, true)) {
			c.ack(tag)
		} else {
			c.sendErr(tag, errNoEntity)
		}
	case cmdSetPlaybackStreamName:
		idx := r.u32()
		name, _ := r.str()
		if !r.done() {
			return bad()
		}
		st := c.streams[idx]
		if st == nil {
			c.sendErr(tag, errNoEntity)
			return true
		}
		st.props["media.name"] = cleanText(name)
		c.ack(tag)
	case cmdUpdatePlaybackRate:
		idx := r.u32()
		rate := r.u32()
		if !r.done() {
			return bad()
		}
		st := c.streams[idx]
		if st == nil {
			c.sendErr(tag, errNoEntity)
			return true
		}
		if rate == 0 || rate > maxRate {
			c.sendErr(tag, errInvalid)
			return true
		}
		st.ss.Rate = rate
		c.ack(tag)
	case cmdSetPlaybackBufferAttr:
		idx := r.u32()
		maxl, tl, pb, mr := r.u32(), r.u32(), r.u32(), r.u32()
		var adj, early bool
		if c.version >= 13 {
			adj = r.boolean()
		}
		if c.version >= 14 {
			early = r.boolean()
		}
		if !r.done() {
			return bad()
		}
		st := c.streams[idx]
		if st == nil {
			c.sendErr(tag, errNoEntity)
			return true
		}
		st.adjust, st.early = adj, early
		st.fixAttr(maxl, tl, pb, mr)
		w := c.reply(tag).u32(uint32(st.maxlen)).u32(uint32(st.tlen)).u32(uint32(st.prebuf)).u32(uint32(st.minreq))
		if c.version >= 13 {
			w.usec(sinkLatencyUs)
		}
		c.sendPacket(w.b)
		st.topUp()
	case cmdUpdateClientProplist, cmdUpdatePlaybackProplst:
		if cmd == cmdUpdatePlaybackProplst {
			r.u32()
		}
		r.u32() // mode
		props := r.proplist()
		if !r.done() {
			return bad()
		}
		if cmd == cmdUpdateClientProplist {
			for k, v := range props {
				if len(c.props) < maxProps {
					c.props[k] = v
				}
			}
		}
		c.ack(tag)
	case cmdRemoveClientProplist, cmdRemovePlaybackProplst:
		if cmd == cmdRemovePlaybackProplst {
			r.u32()
		}
		for r.err == nil {
			if _, ok := r.str(); !ok {
				break
			}
		}
		if !r.done() {
			return bad()
		}
		c.ack(tag)
	case cmdSuspendSink, cmdSuspendSource:
		r.u32()
		r.str()
		r.boolean()
		if !r.done() {
			return bad()
		}
		c.ack(tag)
	case cmdMoveSinkInput:
		idx := r.u32()
		sink := r.u32()
		name, set := r.str()
		if !r.done() {
			return bad()
		}
		if s.streams[idx] == nil || (sink != invalidIndex && sink != 0) || (sink != invalidIndex && set) || !isOurSink(name, set) {
			c.sendErr(tag, errNoEntity)
			return true
		}
		c.ack(tag)
	case cmdCreateRecordStream, cmdDeleteRecordStream, cmdCreateUploadStream, cmdDeleteUploadStream, cmdFinishUploadStream, cmdPlaySample, cmdRemoveSample,
		cmdSetSourceVolume, cmdSetSourceMute, cmdSetSourceOutputVolume, cmdSetSourceOutputMute, cmdKillClient, cmdKillSinkInput, cmdKillSourceOutput,
		cmdLoadModule, cmdUnloadModule, cmdGetRecordLatency, cmdCorkRecordStream, cmdFlushRecordStream, cmdSetRecordStreamName, cmdMoveSourceOutput,
		cmdSetRecordBufferAttr, cmdUpdateRecordRate, cmdUpdateRecordProplist, cmdRemoveRecordProplist, cmdSetCardProfile, cmdSetSinkPort, cmdSetSourcePort,
		cmdSetPortLatencyOffset, cmdSendObjectMessage, cmdRegisterMemfdShmid, cmdEnableSRBChannel, cmdDisableSRBChannel:
		c.sendErr(tag, errNotSupported)
	case cmdExit:
		c.sendErr(tag, errAccess)
	case cmdExtension:
		c.sendErr(tag, errNoExtension)
	default:
		c.sendErr(tag, errCommand)
	}
	return true
}

func volumesValid(v []uint32) bool {
	for _, x := range v {
		if x > volumeMax {
			return false
		}
	}
	return true
}

func (c *conn) cmdAuth(tag uint32, r *tagReader) bool {
	ver := r.u32()
	cookie := r.arbitrary()
	if !r.done() || len(cookie) != cookieLength {
		return false
	}
	if ver&0xFFFF < minVersion {
		c.sendErr(tag, errVersion)
		return true
	}
	// The socket's directory (mode 0700, the desktop's user) and the peer check are the access control; the cookie is not read. The
	// flags of the version (shared memory, memfd) are not echoed: the data comes over the socket.
	c.version = min(ver&0xFFFF, protocolVersion)
	c.authorized = true
	c.sendPacket(c.reply(tag).u32(protocolVersion).b)
	return true
}

var outSpec = sampleSpec{Format: fmtS16LE, Channels: OutChannels, Rate: OutRate}

const sinkFlags = 0x02 | 0x20 // latency, decibel volume

func (c *conn) putSink(w *tagWriter) {
	s := c.s
	w.u32(0).str("desktop").str("Desktop").sampleSpec(outSpec).channelMap([]uint8{posFL, posFR}).u32(invalidIndex).
		cvolume(s.sinkVol).boolean(s.sinkMute).u32(0).str("desktop.monitor").usec(sinkLatencyUs).str("desktop").u32(sinkFlags)
	if c.version >= 13 {
		w.proplist("device.description", "Desktop", "device.class", "sound", "device.api", "desktop").usec(sinkLatencyUs)
	}
	if c.version >= 15 {
		w.volume(volumeNorm).u32(s.sinkState()).u32(volumeNorm/655 + 1).u32(invalidIndex)
	}
	if c.version >= 16 {
		w.u32(0).nullStr()
	}
	if c.version >= 21 {
		w.u8(1).formatInfoPCM()
	}
}

func (c *conn) putSource(w *tagWriter) {
	s := c.s
	w.u32(0).str("desktop.monitor").str("Monitor of Desktop").sampleSpec(outSpec).channelMap([]uint8{posFL, posFR}).u32(invalidIndex).
		cvolume([]uint32{volumeNorm, volumeNorm}).boolean(false).u32(0).str("desktop").usec(sinkLatencyUs).str("desktop").u32(sinkFlags)
	if c.version >= 13 {
		w.proplist("device.description", "Monitor of Desktop", "device.class", "monitor").usec(sinkLatencyUs)
	}
	if c.version >= 15 {
		w.volume(volumeNorm).u32(s.sinkState()).u32(volumeNorm/655 + 1).u32(invalidIndex)
	}
	if c.version >= 16 {
		w.u32(0).nullStr()
	}
	if c.version >= 22 {
		w.u8(1).formatInfoPCM()
	}
}

func (cl *conn) putClient(w *tagWriter, version uint32) {
	w.u32(cl.idx).str(cl.props["application.name"]).u32(invalidIndex).str("native")
	if version >= 13 {
		w.proplist(propPairs(cl.props)...)
	}
}

func (st *stream) put(w *tagWriter, version uint32) {
	w.u32(st.idx).str(st.props["media.name"]).u32(invalidIndex).u32(st.c.idx).u32(0).sampleSpec(st.ss).channelMap(st.cmap).
		cvolume(st.vol).usec(0).usec(sinkLatencyUs).str("linear").str("native")
	if version >= 11 {
		w.boolean(st.mute)
	}
	if version >= 13 {
		w.proplist(propPairs(st.props)...)
	}
	if version >= 19 {
		w.boolean(st.corked)
	}
	if version >= 20 {
		w.boolean(true).boolean(true)
	}
	if version >= 21 {
		w.formatInfoPCM(st.formatProps()...)
	}
}

func (st *stream) formatProps() []string {
	return []string{"format.sample_format", `"` + formatName(st.ss.Format) + `"`, "format.rate", fmt.Sprint(st.ss.Rate), "format.channels", fmt.Sprint(st.ss.Channels)}
}

func propPairs(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, 2*len(keys))
	for _, k := range keys {
		out = append(out, k, m[k])
	}
	return out
}

func (c *conn) createPlayback(tag uint32, r *tagReader) bool {
	s := c.s
	var name string
	if c.version < 13 {
		var ok bool
		if name, ok = r.str(); !ok {
			return false
		}
	}
	ss := r.sampleSpec()
	cmap := r.channelMap()
	sinkIdx := r.u32()
	sinkName, sinkSet := r.str()
	maxl := r.u32()
	corked := r.boolean()
	tl, pb, mr := r.u32(), r.u32(), r.u32()
	r.u32() // sync id
	vol := r.cvolume()
	props := map[string]string{}
	var adjust, early, mutedSet, muted bool
	volumeSet := true
	if c.version >= 12 {
		for i := 0; i < 7; i++ {
			r.boolean() // no remap, no remix, fix format, fix rate, fix channels, no move, variable rate
		}
	}
	if c.version >= 13 {
		muted = r.boolean()
		adjust = r.boolean()
		props = r.proplist()
	}
	if c.version >= 14 {
		volumeSet = r.boolean()
		early = r.boolean()
	}
	if c.version >= 15 {
		mutedSet = r.boolean()
		r.boolean()
		r.boolean()
	}
	if c.version >= 17 {
		r.boolean() // relative volume
	}
	if c.version >= 18 {
		r.boolean() // passthrough
	}
	noPCM := false
	var formatErr uint32
	if c.version >= 21 {
		n := int(r.u8())
		var pcm *formatInfo
		for i := 0; i < n && r.err == nil; i++ {
			if f := r.formatInfo(); pcm == nil && (f.Encoding == encodingPCM || f.Encoding == encodingAny) {
				pcm = &f
			}
		}
		if n > 0 && pcm == nil {
			noPCM = true
		} else if pcm != nil {
			// The client asked by format (GStreamer's pulsesink does, and probes with a bare "pcm"): what it names wins over the
			// sample spec, which may be empty, and what it leaves open is ours to choose.
			ss, formatErr = negotiate(ss, pcm.Props)
			cmap = chooseMap(cmap, int(ss.Channels))
		}
	}
	if !r.done() {
		return false
	}
	if props == nil {
		props = map[string]string{}
	}
	if name != "" {
		props["media.name"] = cleanText(name)
	}
	_ = mutedSet
	// What the client asks for has to be something we can play. Errors are PulseAudio's.
	if noPCM {
		c.sendErr(tag, errNotSupported)
		return true
	}
	if formatErr != 0 {
		c.sendErr(tag, formatErr)
		return true
	}
	if ss.Channels == 0 || ss.Channels > 8 || ss.Rate == 0 || ss.Rate > maxRate || ss.Format > fmtS24_32BE {
		c.sendErr(tag, errInvalid)
		return true
	}
	if bytesPer(ss.Format) == 0 {
		c.sendErr(tag, errNotSupported)
		return true
	}
	if len(cmap) != int(ss.Channels) {
		c.sendErr(tag, errInvalid)
		return true
	}
	if (sinkIdx != invalidIndex && sinkIdx != 0) || (sinkIdx != invalidIndex && sinkSet) || !isOurSink(sinkName, sinkSet) {
		c.sendErr(tag, errNoEntity)
		return true
	}
	if len(vol) != int(ss.Channels) || !volumesValid(vol) || !volumeSet {
		vol = make([]uint32, ss.Channels)
		for i := range vol {
			vol[i] = volumeNorm
		}
	}
	if len(s.streams) >= s.cfg.MaxStreams || len(c.streams) >= maxPerClient {
		c.sendErr(tag, errTooLarge)
		return true
	}
	st := &stream{c: c, idx: s.newIdx(), props: props, ss: ss, cmap: cmap, frame: bytesPer(ss.Format) * int(ss.Channels), vol: vol, mute: muted,
		corked: corked, adjust: adjust, early: early}
	st.layout()
	st.fixAttr(maxl, tl, pb, mr)
	st.outstanding = st.tlen
	st.underrunFor = ^uint64(0)
	c.streams[st.idx] = st
	s.streams[st.idx] = st
	w := c.reply(tag).u32(st.idx).u32(st.idx).u32(uint32(st.outstanding))
	w.u32(uint32(st.maxlen)).u32(uint32(st.tlen)).u32(uint32(st.prebuf)).u32(uint32(st.minreq))
	if c.version >= 12 {
		w.sampleSpec(ss).channelMap(cmap).u32(0).str("desktop").boolean(false)
	}
	if c.version >= 13 {
		w.usec(sinkLatencyUs)
	}
	if c.version >= 21 {
		w.formatInfoPCM(st.formatProps()...)
	}
	c.sendPacket(w.b)
	s.event(subSinkInput, evSinkInput|evNew, st.idx)
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return true
}

// negotiate chooses the sample spec of a stream from the format the client named and the spec it sent. A property the format does
// not state as a plain value (it may give a range or a list) is taken from the spec when that is valid, else from the sink's. A
// plain value that cannot be played is an error: PA_ERR_INVALID, or PA_ERR_NOTSUPPORTED for a-law and mu-law.
func negotiate(ss sampleSpec, props map[string]string) (sampleSpec, uint32) {
	out := sampleSpec{Format: fmtS16LE, Channels: 2, Rate: OutRate}
	if ss.Channels >= 1 && ss.Channels <= 8 && ss.Rate >= 1 && ss.Rate <= maxRate && bytesPer(ss.Format) != 0 {
		out = ss
	}
	if v, ok := props["format.sample_format"]; ok {
		if name := strings.Trim(v, `"`); !strings.ContainsAny(v, "{[") {
			f, known := parseFormat(name)
			switch {
			case !known:
				return out, errInvalid
			case bytesPer(f) == 0:
				return out, errNotSupported
			}
			out.Format = f
		}
	}
	if v, ok := props["format.rate"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			if n < 1 || n > maxRate {
				return out, errInvalid
			}
			out.Rate = uint32(n)
		}
	}
	if v, ok := props["format.channels"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			if n < 1 || n > 8 {
				return out, errInvalid
			}
			out.Channels = uint8(n)
		}
	}
	return out, 0
}

func parseFormat(name string) (uint8, bool) {
	for f := uint8(0); f <= fmtS24_32BE; f++ {
		if formatName(f) == name {
			return f, true
		}
	}
	return 0, false
}

// chooseMap keeps the client's channel map when it fits the channels, else makes the usual one.
func chooseMap(m []uint8, channels int) []uint8 {
	if len(m) == channels {
		return m
	}
	return defaultMap(channels)
}
