package provision

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A closed browser tab sends a close frame with no status code (1005). That is
// the client leaving: the stream must report EOF, not an error that would be
// logged as a failure.
func TestClosingWithoutStatusIsEOF(t *testing.T) {
	got := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		s := newWSStream(r.Context(), c)
		_, err = s.Read(make([]byte, 16))
		got <- err
	}))
	defer srv.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Skip(err)
	}
	defer conn.Close()
	io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	br := bufio.NewReader(conn)
	if line, _ := br.ReadString('\n'); !strings.Contains(line, "101") {
		t.Fatalf("handshake: %q", line)
	}
	for {
		l, _ := br.ReadString('\n')
		if l == "\r\n" || l == "" {
			break
		}
	}
	// A masked close frame with an empty payload.
	conn.Write([]byte{0x88, 0x80, 1, 2, 3, 4})
	select {
	case err := <-got:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("Read = %v, want EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no result")
	}
	_ = context.Background
}
