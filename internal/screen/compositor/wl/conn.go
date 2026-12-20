package wl

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
)

// Resource is one protocol object of one client.
type Resource struct {
	ID      uint32
	Iface   *Interface
	Version uint32
	Client  *Client
	// Impl handles the requests; it must implement the generated <Iface>Handler.
	Impl any
	// OnDestroy runs once when the object goes away (destructor request or
	// disconnect).
	OnDestroy func()
	dead      bool
}

func (r *Resource) newEvent(op uint16) *Encoder { return newEncoder(r.ID, op) }

// Dead reports whether the object was destroyed.
func (r *Resource) Dead() bool { return r == nil || r.dead }

// Destroy removes the object. Use for server-initiated removal; destructor
// requests call it for you.
func (r *Resource) destroy() { r.Destroy() }

func (r *Resource) Destroy() {
	if r.dead {
		return
	}
	r.dead = true
	if r.OnDestroy != nil {
		f := r.OnDestroy
		r.OnDestroy = nil
		f()
	}
	c := r.Client
	if c.objects[r.ID] == r {
		delete(c.objects, r.ID)
		if r.ID < ServerIDStart && !c.closing {
			WlDisplayDeleteId(c.Display, r.ID)
		}
	}
}

// PostError sends a fatal protocol error and disconnects the client.
func (r *Resource) PostError(code uint32, format string, a ...any) {
	r.Client.postError(r, code, fmt.Sprintf(format, a...))
}

// Limits bound what a client may make us hold.
type Limits struct {
	MaxClients  int
	MaxObjects  int // per client
	MaxOutBytes int // queued, unsent, per client
	MaxEventsQ  int
}

// DefaultLimits are used when a Server is made with zero Limits.
var DefaultLimits = Limits{MaxClients: 64, MaxObjects: 20000, MaxOutBytes: 8 << 20, MaxEventsQ: 256}

type chunk struct {
	data []byte
	fds  []int
}

// Client is one connection.
type Client struct {
	Server  *Server
	Seq     int
	Data    any // owned by the compositor
	Display *Resource
	PID     int32
	UID     uint32

	conn    *net.UnixConn
	objects map[uint32]*Resource
	nextSrv uint32
	fdq     []int
	closing bool

	outMu    sync.Mutex
	out      []chunk
	outBytes int
	outSig   chan struct{}
	dead     chan struct{}
	killOnce sync.Once
	killed   atomic.Bool
	// Sent counts bytes written to the socket.
	Sent atomic.Int64
}

// Kill disconnects the client; the disconnect event follows through the
// event channel.
func (c *Client) Kill() {
	c.killOnce.Do(func() {
		c.killed.Store(true)
		close(c.dead)
		if c.conn != nil {
			_ = c.conn.Close()
		}
	})
}

// NewResource makes a client-id object.
func (c *Client) NewResource(id uint32, iface string, version uint32) (*Resource, error) {
	i := Interfaces[iface]
	if i == nil {
		return nil, fmt.Errorf("unknown interface %q", iface)
	}
	if id == 0 || id >= ServerIDStart {
		return nil, fmt.Errorf("bad object id %d", id)
	}
	if _, ok := c.objects[id]; ok {
		return nil, fmt.Errorf("object id %d in use", id)
	}
	if len(c.objects) >= c.Server.Limits.MaxObjects {
		return nil, errors.New("too many objects")
	}
	if version == 0 || int(version) > i.Version {
		version = uint32(i.Version)
	}
	r := &Resource{ID: id, Iface: i, Version: version, Client: c}
	c.objects[id] = r
	return r, nil
}

// NewServerResource makes an object whose id the server chooses (for events
// that carry a new_id, like wl_data_device.data_offer).
func (c *Client) NewServerResource(iface string, version uint32) *Resource {
	i := Interfaces[iface]
	c.nextSrv++
	r := &Resource{ID: ServerIDStart + c.nextSrv - 1, Iface: i, Version: version, Client: c}
	c.objects[r.ID] = r
	return r
}

// Lookup finds an object by id.
func (c *Client) Lookup(id uint32) *Resource { return c.objects[id] }

// ObjectCount reports the live objects.
func (c *Client) ObjectCount() int { return len(c.objects) }

