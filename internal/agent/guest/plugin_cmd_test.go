package guest

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// serveOnce answers each connection of ln with the HTTP handler h, one request to a connection (as a plugin's socket does).
func serveOnce(t *testing.T, ln net.Listener, h http.Handler) {
	t.Helper()
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

func TestPluginCallReachesTheSocketAndSaysTheStatus(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	serveOnce(t, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/missing" {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		w.Header().Set("X-Seen", r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("X-A")+" "+string(b))
		_, _ = io.WriteString(w, "hello")
	}))
	var out, errOut bytes.Buffer
	code := PluginMain([]string{"call", "-socket", sock, "-H", "X-A: 1", "-data", "xyz", "-i", "certs", "post", "/v1/echo?q=1"}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "200 OK") || !strings.Contains(out.String(), "X-Seen: POST /v1/echo?q=1 1 xyz") || !strings.HasSuffix(out.String(), "hello") {
		t.Errorf("the answer: %q", out.String())
	}
	// The body from standard input; a 404 is exit 22, with the body still printed.
	out.Reset()
	errOut.Reset()
	code = PluginMain([]string{"call", "-socket", sock, "-data", "-", "certs", "GET", "/missing"}, strings.NewReader("in"), &out, &errOut)
	if code != 22 || !strings.Contains(out.String(), "no") || !strings.Contains(errOut.String(), "HTTP 404") {
		t.Errorf("a 404: exit %d out %q err %q", code, out.String(), errOut.String())
	}
}

func TestPluginCallRefusesWhatItCannotSend(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"nothing"},
		{"call", "certs", "GET"},
		{"call", "certs", "GET", "no-slash"},
		{"call", "-H", "no colon", "-socket", "/nonexistent", "certs", "GET", "/x"},
	} {
		var out, errOut bytes.Buffer
		if code := PluginMain(args, strings.NewReader(""), &out, &errOut); code == 0 {
			t.Errorf("%v was taken: %q", args, out.String())
		}
	}
	// A plugin name is a name, not a path: the socket's folder is made from it.
	var out, errOut bytes.Buffer
	if code := PluginMain([]string{"call", "../../etc", "GET", "/x"}, strings.NewReader(""), &out, &errOut); code == 0 {
		t.Errorf("a name with .. was taken")
	}
}

func TestPluginConnectCopiesBothWays(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b, _ := io.ReadAll(c)
		_, _ = c.Write([]byte("echo:" + string(b)))
	}()
	t.Cleanup(func() { _ = ln.Close() })
	var out, errOut bytes.Buffer
	if code := PluginMain([]string{"connect", "-tcp", ln.Addr().String()}, strings.NewReader("abc\n"), &out, &errOut); code != 0 || out.String() != "echo:abc\n" {
		t.Errorf("exit %d out %q err %q", code, out.String(), errOut.String())
	}
}
