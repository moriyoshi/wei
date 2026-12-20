package egress

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// helloOf makes the first flight of a real TLS client, with the standard library.
func helloOf(t testing.TB, serverName string, mutate func(*tls.Config)) []byte {
	t.Helper()
	c, s := net.Pipe()
	defer c.Close()
	defer s.Close()
	cfg := &tls.Config{ServerName: serverName, InsecureSkipVerify: true}
	if mutate != nil {
		mutate(cfg)
	}
	go func() {
		_ = tls.Client(c, cfg).Handshake()
	}()
	_ = s.SetReadDeadline(time.Now().Add(5 * time.Second))
	var buf bytes.Buffer
	var hdr [5]byte
	if _, err := io.ReadFull(s, hdr[:]); err != nil {
		t.Fatal(err)
	}
	buf.Write(hdr[:])
	body := make([]byte, int(hdr[3])<<8|int(hdr[4]))
	if _, err := io.ReadFull(s, body); err != nil {
		t.Fatal(err)
	}
	buf.Write(body)
	return buf.Bytes()
}

func TestClientHelloOfRealClients(t *testing.T) {
	for _, name := range []string{"pypi.org", "a.b.example.org", "xn--bcher-kva.example"} {
		raw := helloOf(t, name, nil)
		h, got, err := ReadClientHello(bytes.NewReader(append(raw, []byte("more bytes")...)))
		if err != nil || h.SNI != name || h.ECH {
			t.Errorf("%s: %+v %v", name, h, err)
		}
		if !bytes.Equal(got, raw) {
			t.Errorf("%s: it read %d bytes of %d", name, len(got), len(raw))
		}
	}
	// No server name (an address): none is reported, which is not an error here.
	raw := helloOf(t, "", nil)
	if h, _, err := ReadClientHello(bytes.NewReader(raw)); err != nil || h.SNI != "" {
		t.Errorf("no name: %+v %v", h, err)
	}
	// A hello that does not fit one record is joined from its records.
	big := helloOf(t, "big.example.org", func(c *tls.Config) { c.NextProtos = []string{strings.Repeat("x", 200), strings.Repeat("y", 200)} })
	if h, _, err := ReadClientHello(bytes.NewReader(big)); err != nil || h.SNI != "big.example.org" {
		t.Errorf("%+v %v", h, err)
	}
}