func (c *Client) send(e *Encoder) {
	data := e.finish()
	if data == nil || c.killed.Load() {
		closeFds(e.fds)
		return
	}
	if c.conn == nil { // test client
		closeFds(e.fds)
		return
	}
	c.outMu.Lock()
	if c.outBytes+len(data) > c.Server.Limits.MaxOutBytes {
		c.outMu.Unlock()
		closeFds(e.fds)
		c.Kill() // reads too slowly
		return
	}
	c.out = append(c.out, chunk{data, e.fds})
	c.outBytes += len(data)
	c.outMu.Unlock()
	select {
	case c.outSig <- struct{}{}:
	default:
	}
}

func closeFds(fds []int) {
	for _, fd := range fds {
		syscall.Close(fd)
	}
}

func (c *Client) postError(obj *Resource, code uint32, msg string) {
	if c.closing {
		return
	}
	c.closing = true
	var id *Resource = obj
	if id == nil {
		id = c.Display
	}
	if c.Display != nil {
		e := c.Display.newEvent(0)
		e.Object(id)
		e.Uint(code)
		e.String(msg)
		c.closing = false
		c.send(e)
		c.closing = true
	}
	c.Server.logf("client %d: protocol error: %s", c.Seq, msg)
	// flush then close
	go func() {
		c.flushAndKill()
	}()
}

func (c *Client) flushAndKill() {
	// give the writer a moment to drain
	for i := 0; i < 50; i++ {
		c.outMu.Lock()
		n := len(c.out)
		c.outMu.Unlock()
		if n == 0 {
			break
		}
		select {
		case <-c.dead:
			return
		case <-timeAfter(10):
		}
	}
	c.Kill()
}

func (c *Client) writer() {
	for {
		select {
		case <-c.dead:
			return
		case <-c.outSig:
		}
		for {
			c.outMu.Lock()
			if len(c.out) == 0 {
				c.outMu.Unlock()
				break
			}
			// coalesce chunks without fds
			var buf []byte
			var fds []int
			n := 0
			for _, ch := range c.out {
				if len(ch.fds) > 0 {
					if len(buf) > 0 {
						break
					}
					buf = ch.data
					fds = ch.fds
					n++
					break
				}
				buf = append(buf, ch.data...)
				n++
				if len(buf) > 64<<10 {
					break
				}
			}
			c.out = c.out[n:]
			c.outBytes -= len(buf)
			c.outMu.Unlock()
			var oob []byte
			if len(fds) > 0 {
				oob = syscall.UnixRights(fds...)
			}
			for len(buf) > 0 {
				nn, _, err := c.conn.WriteMsgUnix(buf, oob, nil)
				if nn > 0 {
					c.Sent.Add(int64(nn))
					buf = buf[nn:]
					oob = nil
				}
				if err != nil {
					closeFds(fds)
					c.Kill()
					return
				}
			}
			closeFds(fds)
		}
	}
}

// reader frames messages and hands them to the event loop.
func (c *Client) reader() {
	defer func() {
		c.Kill()
		c.Server.events <- Event{Kind: EvDisconnect, Client: c}
	}()
	buf := make([]byte, 0, 128<<10)
	tmp := make([]byte, 64<<10)
	oob := make([]byte, syscall.CmsgSpace(4*MaxQueuedFds))
	var fds []int
	for {
		n, oobn, _, _, err := c.conn.ReadMsgUnix(tmp, oob)
		if oobn > 0 {
			if msgs, e := syscall.ParseSocketControlMessage(oob[:oobn]); e == nil {
				for _, m := range msgs {
					if f, e := syscall.ParseUnixRights(&m); e == nil {
						fds = append(fds, f...)
					}
				}
			}
			if len(fds) > MaxQueuedFds {
				closeFds(fds)
				return
			}
		}
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			for {
				m, rest, ferr := Frame(buf)
				if ferr != nil {
					closeFds(fds)
					c.Server.events <- Event{Kind: EvBadFrame, Client: c, Err: ferr}
					return
				}
				if m == nil {
					break
				}
				msg := *m
				msg.Payload = append([]byte(nil), msg.Payload...)
				ev := Event{Kind: EvMessage, Client: c, Msg: msg, Fds: fds}
				fds = nil
				select {
				case c.Server.events <- ev:
				case <-c.dead:
					closeFds(ev.Fds)
					return
				}
				buf = rest
			}
			if len(buf) == 0 {
				buf = buf[:0]
			} else {
				buf = append(buf[:0], buf...)
			}
		}
		if err != nil {
			closeFds(fds)
			return
		}
	}
}

