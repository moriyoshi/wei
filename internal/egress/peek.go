package egress

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

// What the host reads of a connection before it relays it (the access restrictions R1, R2 and R5): the first flight of a TLS
// handshake, an HTTP request, the banner of an SSH server. None of it decrypts anything. Everything here reads bytes that the
// guest chose, so every length is checked before it is used, and the parsers are fuzzed.

// ClientHello is what the host takes from a TLS ClientHello.
type ClientHello struct {
	// SNI is the server name in lower case, "" when the hello has none.
	SNI string
	// ECH: the hello carries an encrypted_client_hello extension (the name that matters is hidden).
	ECH bool
}

const (
	tlsRecordHandshake = 22
	maxTLSRecord       = 16384 + 2048
	maxClientHello     = 64 << 10
	extServerName      = 0
	extECH             = 0xfe0d
	extECHOld          = 0xffce
)

var errNotTLS = errors.New("the first bytes of the connection are not a TLS handshake")

// ReadClientHello reads the records of the first handshake message from r and returns what it says and every byte it read,
// which is what must be passed on to the server. It reads no further than the end of the ClientHello's last record.
func ReadClientHello(r io.Reader) (ClientHello, []byte, error) {
	var raw []byte
	var hs []byte
	for {
		var hdr [5]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return ClientHello{}, raw, noteEOF(err, "before the TLS handshake started")
		}
		raw = append(raw, hdr[:]...)
		if hdr[0] != tlsRecordHandshake || hdr[1] != 3 || hdr[2] > 4 {
			return ClientHello{}, raw, errNotTLS
		}
		n := int(hdr[3])<<8 | int(hdr[4])
		if n == 0 || n > maxTLSRecord {
			return ClientHello{}, raw, errors.New("a TLS record has a length that is not valid")
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			return ClientHello{}, raw, noteEOF(err, "in the middle of a TLS record")
		}
		raw = append(raw, body...)
		hs = append(hs, body...)
		if len(hs) >= 4 {
			if hs[0] != 1 {
				return ClientHello{}, raw, errors.New("the TLS handshake does not begin with a ClientHello")
			}
			want := int(hs[1])<<16 | int(hs[2])<<8 | int(hs[3])
			if want > maxClientHello {
				return ClientHello{}, raw, errors.New("the ClientHello is larger than 64 KiB")
			}
			if len(hs) >= 4+want {
				h, err := ParseClientHello(hs[4 : 4+want])
				return h, raw, err
			}
		}
		if len(raw) > maxClientHello+64 {
			return ClientHello{}, raw, errors.New("the ClientHello is larger than 64 KiB")
		}
	}
}

func noteEOF(err error, where string) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("the connection ended %s", where)
	}
	return err
}

type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.b) {
		r.err = errors.New("a field of the ClientHello runs past its end")
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *reader) u8() int {
	if v := r.take(1); v != nil {
		return int(v[0])
	}
	return 0
}

func (r *reader) u16() int {
	if v := r.take(2); v != nil {
		return int(v[0])<<8 | int(v[1])
	}
	return 0
}

// ParseClientHello reads the body of a ClientHello message (after its four-byte header).
func ParseClientHello(b []byte) (ClientHello, error) {
	var h ClientHello
	r := &reader{b: b}
	r.take(2)  // legacy_version
	r.take(32) // random
	r.take(r.u8())
	r.take(r.u16()) // cipher suites
	r.take(r.u8())  // compression methods
	if r.err != nil {
		return h, r.err
	}
	if len(r.b) == 0 {
		return h, nil // a hello with no extensions: no name
	}
	exts := r.take(r.u16())
	if r.err != nil {
		return h, r.err
	}
	er := &reader{b: exts}
	for len(er.b) > 0 && er.err == nil {
		typ := er.u16()
		data := er.take(er.u16())
		if er.err != nil {
			return h, er.err
		}
		switch typ {
		case extServerName:
			name, err := parseServerNames(data)
			if err != nil {
				return h, err
			}
			if name != "" && h.SNI == "" {
				h.SNI = name
			}
		case extECH, extECHOld:
			h.ECH = true
		}
	}
	return h, er.err
}

func parseServerNames(data []byte) (string, error) {
	r := &reader{b: data}
	list := r.take(r.u16())
	if r.err != nil {
		return "", r.err
	}
	lr := &reader{b: list}
	for len(lr.b) > 0 && lr.err == nil {
		typ := lr.u8()
		name := lr.take(lr.u16())
		if lr.err != nil {
			return "", lr.err
		}
		if typ == 0 {
			n, err := dest.CheckName(string(name))
			if err != nil {
				return "", fmt.Errorf("the server name in the ClientHello is not a host name: %v", err)
			}
			return n, nil
		}
	}
	return "", lr.err
}

// ReadSSHBanner reads the first line of an SSH server and checks that it is an SSH banner.
func ReadSSHBanner(br *bufio.Reader) ([]byte, error) {
	var out []byte
	for len(out) < 255 {
		b, err := br.ReadByte()
		if err != nil {
			return out, noteEOF(err, "before an SSH banner arrived")
		}
		out = append(out, b)
		if b == '\n' {
			if !bytes.HasPrefix(out, []byte("SSH-")) {
				return out, errors.New("the server's first line is not an SSH banner")
			}
			return out, nil
		}
		if len(out) == 4 && !bytes.HasPrefix(out, []byte("SSH-")) {
			return out, errors.New("the server's first line is not an SSH banner")
		}
	}
	return out, errors.New("the server's first line is not an SSH banner")
}

// maxHTTPHead bounds the request line and the headers read from the guest.
const maxHTTPHead = 16 << 10

