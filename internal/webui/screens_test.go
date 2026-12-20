package webui

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// screenFixture has a running VM "vm" in environment "shop" and a login.
func screenFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixture(t, testUI)
	tok := f.login()
	spec := `{"project_path":"/home/u/shop","owner":{"uid":1000,"gid":1000},"machines":[{"name":"vm","type":"vm","box":"images:debian/13/cloud"}]}`
	if resp, b := f.req("PUT", "/wei/1.0/environments/shop", spec, bearer(tok)); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	resp, b := f.req("POST", "/wei/1.0/environments/shop/:up", `{"provision":"never"}`, bearer(tok))
	if resp.StatusCode != 202 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, b := f.req("GET", "/wei/1.0/environments/shop", "", bearer(tok))
		if strings.Contains(string(b), `"state":"running"`) {
			return f, tok
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the machine did not start")
	return nil, ""
}

func (f *fixture) openScreen(tok string) (id, ticket string) {
	f.t.Helper()
	resp, b := f.req("POST", "/wei/1.0/environments/shop/machines/vm/screens", `{"kind":"console"}`, bearer(tok))
	if resp.StatusCode != 201 {
		f.t.Fatalf("%d %s", resp.StatusCode, b)
	}
	s := string(b)
	pick := func(key string) string {
		_, rest, _ := strings.Cut(s, `"`+key+`":"`)
		v, _, _ := strings.Cut(rest, `"`)
		return v
	}
	return pick("id"), pick("ticket")
}

func (f *fixture) dialScreen(id, query string, origin string) (*websocket.Conn, int) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	f.t.Cleanup(cancel)
	hdr := http.Header{}
	if origin != "" {
		hdr.Set("Origin", origin)
	}
	// Note: no bearer token. The ticket is the credential of a channel.
	c, resp, err := websocket.Dial(ctx, "ws://"+f.host+"/wei/1.0/environments/shop/machines/vm/screens/"+id+"/channel"+query, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		if resp == nil {
			f.t.Fatalf("dial: %v", err)
		}
		return nil, resp.StatusCode
	}
	return c, 101
}

