// Package wl is a small Wayland server library: the wire format, object table
// and fd passing, plus generated bindings (protocols_gen.go) from the public
// protocol XML files. It is written from the protocol specification.
package wl

import (
	"encoding/binary"
	"fmt"
	"math"
)

// ArgType is the wire type of one argument.
type ArgType uint8

const (
	ArgInt ArgType = iota
	ArgUint
	ArgFixed
	ArgString
	ArgObject
	ArgNewID
	ArgArray
	ArgFd
)

// Arg describes one argument of a message.
type Arg struct {
	Name     string
	Type     ArgType
	Iface    string
	Nullable bool
}

// Message describes a request or an event.
type Message struct {
	Name       string
	Since      int
	Destructor bool
	Args       []Arg
}

// Interface is a protocol interface.
type Interface struct {
	Name     string
	Version  int
	Requests []Message
	Events   []Message
	dispatch func(r *Resource, op uint16, d *Decoder) bool
}

// Interfaces holds every generated interface by name.
var Interfaces = map[string]*Interface{}

func register(i *Interface, d func(r *Resource, op uint16, d *Decoder) bool) {
	i.dispatch = d
	Interfaces[i.Name] = i
}

// Wire limits.
const (
	MaxMessage    = 65535
	MaxStringLen  = 16384
	MaxArrayLen   = 32768
	ServerIDStart = 0xff000000
	MaxQueuedFds  = 64
)

// Encoder builds one message.
type Encoder struct {
	buf []byte
	fds []int
}

func newEncoder(id uint32, op uint16) *Encoder {
	e := &Encoder{buf: make([]byte, 8, 64)}
	binary.LittleEndian.PutUint32(e.buf, id)
	binary.LittleEndian.PutUint32(e.buf[4:], uint32(op))
	return e
}

func (e *Encoder) Int(v int32)   { e.buf = binary.LittleEndian.AppendUint32(e.buf, uint32(v)) }
func (e *Encoder) Uint(v uint32) { e.buf = binary.LittleEndian.AppendUint32(e.buf, v) }
func (e *Encoder) Fixed(v float64) {
	e.Int(int32(math.Round(v * 256)))
}
func (e *Encoder) Object(r *Resource) {
	if r == nil {
		e.Uint(0)
		return
	}
	e.Uint(r.ID)
}
func (e *Encoder) String(s string) {
	e.Uint(uint32(len(s) + 1))
	e.buf = append(e.buf, s...)
	e.buf = append(e.buf, 0)
	for len(e.buf)%4 != 0 {
		e.buf = append(e.buf, 0)
	}
}
func (e *Encoder) Array(b []byte) {
	e.Uint(uint32(len(b)))
	e.buf = append(e.buf, b...)
	for len(e.buf)%4 != 0 {
		e.buf = append(e.buf, 0)
	}
}

// Fd queues a file descriptor; the connection takes ownership and closes it
// after sending.
func (e *Encoder) Fd(fd int) { e.fds = append(e.fds, fd) }

func (e *Encoder) finish() []byte {
	n := len(e.buf)
	if n > MaxMessage {
		return nil
	}
	op := binary.LittleEndian.Uint32(e.buf[4:])
	binary.LittleEndian.PutUint32(e.buf[4:], uint32(n)<<16|op&0xffff)
	return e.buf
}

// Decoder reads the arguments of one request. Errors are sticky: after the
// first one the client has been sent a protocol error and every method
// returns zero values.
type Decoder struct {
	c      *Client
	parent *Resource
	b      []byte
	failed bool
}

// Err reports whether decoding failed (the client was already told).
func (d *Decoder) Err() bool { return d.failed }

func (d *Decoder) fail(code uint32, format string, a ...any) {
	if !d.failed {
		d.failed = true
		d.c.postError(d.parent, code, fmt.Sprintf(format, a...))
	}
}

func (d *Decoder) u32() uint32 {
	if d.failed {
		return 0
	}
	if len(d.b) < 4 {
		d.fail(WlDisplay_Error_InvalidMethod, "message too short")
		return 0
	}
	v := binary.LittleEndian.Uint32(d.b)
	d.b = d.b[4:]
	return v
}

func (d *Decoder) Int() int32   { return int32(d.u32()) }
func (d *Decoder) Uint() uint32 { return d.u32() }
func (d *Decoder) Fixed() float64 {
	return float64(int32(d.u32())) / 256
}

func (d *Decoder) blob(n uint32, max uint32) []byte {
	if d.failed {
		return nil
	}
	if n > max {
		d.fail(WlDisplay_Error_InvalidMethod, "argument too long (%d)", n)
		return nil
	}
	padded := (int(n) + 3) &^ 3
	if len(d.b) < padded {
		d.fail(WlDisplay_Error_InvalidMethod, "message too short")
		return nil
	}
	out := d.b[:n:n]
	d.b = d.b[padded:]
	return out
}

func (d *Decoder) String(nullable bool) string {
	n := d.u32()
	if d.failed {
		return ""
	}
	if n == 0 {
		if !nullable {
			d.fail(WlDisplay_Error_InvalidMethod, "null string")
		}
		return ""
	}
	b := d.blob(n, MaxStringLen)
	if d.failed {
		return ""
	}
	if b[len(b)-1] != 0 {
		d.fail(WlDisplay_Error_InvalidMethod, "unterminated string")
		return ""
	}
	return string(b[:len(b)-1])
}

func (d *Decoder) Array() []byte {
	n := d.u32()
	b := d.blob(n, MaxArrayLen)
	return append([]byte(nil), b...)
}

// Fd takes the next received file descriptor.
func (d *Decoder) Fd() int {
	if d.failed {
		return -1
	}
	if len(d.c.fdq) == 0 {
		d.fail(WlDisplay_Error_InvalidMethod, "missing file descriptor")
		return -1
	}
	fd := d.c.fdq[0]
	d.c.fdq = d.c.fdq[1:]
	return fd
}

func (d *Decoder) Object(iface string, nullable bool) *Resource {
	id := d.u32()
	if d.failed {
		return nil
	}
	if id == 0 {
		if !nullable {
			d.fail(WlDisplay_Error_InvalidObject, "null object where %s expected", iface)
		}
		return nil
	}
	r := d.c.objects[id]
	if r == nil {
		d.fail(WlDisplay_Error_InvalidObject, "unknown object %d", id)
		return nil
	}
	if iface != "" && r.Iface.Name != iface {
		d.fail(WlDisplay_Error_InvalidObject, "object %d is %s, expected %s", id, r.Iface.Name, iface)
		return nil
	}
	return r
}

// NewID creates the resource a request allocates (client-side id).
func (d *Decoder) NewID(iface string) *Resource {
	id := d.u32()
	if d.failed {
		return nil
	}
	r, err := d.c.NewResource(id, iface, d.parent.Version)
	if err != nil {
		d.fail(WlDisplay_Error_InvalidObject, "%v", err)
		return nil
	}
	return r
}

// NewIDDyn reads the (interface, version, id) triple of an untyped new_id.
func (d *Decoder) NewIDDyn() (string, uint32, uint32) {
	iface := d.String(false)
	ver := d.u32()
	id := d.u32()
	return iface, ver, id
}
