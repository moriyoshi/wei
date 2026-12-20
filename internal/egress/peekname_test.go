package egress

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// PeekName reads the name that a connection's first bytes carry, and leaves the bytes where they are.
func TestPeekNameReadsTheHelloAndTheHostAndKeepsTheBytes(t *testing.T) {
	hello := helloOf(t, "claimed.example.org", nil)
	http := "GET /x HTTP/1.1\r\nHost: Mirror.Example.org:8080\r\nUser-Agent: t\r\n\r\n"
	for name, c := range map[string]struct {
		in   []byte
		want string
	}{
		"a TLS hello":                    {hello, "claimed.example.org"},
		"an HTTP request":                {[]byte(http), "mirror.example.org"},
		"an HTTP request for an address": {[]byte("GET / HTTP/1.1\r\nHost: 203.0.113.9\r\n\r\n"), ""},
		"an IPv6 Host":                   {[]byte("GET / HTTP/1.1\r\nHost: [2001:db8::1]:80\r\n\r\n"), ""},
		"a hello with no name":           {helloOf(t, "", nil), ""},
		"something else":                 {[]byte("SSH-2.0-OpenSSH_9.6\r\n"), ""},
		"a Host with a space":            {[]byte("GET / HTTP/1.1\r\nHost: a b.example.org\r\n\r\n"), ""},
		"a Host with odd bytes":          {[]byte("GET / HTTP/1.1\r\nHost: a\x01.example.org\r\n\r\n"), ""},
		"no Host at all":                 {[]byte("GET / HTTP/1.0\r\n\r\n"), ""},
		"a request line only":            {[]byte("GET / HTTP/1.1\r\n"), ""},
		"a name longer than 253":         {[]byte("GET / HTTP/1.1\r\nHost: " + strings.Repeat("a", 300) + ".org\r\n\r\n"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			go func() {
				_, _ = b.Write(c.in)
				// a request line with no end: the writer goes quiet, and the peek gives up at its deadline
			}()
			br := bufio.NewReaderSize(a, 32<<10)
			if got := PeekName(br, a.SetReadDeadline); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
			// Whatever it did, the bytes are all still there for the relay.
			_ = a.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
			rest, _ := io.ReadAll(io.LimitReader(br, int64(len(c.in))))
			if !bytes.Equal(rest, c.in) {
				t.Errorf("the peek took bytes: %d of %d left", len(rest), len(c.in))
			}
		})
	}
}

func TestPeekNameWaitsForAnHTTPHeadThatArrivesInPieces(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() {
		for _, part := range []string{"GE", "T / HT", "TP/1.1\r\nHo", "st: slow.example.org\r\n", "\r\n"} {
			_, _ = b.Write([]byte(part))
			time.Sleep(50 * time.Millisecond)
		}
	}()
	br := bufio.NewReaderSize(a, 32<<10)
	if got := PeekName(br, a.SetReadDeadline); got != "slow.example.org" {
		t.Errorf("got %q", got)
	}
}

func TestPeekNameGivesUpWhenNothingComesAndDoesNotLeaveADeadline(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	br := bufio.NewReaderSize(a, 32<<10)
	start := time.Now()
	if got := PeekName(br, a.SetReadDeadline); got != "" {
		t.Errorf("got %q", got)
	}
	if d := time.Since(start); d < time.Second || d > 3*time.Second {
		t.Errorf("it waited %v", d)
	}
	// The deadline is cleared: a later read waits for data and gets it.
	go func() { time.Sleep(100 * time.Millisecond); _, _ = b.Write([]byte("hi")) }()
	buf := make([]byte, 2)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "hi" {
		t.Errorf("a read after the peek: %q %v", buf, err)
	}
}

func TestPeekNameSaysNothingForAnEncryptedNameOrAHostileHello(t *testing.T) {
	for name, in := range map[string][]byte{
		"ech":               withExtensions(append(sniExt("outer.example"), ext(0xfe0d, []byte{0, 1, 2})...)),
		"a name with a nul": withExtensions(sniExt("a\x00.example")),
		"a huge record":     {22, 3, 1, 0xff, 0xff},
		"a zero record":     {22, 3, 1, 0, 0},
		"an sslv2 hello":    {0x80, 0x2e, 1, 3, 1},
		"a truncated hello": withExtensions(sniExt("a.example"))[:30],
	} {
		t.Run(name, func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			go func() { _, _ = b.Write(in); _ = b.Close() }()
			if got := PeekName(bufio.NewReaderSize(a, 32<<10), a.SetReadDeadline); got != "" {
				t.Errorf("got %q", got)
			}
		})
	}
}