func TestScreenChannelUsesTheTicketNotASession(t *testing.T) {
	f, tok := screenFixture(t)
	id, ticket := f.openScreen(tok)
	own := "http://" + f.host

	if _, code := f.dialScreen(id, "?ticket="+ticket, ""); code != 403 {
		t.Errorf("no Origin: %d", code)
	}
	if _, code := f.dialScreen(id, "?ticket="+ticket, "http://evil.test"); code != 403 {
		t.Errorf("foreign Origin: %d", code)
	}
	for _, q := range []string{"", "?ticket=", "?ticket=nope", "?ticket=" + tok} {
		if _, code := f.dialScreen(id, q, own); code != 401 {
			t.Errorf("%q: %d", q, code)
		}
	}
	// The ticket serves every channel, again and again.
	for i := 0; i < 3; i++ {
		c, code := f.dialScreen(id, "?ticket="+ticket, own)
		if code != 101 {
			t.Fatalf("use %d: %d", i, code)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := c.Write(ctx, websocket.MessageBinary, spice.LinkMess{ChannelType: spice.ChannelMain}.Encode()); err != nil {
			t.Fatal(err)
		}
		if _, b, err := c.Read(ctx); err != nil || !bytes.HasPrefix(b, []byte("REDQ")) {
			t.Fatalf("link reply: %q %v", b, err)
		}
		cancel()
		c.CloseNow()
	}
	// The session's own bearer token does not open a channel without the ticket.
	if _, code := f.dialScreen(id, "", own); code != 401 {
		t.Errorf("without ticket: %d", code)
	}
}

func TestScreenEndsWhenTheLoginEnds(t *testing.T) {
	f, tok := screenFixture(t)
	id, ticket := f.openScreen(tok)
	c, code := f.dialScreen(id, "?ticket="+ticket, "http://"+f.host)
	if code != 101 {
		t.Fatal(code)
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = c.Write(ctx, websocket.MessageBinary, spice.LinkMess{ChannelType: spice.ChannelMain}.Encode())
	if _, _, err := c.Read(ctx); err != nil {
		t.Fatal(err)
	}
	if f.fake.OpenScreens() != 1 {
		t.Fatalf("%d", f.fake.OpenScreens())
	}
	f.auth.Logout(tok)
	var err error
	for err == nil {
		_, _, err = c.Read(ctx)
	}
	if websocket.CloseStatus(err) != websocket.StatusGoingAway || !strings.Contains(err.Error(), "login ended") {
		t.Fatalf("%v", err)
	}
	waitFor(t, "the screen to close", func() bool { return f.fake.OpenScreens() == 0 })
}

func TestScreenEndsWhenTheLoginExpires(t *testing.T) {
	f, tok := screenFixture(t)
	f.openScreen(tok)
	f.clk.advance(48 * time.Hour)
	f.auth.ValidSession(tok, LoopbackOrigin) // noticing the expiry is what ends the screens
	waitFor(t, "the screen to close", func() bool { return f.fake.OpenScreens() == 0 })
}

func TestScreenSecretsAreNotInTheLog(t *testing.T) {
	f, tok := screenFixture(t)
	id, ticket := f.openScreen(tok)
	own := "http://" + f.host
	for _, q := range []string{"?ticket=" + ticket, "?ticket=" + ticket + "x", "?ticket=" + ticket + "&junk=1"} {
		for _, origin := range []string{own, "", "http://evil.test"} {
			if c, _ := f.dialScreen(id, q, origin); c != nil {
				c.CloseNow()
			}
		}
	}
	f.req("DELETE", "/wei/1.0/environments/shop/machines/vm/screens/"+id, "", bearer(tok))
	out := f.log.String()
	if out == "" {
		t.Fatal("nothing was logged")
	}
	for _, secret := range []string{ticket, tok} {
		if strings.Contains(out, secret) {
			t.Fatalf("the log contains a secret:\n%s", out)
		}
	}
	if strings.Contains(out, "ticket=") {
		t.Fatalf("the log contains a query string:\n%s", out)
	}
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 2000 {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestWasmIsServedCompressed(t *testing.T) {
	f := newFixture(t, testUI)
	const path = "/assets/viewer-abc123.wasm"
	plain := testUI["assets/viewer-abc123.wasm"].Data

	get := func(acceptEncoding string) (*http.Response, []byte) {
		hdr := map[string]string{}
		if acceptEncoding != "" {
			hdr["Accept-Encoding"] = acceptEncoding
		}
		// http.DefaultClient would add its own Accept-Encoding and unzip.
		req, _ := http.NewRequest("GET", f.ts.URL+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}

	resp, body := get("gzip")
	if resp.Header.Get("Content-Type") != "application/wasm" || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("%v", resp.Header)
	}
	if !strings.Contains(resp.Header.Get("Vary"), "Accept-Encoding") {
		t.Errorf("no Vary: %v", resp.Header)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("a hashed asset should be cached for good: %q", cc)
	}
	if len(body) >= len(plain)/4 {
		t.Errorf("%d bytes sent for %d", len(body), len(plain))
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(zr); !bytes.Equal(got, plain) {
		t.Fatal("the decompressed file differs")
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}

	// A second request is served from the cache with the same validator.
	resp2, _ := get("gzip, deflate;q=0.5")
	if resp2.Header.Get("ETag") != etag {
		t.Errorf("%q vs %q", resp2.Header.Get("ETag"), etag)
	}

	// Clients that don't take gzip get the file as it is, with another ETag.
	for _, ae := range []string{"", "identity", "gzip;q=0", "br"} {
		resp, body := get(ae)
		if resp.Header.Get("Content-Encoding") != "" || !bytes.Equal(body, plain) {
			t.Errorf("Accept-Encoding %q: %v", ae, resp.Header)
		}
		if resp.Header.Get("ETag") == etag {
			t.Errorf("Accept-Encoding %q: the compressed and plain forms share an ETag", ae)
		}
		if resp.Header.Get("Content-Type") != "application/wasm" {
			t.Errorf("%v", resp.Header)
		}
	}

	// Revalidation.
	req, _ := http.NewRequest("GET", f.ts.URL+path, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("If-None-Match", etag)
	r3, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r3.Body.Close()
	if r3.StatusCode != 304 {
		t.Errorf("revalidation: %d", r3.StatusCode)
	}

	// Small files and other types are not compressed.
	for _, p := range []string{"/assets/small-abc123.wasm", "/assets/app-abc123.js"} {
		req, _ := http.NewRequest("GET", f.ts.URL+p, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.Header.Get("Content-Encoding") != "" {
			t.Errorf("%s was compressed", p)
		}
	}
	if resp, _ := f.req("GET", "/assets/small-abc123.wasm", "", nil); resp.Header.Get("Content-Type") != "application/wasm" {
		t.Errorf("%v", resp.Header)
	}
}