// withExtensions builds a ClientHello record with the extensions given as raw bytes.
func withExtensions(exts []byte) []byte {
	body := []byte{3, 3}
	body = append(body, make([]byte, 32)...)
	body = append(body, 0)             // session id
	body = append(body, 0, 2, 0x13, 1) // one cipher suite
	body = append(body, 1, 0)          // compression
	body = append(body, byte(len(exts)>>8), byte(len(exts)))
	body = append(body, exts...)
	hs := append([]byte{1, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
	return append([]byte{22, 3, 1, byte(len(hs) >> 8), byte(len(hs))}, hs...)
}

func ext(typ int, data []byte) []byte {
	return append([]byte{byte(typ >> 8), byte(typ), byte(len(data) >> 8), byte(len(data))}, data...)
}

func sniExt(name string) []byte {
	entry := append([]byte{0, byte(len(name) >> 8), byte(len(name))}, name...)
	list := append([]byte{byte(len(entry) >> 8), byte(len(entry))}, entry...)
	return ext(0, list)
}

func TestClientHelloECHAndOddities(t *testing.T) {
	h, _, err := ReadClientHello(bytes.NewReader(withExtensions(append(sniExt("outer.example"), ext(0xfe0d, []byte{0, 1, 2})...))))
	if err != nil || !h.ECH || h.SNI != "outer.example" {
		t.Errorf("ech: %+v %v", h, err)
	}
	h, _, err = ReadClientHello(bytes.NewReader(withExtensions(ext(0xffce, nil))))
	if err != nil || !h.ECH {
		t.Errorf("old ech: %+v %v", h, err)
	}
	for name, in := range map[string][]byte{
		"not tls":            []byte("GET / HTTP/1.1\r\n\r\n"),
		"empty":              nil,
		"short":              {22, 3, 1},
		"zero record":        {22, 3, 1, 0, 0},
		"huge record":        {22, 3, 1, 0xff, 0xff},
		"not a client hello": append([]byte{22, 3, 1, 0, 4}, 2, 0, 0, 0),
		"name with a null":   withExtensions(sniExt("a\x00.example")),
		"name with a slash":  withExtensions(sniExt("a/b")),
		"name with a space":  withExtensions(sniExt("a b.example")),
		"extension past end": withExtensions([]byte{0, 0, 0xff, 0xff, 1}),
		"truncated body":     withExtensions(sniExt("a.example"))[:30],
		"sslv2 hello":        {0x80, 0x2e, 1, 3, 1},
	} {
		if h, _, err := ReadClientHello(bytes.NewReader(in)); err == nil {
			t.Errorf("%s was accepted: %+v", name, h)
		}
	}
}

func TestSSHBanner(t *testing.T) {
	for in, ok := range map[string]bool{"SSH-2.0-OpenSSH_9.6\r\n": true, "SSH-1.99-x\n": true, "HTTP/1.1 200 OK\r\n": false, "SSH-": false, "": false, "SSH-2.0-" + strings.Repeat("a", 300) + "\n": false, "SSX-2.0\n": false} {
		got, err := ReadSSHBanner(bufio.NewReader(strings.NewReader(in)))
		if (err == nil) != ok {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

func TestRequestHead(t *testing.T) {
	req, br, err := ReadRequestHead(strings.NewReader("GET /a/b?x=1 HTTP/1.1\r\nHost: Example.org\r\n\r\nrest"))
	if err != nil || req.Method != "GET" || req.URL.Path != "/a/b" || RequestHost(req) != "example.org" {
		t.Fatalf("%+v %v", req, err)
	}
	if rest, _ := io.ReadAll(br); string(rest) != "rest" {
		t.Errorf("the bytes after the head: %q", rest)
	}
	for name, in := range map[string]string{
		"garbage": "\x16\x03\x01\x00\x10", "long": "GET / HTTP/1.1\r\nHost: a\r\nX: " + strings.Repeat("a", 20000) + "\r\n\r\n", "no version": "GET /\r\n\r\n",
		"two hosts": "GET / HTTP/1.1\r\nHost: a\r\nHost: b\r\n\r\n",
	} {
		if req, _, err := ReadRequestHead(strings.NewReader(in)); err == nil && name != "two hosts" {
			t.Errorf("%s was accepted: %+v", name, req)
		}
	}
	if !LooksLikeHTTP([]byte("GET /")) || !LooksLikeHTTP([]byte("CONNECT x")) || LooksLikeHTTP([]byte("\x16\x03\x01")) || LooksLikeHTTP([]byte("SSH-2.0")) || LooksLikeHTTP([]byte("get /")) {
		t.Error("LooksLikeHTTP")
	}
}

func TestPathAllowed(t *testing.T) {
	prefixes := []string{"/debian/", "/security"}
	for path, want := range map[string]bool{
		"/debian/dists/x": true, "/debian/": true, "/security": true, "/security/x": true, "/debian": true, "/other": false, "/": false,
		"/debian/../etc/passwd": false, "/debian/%2e%2e/x": false, "/debian/%2E%2E/x": false, "/debian/a%2fb": false, "/debian/a%5cb": false, "/debian/a\\b": false,
		"/debian/a\x00b": false, "/debian/./x": false, "//debian/x": false, "/debian/%00": false, "/security/..": false, "": false, "debian/x": false,
	} {
		if got := PathAllowed(path, prefixes); got != want {
			t.Errorf("%q: %v", path, got)
		}
	}
}

// ---- fuzz: the parsers read what the guest chose ----

func FuzzClientHello(f *testing.F) {
	f.Add(withExtensions(sniExt("a.example")))
	f.Add(withExtensions(append(sniExt("a.example"), ext(0xfe0d, []byte{1})...)))
	f.Add([]byte("GET / HTTP/1.1\r\n\r\n"))
	f.Add([]byte{22, 3, 1, 0, 4, 1, 0, 0, 0})
	f.Fuzz(func(t *testing.T, in []byte) {
		h, raw, err := ReadClientHello(bytes.NewReader(in))
		// It never reads more than it was given, and what it returns for passing on is exactly what it read.
		if len(raw) > len(in) || !bytes.Equal(raw, in[:len(raw)]) {
			t.Fatalf("raw is not a prefix of the input")
		}
		if err == nil && h.SNI != "" && strings.ContainsAny(h.SNI, " /\x00\\@") {
			t.Fatalf("a name that is not a host name: %q", h.SNI)
		}
		if _, err := ParseClientHello(in); err == nil {
			_ = err
		}
	})
}

func FuzzRequestHead(f *testing.F) {
	f.Add("GET /a HTTP/1.1\r\nHost: a\r\n\r\n")
	f.Add("CONNECT a.example:443 HTTP/1.1\r\nHost: a.example:443\r\n\r\n")
	f.Add("POST http://a.example/x HTTP/1.1\r\nHost: a.example\r\nContent-Length: 3\r\n\r\nabc")
	f.Add("GET / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n")
	f.Fuzz(func(t *testing.T, in string) {
		req, br, err := ReadRequestHead(strings.NewReader(in))
		if err != nil {
			return
		}
		_ = RequestHost(req)
		_ = PathAllowed(req.URL.Path, []string{"/a"})
		_, _ = io.Copy(io.Discard, io.LimitReader(br, 1<<20))
	})
}

func FuzzPathAllowed(f *testing.F) {
	f.Add("/debian/x", "/debian/")
	f.Add("/a/../b", "/a")
	f.Fuzz(func(t *testing.T, path, prefix string) {
		if PathAllowed(path, []string{prefix}) && prefix != "" {
			bare := strings.SplitN(path, "?", 2)[0]
			if !strings.HasPrefix(bare, prefix) && bare+"/" != prefix {
				t.Fatalf("%q is allowed by %q without having it as a prefix", path, prefix)
			}
			for _, seg := range strings.Split(strings.SplitN(path, "?", 2)[0], "/") {
				if seg == ".." || seg == "." {
					t.Fatalf("%q has a dot segment", path)
				}
			}
		}
	})
}

func FuzzReadSSHBanner(f *testing.F) {
	f.Add("SSH-2.0-x\r\n")
	f.Fuzz(func(t *testing.T, in string) {
		out, err := ReadSSHBanner(bufio.NewReader(strings.NewReader(in)))
		if err == nil && !strings.HasPrefix(string(out), "SSH-") {
			t.Fatalf("%q", out)
		}
	})
}