// RawMessage is a framed, undecoded message.
type RawMessage struct {
	Obj     uint32
	Op      uint16
	Payload []byte
}

// Frame cuts one message off the front of b. It returns nil if b doesn't
// hold a whole message yet, and an error if the header is invalid.
func Frame(b []byte) (*RawMessage, []byte, error) {
	if len(b) < 8 {
		return nil, b, nil
	}
	id := binary.LittleEndian.Uint32(b)
	w := binary.LittleEndian.Uint32(b[4:])
	size := int(w >> 16)
	if size < 8 || size%4 != 0 {
		return nil, b, fmt.Errorf("bad message size %d", size)
	}
	if len(b) < size {
		return nil, b, nil
	}
	return &RawMessage{Obj: id, Op: uint16(w), Payload: b[8:size]}, b[size:], nil
}

// Event kinds.
const (
	EvConnect = iota
	EvMessage
	EvDisconnect
	EvBadFrame
	EvFunc // run Fn on the loop
)

// Event is what the loop goroutine consumes.
type Event struct {
	Kind   int
	Client *Client
	Msg    RawMessage
	Fds    []int
	Err    error
	Fn     func()
}

// Server accepts clients and feeds Events. All object state is touched only by
// the goroutine that calls Handle.
type Server struct {
	Limits       Limits
	Logf         func(string, ...any)
	OnConnect    func(*Client)
	OnDisconnect func(*Client)

	events   chan Event
	ln       *net.UnixListener
	clients  map[*Client]struct{}
	seq      int
	nclients atomic.Int32
}

// NewServer makes a server; call Listen or Add, then run Loop.
func NewServer(l Limits) *Server {
	if l == (Limits{}) {
		l = DefaultLimits
	}
	return &Server{Limits: l, events: make(chan Event, l.MaxEventsQ), clients: map[*Client]struct{}{}}
}

func (s *Server) logf(f string, a ...any) {
	if s.Logf != nil {
		s.Logf(f, a...)
	}
}

// Events returns the channel the loop must read; pass each to Handle.
func (s *Server) Events() <-chan Event { return s.events }

// Post runs fn on the loop goroutine.
func (s *Server) Post(fn func()) { s.events <- Event{Kind: EvFunc, Fn: fn} }

// Listen accepts on a Unix socket path.
func (s *Server) Listen(path string) error {
	os.Remove(path)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	_ = os.Chmod(path, 0o700)
	s.ln = l
	go func() {
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			s.Add(c)
		}
	}()
	return nil
}

// Close stops accepting.
func (s *Server) Close() {
	if s.ln != nil {
		_ = s.ln.Close()
	}
}

// Add starts serving an accepted connection.
func (s *Server) Add(conn *net.UnixConn) {
	if int(s.nclients.Load()) >= s.Limits.MaxClients {
		_ = conn.Close()
		return
	}
	s.nclients.Add(1)
	c := s.newClient(conn)
	if f, err := conn.File(); err == nil {
		if cred, err := syscall.GetsockoptUcred(int(f.Fd()), syscall.SOL_SOCKET, syscall.SO_PEERCRED); err == nil {
			c.PID, c.UID = cred.Pid, cred.Uid
		}
		f.Close()
	}
	s.events <- Event{Kind: EvConnect, Client: c}
	go c.writer()
	go c.reader()
}

func (s *Server) newClient(conn *net.UnixConn) *Client {
	s.seq++
	c := &Client{Server: s, Seq: s.seq, conn: conn, objects: map[uint32]*Resource{}, outSig: make(chan struct{}, 1), dead: make(chan struct{})}
	return c
}

// NewTestClient makes a connection-less client for tests and fuzzing: events
// to it are dropped.
func (s *Server) NewTestClient() *Client {
	c := s.newClient(nil)
	s.connect(c)
	return c
}

