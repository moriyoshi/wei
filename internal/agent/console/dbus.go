//go:build linux

package console

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A small D-Bus client in plain Go (no libc, no libsystemd, no library): just
// enough to ask logind whether a session is locked and to start a transient
// unit on a user's systemd. It speaks little-endian, authenticates with
// EXTERNAL and sends method calls; replies are decoded into generic values:
//
//	basic types       as Go values (string, uint32, int32, uint64, int64, uint16, byte, bool, float64)
//	o and g           string
//	a, and (…)        []any
//	{kv}              [2]any
//	v                 Variant
//
// Everything the other side says is data: lengths are bounded and nesting is
// limited, because the peer is a guest.

// Variant is a D-Bus variant.
type Variant struct {
	Sig string
	Val any
}

// Limits of what is read.
const (
	maxMessage = 1 << 20
	maxDepth   = 16
)

// Error is a D-Bus error reply.
type Error struct {
	Name string
	Msg  string
}

func (e *Error) Error() string { return e.Name + ": " + e.Msg }

// Conn is a connection that makes calls one at a time.
type Conn struct {
	c      net.Conn
	r      *bufio.Reader
	mu     sync.Mutex
	serial uint32
}

// Dial connects to the bus (or peer-to-peer socket) at path, authenticates as
// uid and, when hello is true, says Hello to the bus daemon.
func Dial(ctx context.Context, path string, uid int, hello bool) (*Conn, error) {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = nc.SetDeadline(dl)
	} else {
		_ = nc.SetDeadline(time.Now().Add(10 * time.Second))
	}
	c := &Conn{c: nc, r: bufio.NewReader(io.LimitReader(nc, 1<<62))}
	if err := c.auth(uid); err != nil {
		nc.Close()
		return nil, err
	}
	if hello {
		if _, err := c.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "Hello", ""); err != nil {
			nc.Close()
			return nil, err
		}
	}
	return c, nil
}

func (c *Conn) auth(uid int) error {
	id := hex.EncodeToString([]byte(strconv.Itoa(uid)))
	if _, err := c.c.Write([]byte("\x00AUTH EXTERNAL " + id + "\r\n")); err != nil {
		return err
	}
	line, err := c.r.ReadString('\n')
	if err != nil {
		return err
	}
	if len(line) > 256 || !strings.HasPrefix(line, "OK ") {
		return fmt.Errorf("the bus refused the connection: %q", strings.TrimSpace(clip(line, 80)))
	}
	_, err = c.c.Write([]byte("BEGIN\r\n"))
	return err
}

// Close ends the connection.
func (c *Conn) Close() error { return c.c.Close() }

