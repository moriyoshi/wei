//go:build linux

package console

import (
	"bufio"
	"context"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeBus is a D-Bus peer that answers calls from a table: method name to the
// reply (signature and values), or an error name. It speaks what a real bus
// or systemd does for the calls this package makes.
type fakeBus struct {
	t     *testing.T
	ln    net.Listener
	path  string
	calls chan *message
	// reply makes the answer to a call; nil means a method that is not there.
	reply func(m *message) (sig string, vals []any, errName string)
	// raw, when set, is written after the authentication instead of answering.
	raw []byte
	uid string
}

func newFakeBus(t *testing.T, reply func(m *message) (string, []any, string)) *fakeBus {
	t.Helper()
	dir, err := os.MkdirTemp("", "bus")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return newFakeBusAt(t, filepath.Join(dir, "s"), reply)
}

func newFakeBusAt(t *testing.T, path string, reply func(m *message) (string, []any, string)) *fakeBus {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	var err error
	b := &fakeBus{t: t, path: path, reply: reply, calls: make(chan *message, 64)}
	b.ln, err = net.Listen("unix", b.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.ln.Close() })
	go func() {
		for {
			c, err := b.ln.Accept()
			if err != nil {
				return
			}
			go b.serve(c)
		}
	}()
	return b
}

func (b *fakeBus) serve(nc net.Conn) {
	defer nc.Close()
	br := bufio.NewReader(nc)
	if c, err := br.ReadByte(); err != nil || c != 0 {
		return
	}
	line, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "AUTH EXTERNAL ") {
		return
	}
	b.uid = strings.TrimSpace(strings.TrimPrefix(line, "AUTH EXTERNAL "))
	io.WriteString(nc, "OK 0123456789abcdef\r\n")
	if l, err := br.ReadString('\n'); err != nil || !strings.HasPrefix(l, "BEGIN") {
		return
	}
	if b.raw != nil {
		nc.Write(b.raw)
		return
	}
	c := &Conn{c: nc, r: br}
	var serial uint32 = 100
	for {
		m, err := c.readMessage()
		if err != nil {
			return
		}
		b.calls <- m
		sig, vals, errName := b.reply(m)
		serial++
		var out []byte
		if errName != "" {
			out = encodeReply(3, serial, m.serial, errName, "s", []any{"it is not so"})
		} else {
			out = encodeReply(2, serial, m.serial, "", sig, vals)
		}
		nc.Write(out)
	}
}

// encodeReply builds a method return (2) or an error (3).
func encodeReply(typ byte, serial, replyTo uint32, errName, sig string, vals []any) []byte {
	var body enc
	rest := sig
	for i := 0; rest != "" && i < len(vals); i++ {
		rest, _ = body.value(rest, vals[i])
	}
	var h enc
	field := func(code byte, sg string, v any) {
		h.align(8)
		h.b = append(h.b, code)
		h.sig(sg)
		h.value(sg, v)
	}
	if errName != "" {
		field(4, "s", errName)
	}
	field(5, "u", replyTo)
	if sig != "" {
		field(8, "g", sig)
	}
	var m enc
	m.b = append(m.b, 'l', typ, 0, 1)
	m.u32(uint32(len(body.b)))
	m.u32(serial)
	m.u32(uint32(len(h.b)))
	m.b = append(m.b, h.b...)
	m.align(8)
	m.b = append(m.b, body.b...)
	return m.b
}

func TestTheCodecRoundTrips(t *testing.T) {
	cases := []struct {
		sig  string
		vals []any
	}{
		{"s", []any{"hello"}},
		{"ssu", []any{"a", "bb", uint32(7)}},
		{"as", []any{[]any{"x", "yy", "zzz"}}},
		{"a(sv)", []any{[]any{[]any{"Description", Variant{"s", "text"}}, []any{"Type", Variant{"s", "exec"}}}}},
		{"a(sasb)", []any{[]any{[]any{"/bin/true", []any{"true", "-x"}, false}}}},
		{"a{sv}", []any{[]any{[2]any{"MainPID", Variant{"u", uint32(42)}}, [2]any{"Result", Variant{"s", "success"}}}}},
		{"sa(sv)a(sa(sv))", []any{"u", []any{}, []any{}}},
		{"yyb", []any{byte(1), byte(2), true}},
		{"t", []any{uint64(1 << 40)}},
		{"v", []any{Variant{"b", true}}},
		{"o", []any{"/org/freedesktop/login1/session/c2"}},
	}
	for _, tc := range cases {
		raw, err := encodeCall(9, "d.est", "/p", "i.face", "Method", tc.sig, tc.vals)
		if err != nil {
			t.Fatalf("%s: %v", tc.sig, err)
		}
		m, err := decodeMessage(raw, len(raw)-bodyLen(t, raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.sig, err)
		}
		if m.member != "Method" || m.iface != "i.face" || m.path != "/p" || m.sig != tc.sig {
			t.Fatalf("%s: header %+v", tc.sig, m)
		}
		if tc.sig == "sa(sv)a(sa(sv))" && len(m.body) != 3 {
			t.Fatalf("%v", m.body)
		}
		if !reflect.DeepEqual(norm(m.body), norm(tc.vals)) && tc.sig != "sa(sv)a(sa(sv))" {
			t.Errorf("%s: %#v != %#v", tc.sig, m.body, tc.vals)
		}
	}
}