type limitedReader struct {
	r io.Reader
	n int
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("the request head is longer than 16 KiB")
	}
	if len(p) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= n
	return n, err
}

// ReadRequestHead reads one HTTP request (its head, and a body that follows lazily) from br. It is the request the guest
// chose to send, and the host judges it before it reaches any server.
func ReadRequestHead(r io.Reader) (*http.Request, *bufio.Reader, error) {
	lr := &limitedReader{r: r, n: maxHTTPHead}
	br := bufio.NewReaderSize(lr, 4096)
	req, err := http.ReadRequest(br)
	if err != nil {
		return nil, nil, fmt.Errorf("the first bytes of the connection are not an HTTP request: %v", briefHTTP(err))
	}
	lr.n = 1 << 62
	return req, br, nil
}

func briefHTTP(err error) string {
	s := err.Error()
	if len(s) > 100 {
		s = s[:100]
	}
	return s
}

// LooksLikeHTTP says whether bytes begin like an HTTP request line (a method in capitals and a space).
func LooksLikeHTTP(b []byte) bool {
	for i, c := range b {
		if c == ' ' {
			return i > 2 && i < 12
		}
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return false
}

// RequestHost is the name an HTTP request is for: the Host header without its port, in lower case.
func RequestHost(req *http.Request) string {
	h := strings.ToLower(req.Host)
	if strings.HasPrefix(h, "[") {
		if i := strings.LastIndex(h, "]"); i > 0 {
			return h[1:i]
		}
	}
	if i := strings.LastIndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	return strings.TrimSuffix(h, ".")
}

// PathAllowed says whether a request path is under one of the prefixes. A path with a dot segment, an encoded dot or slash, a
// backslash or a control byte is never under any: it could mean something else to the server than it means to the prefix test.
func PathAllowed(path string, prefixes []string) bool {
	if !validRequestPath(path) {
		return false
	}
	p := path
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	for _, pre := range prefixes {
		if strings.HasSuffix(pre, "/") {
			if strings.HasPrefix(p, pre) || p+"/" == pre {
				return true
			}
		} else if p == pre || strings.HasPrefix(p, pre+"/") {
			return true
		}
	}
	return false
}

// QueryAllowed says whether a request target's query string is one of queries: a target with no query is not held to them (the path decides what it is),
// and one that has a query must have exactly one of them. A `?` with nothing after it is a query of none and is refused when queries are set.
func QueryAllowed(target string, queries []string) bool {
	i := strings.IndexByte(target, '?')
	if i < 0 {
		return true
	}
	q := target[i+1:]
	for _, a := range queries {
		if q == a {
			return true
		}
	}
	return false
}

func validRequestPath(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	q := p
	if i := strings.IndexByte(q, '?'); i >= 0 {
		q = q[:i]
	}
	for i := 0; i < len(q); i++ {
		if c := q[i]; c < 0x21 || c > 0x7e || c == '\\' {
			return false
		}
	}
	l := strings.ToLower(q)
	if strings.Contains(l, "%2e") || strings.Contains(l, "%2f") || strings.Contains(l, "%5c") || strings.Contains(l, "%00") {
		return false
	}
	for _, seg := range strings.Split(q, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	return true
}

// peekNameTimeout is how long the host waits for a machine's first bytes to read a name from them, for a question about an address
// that no lookup names. A program that speaks only after the server does (SSH, SMTP) says nothing in that time, and is asked about
// by address, as it was.
const peekNameTimeout = 1500 * time.Millisecond

// PeekName reads the name that the first bytes of a connection say it is for, without taking them from br: the server name of a TLS
// hello, or the `Host` of an HTTP request. It is what the machine says, which may be anything: it is only ever shown to a person,
// as the machine's word, and no decision is made on it. "" when the bytes are neither, do not come in time, or the name is not a
// plain name (an address, an odd character, an encrypted one).
func PeekName(br *bufio.Reader, setDeadline func(time.Time) error) string {
	_ = setDeadline(time.Now().Add(peekNameTimeout))
	defer func() { _ = setDeadline(time.Time{}) }()
	b, err := br.Peek(1)
	if err != nil || len(b) == 0 {
		return ""
	}
	var name string
	switch {
	case b[0] == tlsRecordHandshake:
		hdr, err := br.Peek(5)
		if err != nil {
			return ""
		}
		n := 5 + int(hdr[3])<<8 + int(hdr[4])
		if n > br.Size() {
			return "" // a record that does not fit what is read ahead: the host does not wait for it
		}
		rec, err := br.Peek(n)
		if err != nil {
			return ""
		}
		h, _, err := ReadClientHello(bytes.NewReader(rec))
		if err != nil || h.ECH {
			return ""
		}
		name = h.SNI
	default:
		// An HTTP request head: read what has come until the blank line.
		have := 1
		var head []byte
		for {
			head, err = br.Peek(have)
			if err != nil && len(head) == 0 {
				return ""
			}
			if !LooksLikeHTTP(head) && len(head) >= 12 {
				return ""
			}
			if bytes.Contains(head, []byte("\r\n\r\n")) {
				break
			}
			if len(head) >= maxHTTPHead || len(head) >= br.Size() || err != nil {
				return ""
			}
			have = len(head) + 1
			if br.Buffered() > have {
				have = br.Buffered()
			}
		}
		req, _, err := ReadRequestHead(bytes.NewReader(head))
		if err != nil {
			return ""
		}
		name = RequestHost(req)
	}
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if name == "" || strings.ContainsAny(name, ":") {
		return ""
	}
	if _, err := dest.CheckName(name); err != nil {
		return ""
	}
	return name
}