// Call makes a method call and returns the values of the reply. sig is the
// signature of args, written as a D-Bus signature (a string like "ssa(sv)").
func (c *Conn) Call(ctx context.Context, dest, path, iface, method, sig string, args ...any) ([]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.c.SetDeadline(dl)
	} else {
		_ = c.c.SetDeadline(time.Now().Add(10 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() { _ = c.c.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	c.serial++
	msg, err := encodeCall(c.serial, dest, path, iface, method, sig, args)
	if err != nil {
		return nil, err
	}
	if _, err := c.c.Write(msg); err != nil {
		return nil, err
	}
	for {
		m, err := c.readMessage()
		if err != nil {
			return nil, err
		}
		if m.typ != 2 && m.typ != 3 || m.replySerial != c.serial {
			continue // a signal, or somebody else's
		}
		if m.typ == 3 {
			text := ""
			if len(m.body) > 0 {
				text, _ = m.body[0].(string)
			}
			return nil, &Error{Name: clip(m.errName, 120), Msg: clip(text, 300)}
		}
		return m.body, nil
	}
}

type message struct {
	typ         byte
	replySerial uint32
	errName     string
	body        []any
	serial      uint32
	path, iface string
	member      string
	sender      string
	sig         string
}

func (c *Conn) readMessage() (*message, error) {
	var fixed [16]byte
	if _, err := io.ReadFull(c.r, fixed[:]); err != nil {
		return nil, err
	}
	if fixed[0] != 'l' {
		return nil, errors.New("the bus sent a big-endian message")
	}
	bodyLen := binary.LittleEndian.Uint32(fixed[4:])
	fieldsLen := binary.LittleEndian.Uint32(fixed[12:])
	if fieldsLen > maxMessage || bodyLen > maxMessage {
		return nil, errors.New("a message from the bus is too large")
	}
	hdrLen := 16 + int(fieldsLen)
	pad := (8 - hdrLen%8) % 8
	buf := make([]byte, hdrLen+pad+int(bodyLen))
	copy(buf, fixed[:])
	if _, err := io.ReadFull(c.r, buf[16:]); err != nil {
		return nil, err
	}
	return decodeMessage(buf, hdrLen+pad)
}

// --- encoding ---------------------------------------------------------------

type enc struct{ b []byte }

func (e *enc) align(n int) {
	for len(e.b)%n != 0 {
		e.b = append(e.b, 0)
	}
}

func (e *enc) u32(v uint32) {
	e.align(4)
	e.b = binary.LittleEndian.AppendUint32(e.b, v)
}

func (e *enc) str(s string) {
	e.u32(uint32(len(s)))
	e.b = append(e.b, s...)
	e.b = append(e.b, 0)
}

func (e *enc) sig(s string) {
	e.b = append(e.b, byte(len(s)))
	e.b = append(e.b, s...)
	e.b = append(e.b, 0)
}

// value encodes v as the first type of sig and returns the rest of sig.
func (e *enc) value(sig string, v any) (string, error) {
	if sig == "" {
		return "", errors.New("dbus: signature too short")
	}
	switch sig[0] {
	case 'y':
		b, ok := v.(byte)
		if !ok {
			return "", fmt.Errorf("dbus: %T is not a byte", v)
		}
		e.b = append(e.b, b)
	case 'b':
		b, ok := v.(bool)
		if !ok {
			return "", fmt.Errorf("dbus: %T is not a bool", v)
		}
		if b {
			e.u32(1)
		} else {
			e.u32(0)
		}
	case 'u':
		n, ok := v.(uint32)
		if !ok {
			return "", fmt.Errorf("dbus: %T is not a uint32", v)
		}
		e.u32(n)
	case 'i':
		n, ok := v.(int32)
		if !ok {
			return "", fmt.Errorf("dbus: %T is not an int32", v)
		}
		e.u32(uint32(n))
	case 't':
		n, ok := v.(uint64)
		if !ok {
			return "", fmt.Errorf("dbus: %T is not a uint64", v)
		}
		e.align(8)
		e.b = binary.LittleEndian.AppendUint64(e.b, n)
	case 's', 'o':
		s, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("dbus: %T is not a string", v)
		}
		e.str(s)
	case 'g':
		s, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("dbus: %T is not a signature", v)
		}
		e.sig(s)
	case 'v':
		vv, ok := v.(Variant)
		if !ok {
			return "", fmt.Errorf("dbus: %T is not a variant", v)
		}
		e.sig(vv.Sig)
		if rest, err := e.value(vv.Sig, vv.Val); err != nil || rest != "" {
			return "", fmt.Errorf("dbus: variant %q: %v", vv.Sig, err)
		}
	case 'a':
		elem, err := oneType(sig[1:])
		if err != nil {
			return "", err
		}
		items, ok := v.([]any)
		if !ok {
			return "", fmt.Errorf("dbus: %T is not an array", v)
		}
		e.u32(0)
		lenAt := len(e.b) - 4
		if a := align(elem); a > 4 {
			e.align(a)
		}
		start := len(e.b)
		for _, it := range items {
			if rest, err := e.value(elem, it); err != nil || rest != "" {
				return "", fmt.Errorf("dbus: array of %q: %v", elem, err)
			}
		}
		binary.LittleEndian.PutUint32(e.b[lenAt:], uint32(len(e.b)-start))
		return sig[1+len(elem):], nil
	case '(', '{':
		closeCh := byte(')')
		if sig[0] == '{' {
			closeCh = '}'
		}
		items, ok := v.([]any)
		if !ok {
			if p, ok2 := v.([2]any); ok2 && sig[0] == '{' {
				items, ok = p[:], true
			}
		}
		if !ok {
			return "", fmt.Errorf("dbus: %T is not a struct", v)
		}
		e.align(8)
		rest := sig[1:]
		for i := 0; rest != "" && rest[0] != closeCh; i++ {
			if i >= len(items) {
				return "", errors.New("dbus: struct has too few values")
			}
			var err error
			if rest, err = e.value(rest, items[i]); err != nil {
				return "", err
			}
		}
		if rest == "" {
			return "", errors.New("dbus: unbalanced signature")
		}
		return rest[1:], nil
	default:
		return "", fmt.Errorf("dbus: unsupported type %q", sig[0])
	}
	return sig[1:], nil
}

// oneType is the first complete type of sig.
func oneType(sig string) (string, error) {
	if sig == "" {
		return "", errors.New("dbus: empty type")
	}
	switch sig[0] {
	case 'a':
		t, err := oneType(sig[1:])
		if err != nil {
			return "", err
		}
		return sig[:1+len(t)], nil
	case '(', '{':
		closeCh := byte(')')
		if sig[0] == '{' {
			closeCh = '}'
		}
		rest := sig[1:]
		n := 1
		for rest != "" && rest[0] != closeCh {
			t, err := oneType(rest)
			if err != nil {
				return "", err
			}
			rest = rest[len(t):]
			n += len(t)
		}
		if rest == "" {
			return "", errors.New("dbus: unbalanced signature")
		}
		return sig[:n+1], nil
	}
	return sig[:1], nil
}

func align(t string) int {
	switch t[0] {
	case 'y', 'g', 'v':
		return 1
	case 'n', 'q':
		return 2
	case 't', 'x', 'd', '(', '{':
		return 8
	}
	return 4
}

func encodeCall(serial uint32, dest, path, iface, method, sig string, args []any) ([]byte, error) {
	var body enc
	rest := sig
	for i := 0; rest != ""; i++ {
		if i >= len(args) {
			return nil, errors.New("dbus: too few arguments")
		}
		var err error
		if rest, err = body.value(rest, args[i]); err != nil {
			return nil, err
		}
	}
	var h enc
	var herr error
	field := func(code byte, sg string, v any) {
		h.align(8)
		h.b = append(h.b, code)
		h.sig(sg)
		if _, err := h.value(sg, v); err != nil && herr == nil {
			herr = err
		}
	}
	field(1, "o", path)
	if iface != "" {
		field(2, "s", iface)
	}
	field(3, "s", method)
	if dest != "" {
		field(6, "s", dest)
	}
	if sig != "" {
		field(8, "g", sig)
	}
	if herr != nil {
		return nil, herr
	}
	var m enc
	m.b = append(m.b, 'l', 1, 0, 1)
	m.u32(uint32(len(body.b)))
	m.u32(serial)
	m.u32(uint32(len(h.b)))
	m.b = append(m.b, h.b...)
	m.align(8)
	m.b = append(m.b, body.b...)
	return m.b, nil
}

// --- decoding ---------------------------------------------------------------

type dec struct {
	b   []byte
	i   int
	err error
}

func (d *dec) fail(s string) {
	if d.err == nil {
		d.err = errors.New("dbus: " + s)
	}
}

func (d *dec) align(n int) {
	for d.i%n != 0 && d.i < len(d.b) {
		d.i++
	}
}

func (d *dec) need(n int) bool {
	if d.err != nil || n < 0 || d.i+n > len(d.b) {
		d.fail("a message is cut short")
		return false
	}
	return true
}

func (d *dec) u32() uint32 {
	d.align(4)
	if !d.need(4) {
		return 0
	}
	v := binary.LittleEndian.Uint32(d.b[d.i:])
	d.i += 4
	return v
}

func (d *dec) str() string {
	n := int(d.u32())
	if !d.need(n + 1) {
		return ""
	}
	s := string(d.b[d.i : d.i+n])
	d.i += n + 1
	return s
}

func (d *dec) sig() string {
	if !d.need(1) {
		return ""
	}
	n := int(d.b[d.i])
	d.i++
	if !d.need(n + 1) {
		return ""
	}
	s := string(d.b[d.i : d.i+n])
	d.i += n + 1
	return s
}

// value decodes one value of the first type of sig and returns the rest.
func (d *dec) value(sig string, depth int) (any, string) {
	if depth > maxDepth {
		d.fail("nested too deep")
		return nil, ""
	}
	if sig == "" || d.err != nil {
		d.fail("signature too short")
		return nil, ""
	}
	switch sig[0] {
	case 'y':
		if !d.need(1) {
			return nil, ""
		}
		v := d.b[d.i]
		d.i++
		return v, sig[1:]
	case 'b':
		return d.u32() != 0, sig[1:]
	case 'u':
		return d.u32(), sig[1:]
	case 'i':
		return int32(d.u32()), sig[1:]
	case 'n', 'q':
		d.align(2)
		if !d.need(2) {
			return nil, ""
		}
		v := binary.LittleEndian.Uint16(d.b[d.i:])
		d.i += 2
		if sig[0] == 'n' {
			return int16(v), sig[1:]
		}
		return v, sig[1:]
	case 't', 'x', 'd':
		d.align(8)
		if !d.need(8) {
			return nil, ""
		}
		v := binary.LittleEndian.Uint64(d.b[d.i:])
		d.i += 8
		switch sig[0] {
		case 't':
			return v, sig[1:]
		case 'x':
			return int64(v), sig[1:]
		}
		return float64(0), sig[1:]
	case 's', 'o':
		return d.str(), sig[1:]
	case 'g':
		return d.sig(), sig[1:]
	case 'v':
		sg := d.sig()
		v, rest := d.value(sg, depth+1)
		if rest != "" && d.err == nil {
			d.fail("a variant holds more than one value")
		}
		return Variant{Sig: sg, Val: v}, sig[1:]
	case 'a':
		elem, err := oneType(sig[1:])
		if err != nil {
			d.fail(err.Error())
			return nil, ""
		}
		n := int(d.u32())
		if a := align(elem); a > 4 {
			d.align(a)
		}
		if !d.need(n) {
			return nil, ""
		}
		end := d.i + n
		var items []any
		for d.i < end && d.err == nil {
			if len(items) > 4096 {
				d.fail("an array is too long")
				break
			}
			var v any
			v, _ = d.value(elem, depth+1)
			items = append(items, v)
		}
		if d.i != end && d.err == nil {
			d.fail("an array has the wrong length")
		}
		return items, sig[1+len(elem):]
	case '(', '{':
		closeCh := byte(')')
		if sig[0] == '{' {
			closeCh = '}'
		}
		d.align(8)
		rest := sig[1:]
		var items []any
		for rest != "" && rest[0] != closeCh && d.err == nil {
			var v any
			v, rest = d.value(rest, depth+1)
			items = append(items, v)
		}
		if rest == "" {
			d.fail("unbalanced signature")
			return nil, ""
		}
		if sig[0] == '{' && len(items) == 2 {
			return [2]any{items[0], items[1]}, rest[1:]
		}
		return items, rest[1:]
	}
	d.fail("unsupported type " + string(sig[0]))
	return nil, ""
}

func decodeMessage(buf []byte, bodyAt int) (*message, error) {
	m := &message{typ: buf[1], serial: binary.LittleEndian.Uint32(buf[8:])}
	d := &dec{b: buf, i: 12}
	fields, _ := d.value("a(yv)", 0)
	if d.err != nil {
		return nil, d.err
	}
	for _, f := range fields.([]any) {
		st, _ := f.([]any)
		if len(st) != 2 {
			continue
		}
		code, _ := st[0].(byte)
		v, _ := st[1].(Variant)
		switch code {
		case 1:
			m.path, _ = v.Val.(string)
		case 2:
			m.iface, _ = v.Val.(string)
		case 3:
			m.member, _ = v.Val.(string)
		case 4:
			m.errName, _ = v.Val.(string)
		case 5:
			m.replySerial, _ = v.Val.(uint32)
		case 7:
			m.sender, _ = v.Val.(string)
		case 8:
			m.sig, _ = v.Val.(string)
		}
	}
	bd := &dec{b: buf, i: bodyAt}
	for rest := m.sig; rest != "" && bd.err == nil; {
		var v any
		v, rest = bd.value(rest, 0)
		m.body = append(m.body, v)
	}
	if bd.err != nil {
		return nil, bd.err
	}
	return m, nil
}

func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	if len(s) > n {
		s = s[:n]
	}
	return s
}