func bodyLen(t *testing.T, raw []byte) int {
	return int(uint32(raw[4]) | uint32(raw[5])<<8 | uint32(raw[6])<<16 | uint32(raw[7])<<24)
}

// norm makes nil and empty slices alike.
func norm(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = norm(x[i])
		}
		return out
	case [2]any:
		return [2]any{norm(x[0]), norm(x[1])}
	case Variant:
		return Variant{x.Sig, norm(x.Val)}
	}
	return v
}

// Whatever a peer sends, decoding gives an error or values, never a panic or a
// huge allocation.
func TestTheDecoderSurvivesHostileBytes(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	good, _ := encodeCall(1, "d", "/p", "i", "M", "a(sv)", []any{[]any{[]any{"k", Variant{"s", "v"}}}})
	for i := 0; i < 20000; i++ {
		b := append([]byte(nil), good...)
		for n := rng.Intn(6) + 1; n > 0; n-- {
			b[rng.Intn(len(b))] = byte(rng.Intn(256))
		}
		if rng.Intn(4) == 0 {
			b = b[:rng.Intn(len(b))]
		}
		if len(b) < 16 {
			continue
		}
		hdr := (8 - (16+int(uint32(b[12])|uint32(b[13])<<8|uint32(b[14])<<16|uint32(b[15])<<24))%8) % 8
		at := 16 + int(uint32(b[12])|uint32(b[13])<<8) + hdr
		if at > len(b) {
			at = len(b)
		}
		decodeMessage(b, at)
	}
	// nesting beyond the limit
	inner := []byte{0, 0, 0, 0}
	for i := 0; i < 40; i++ {
		n := len(inner)
		inner = append([]byte{byte(n), byte(n >> 8), 0, 0}, inner...)
	}
	d := &dec{b: inner}
	if _, _ = d.value(strings.Repeat("a", 41)+"y", 0); d.err == nil {
		t.Error("41 nested arrays were accepted")
	}
	d = &dec{b: make([]byte, 4096)}
	if _, _ = d.value(strings.Repeat("(", 40)+"y"+strings.Repeat(")", 40), 0); d.err == nil {
		t.Error("40 nested structs were accepted")
	}
}

func TestACallToAFakeBusAnswersAndAuthenticatesAsTheCaller(t *testing.T) {
	b := newFakeBus(t, func(m *message) (string, []any, string) {
		switch m.member {
		case "GetSession":
			return "o", []any{"/org/freedesktop/login1/session/c2"}, ""
		case "NoSuch":
			return "", nil, "org.freedesktop.DBus.Error.UnknownMethod"
		}
		return "", nil, "org.freedesktop.DBus.Error.Failed"
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, b.path, 1234, false)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if b.uid != "31323334" { // "1234" in hex: how EXTERNAL says the uid
		t.Errorf("auth said %q", b.uid)
	}
	r, err := c.Call(ctx, "x", "/p", "i", "GetSession", "s", "c2")
	if err != nil || len(r) != 1 || r[0] != "/org/freedesktop/login1/session/c2" {
		t.Fatalf("%v %v", r, err)
	}
	_, err = c.Call(ctx, "x", "/p", "i", "NoSuch", "")
	var de *Error
	if err == nil || !asErr(err, &de) || de.Name != "org.freedesktop.DBus.Error.UnknownMethod" {
		t.Fatalf("%v", err)
	}
}

func asErr(err error, target **Error) bool {
	e, ok := err.(*Error)
	if ok {
		*target = e
	}
	return ok
}

// A peer that sends garbage, nothing, or a message beyond the limit is an error.
func TestAHostileBusIsAnError(t *testing.T) {
	huge := make([]byte, 16)
	huge[0], huge[1], huge[3] = 'l', 2, 1
	huge[4], huge[5], huge[6], huge[7] = 0xff, 0xff, 0xff, 0x7f // a 2 GiB body
	for name, raw := range map[string][]byte{
		"nothing":         {},
		"garbage":         []byte("this is not dbus at all, not at all"),
		"a huge body":     huge,
		"big endian":      append([]byte{'B', 2, 0, 1}, make([]byte, 12)...),
		"cut in a header": {'l', 2, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 200, 0, 0, 0},
	} {
		b := newFakeBus(t, nil)
		b.raw = raw
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		c, err := Dial(ctx, b.path, 0, false)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		_, err = c.Call(ctx, "x", "/p", "i", "M", "")
		if err == nil {
			t.Errorf("%s: no error", name)
		}
		c.Close()
		cancel()
	}
}

func TestABusThatRefusesAuthenticationIsAnError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		bufio.NewReader(c).ReadString('\n')
		io.WriteString(c, "REJECTED EXTERNAL\r\n")
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := Dial(ctx, path, 0, false); err == nil {
		t.Fatal("it connected")
	}
}