func (s *Server) connect(c *Client) {
	s.clients[c] = struct{}{}
	c.Display = &Resource{ID: 1, Iface: ifWlDisplay, Version: 1, Client: c}
	c.objects[1] = c.Display
	if s.OnConnect != nil {
		s.OnConnect(c)
	}
}

// Feed frames and dispatches raw bytes for a client, synchronously. For tests.
func (s *Server) Feed(c *Client, data []byte, fds ...int) {
	c.fdq = append(c.fdq, fds...)
	for len(data) > 0 && !c.closing {
		m, rest, err := Frame(data)
		if err != nil || m == nil {
			return
		}
		s.dispatch(c, m)
		data = rest
	}
}

// Handle processes one event. Call it from the single loop goroutine.
func (s *Server) Handle(ev Event) {
	switch ev.Kind {
	case EvFunc:
		ev.Fn()
	case EvConnect:
		s.connect(ev.Client)
	case EvMessage:
		c := ev.Client
		if _, ok := s.clients[c]; !ok || c.closing {
			closeFds(ev.Fds)
			return
		}
		c.fdq = append(c.fdq, ev.Fds...)
		if len(c.fdq) > MaxQueuedFds {
			c.Kill()
			return
		}
		s.dispatch(c, &ev.Msg)
	case EvBadFrame:
		s.logf("client %d: %v", ev.Client.Seq, ev.Err)
		ev.Client.Kill()
	case EvDisconnect:
		c := ev.Client
		if _, ok := s.clients[c]; !ok {
			return
		}
		s.Remove(c)
	}
}

// Remove forgets a client and destroys its objects.
func (s *Server) Remove(c *Client) {
	delete(s.clients, c)
	s.nclients.Add(-1)
	c.closing = true
	c.Kill()
	// Destroy in id order for determinism, newest first.
	ids := make([]uint32, 0, len(c.objects))
	for id := range c.objects {
		ids = append(ids, id)
	}
	for i := 0; i < len(ids); i++ { // simple insertion sort descending; lists are short-ish
		for j := i; j > 0 && ids[j] > ids[j-1]; j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
		if i > 4000 {
			break
		}
	}
	for _, r := range c.objects {
		if r.OnDestroy != nil {
			f := r.OnDestroy
			r.OnDestroy = nil
			r.dead = true
			f()
		}
	}
	c.objects = map[uint32]*Resource{}
	closeFds(c.fdq)
	c.fdq = nil
	if s.OnDisconnect != nil {
		s.OnDisconnect(c)
	}
}

// ClientCount reports connected clients.
func (s *Server) ClientCount() int { return len(s.clients) }

func (s *Server) dispatch(c *Client, m *RawMessage) {
	r := c.objects[m.Obj]
	if r == nil {
		c.postError(nil, WlDisplay_Error_InvalidObject, fmt.Sprintf("request to unknown object %d", m.Obj))
		return
	}
	if int(m.Op) >= len(r.Iface.Requests) {
		c.postError(r, WlDisplay_Error_InvalidMethod, fmt.Sprintf("%s has no request %d", r.Iface.Name, m.Op))
		return
	}
	msg := &r.Iface.Requests[m.Op]
	if int(r.Version) < msg.Since {
		c.postError(r, WlDisplay_Error_InvalidMethod, fmt.Sprintf("%s.%s needs version %d", r.Iface.Name, msg.Name, msg.Since))
		return
	}
	d := &Decoder{c: c, parent: r, b: m.Payload}
	if !r.Iface.dispatch(r, m.Op, d) && !d.failed {
		s.logf("client %d: unhandled %s.%s", c.Seq, r.Iface.Name, msg.Name)
		// consume any fds and drop
		for _, a := range msg.Args {
			if a.Type == ArgFd && len(c.fdq) > 0 {
				syscall.Close(c.fdq[0])
				c.fdq = c.fdq[1:]
			}
		}
		return
	}
	if d.failed {
		s.logf("client %d: bad %s.%s (object %d)", c.Seq, r.Iface.Name, msg.Name, r.ID)
	} else if len(d.b) != 0 {
		c.postError(r, WlDisplay_Error_InvalidMethod, fmt.Sprintf("%s.%s: trailing bytes", r.Iface.Name, msg.Name))
	}
}
