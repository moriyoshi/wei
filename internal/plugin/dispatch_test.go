package plugin

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/api"
)

// answerWith dials a plugin made of h and forwards a GET to it, as the dispatcher does.
func answerWith(t *testing.T, h http.Handler, hdr http.Header, drop func(string)) (*answer, *Refusal) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	dial := func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	ep := Endpoint{Name: "x", MaxResponse: 4096, MaxRequest: 4096}
	req := &http.Request{Method: "GET", URL: &url.URL{Path: "/v1/x"}, Header: hdr}
	return forward(context.Background(), dial, ep, Caller{Kind: api.PluginCallerMachine, Machine: "web"}, "shop", req, nil, drop)
}

func setting(kv ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil // no sniffing: a header that is not set is not there
		for i := 0; i+1 < len(kv); i += 2 {
			w.Header().Add(kv[i], kv[i+1])
		}
		_, _ = w.Write([]byte("ok"))
	})
}

// A plugin that is hostile sets headers that would act on whoever reads the answer; none of them gets through, and each is told once to drop.
func TestAPluginsDangerousResponseHeadersAreDropped(t *testing.T) {
	dangerous := []string{"Set-Cookie", "Set-Cookie2", "Content-Security-Policy", "Content-Security-Policy-Report-Only", "Location", "Refresh", "Link",
		"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Strict-Transport-Security", "X-Frame-Options", "X-Content-Type-Options",
		"Clear-Site-Data", "Alt-Svc", "Public-Key-Pins", "WWW-Authenticate", "Authentication-Info", "Content-Location", "Content-Range", "Accept-Ranges",
		"Vary", "Server", "X-Powered-By", "Report-To", "Permissions-Policy", "Cross-Origin-Opener-Policy",
		"Wei-Refused", "Wei-Caller", "wei-machine", "X-Wei-Plugin", "X-Wei-Anything", "X-Custom"}
	var kv []string
	for _, n := range dangerous {
		kv = append(kv, n, "evil")
	}
	var told []string
	a, ref := answerWith(t, setting(kv...), nil, func(n string) { told = append(told, http.CanonicalHeaderKey(n)) })
	if ref != nil {
		t.Fatal(ref)
	}
	if len(a.Header) != 0 {
		t.Errorf("headers got through: %v", a.Header)
	}
	for _, n := range dangerous {
		if !slices.Contains(told, http.CanonicalHeaderKey(n)) {
			t.Errorf("%s was dropped without a word", n)
		}
	}
	if slices.Contains(told, "Date") || slices.Contains(told, "Content-Length") {
		t.Errorf("the server's own headers are not news: %v", told)
	}
}

func TestAPluginsAllowedResponseHeadersPass(t *testing.T) {
	a, ref := answerWith(t, setting("Content-Type", "application/x-git-upload-pack-advertisement", "Cache-Control", "no-cache, max-age=0", "Expires", "Fri, 01 Jan 1980 00:00:00 GMT",
		"Pragma", "no-cache", "ETag", `"abc"`, "Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT", "Retry-After", "30",
		"Content-Disposition", `attachment; filename="../../etc/pa;ss.txt"; name=x`), nil, nil)
	if ref != nil {
		t.Fatal(ref)
	}
	want := map[string]string{"Content-Type": "application/x-git-upload-pack-advertisement", "Cache-Control": "no-cache, max-age=0", "Expires": "Fri, 01 Jan 1980 00:00:00 GMT",
		"Pragma": "no-cache", "Etag": `"abc"`, "Last-Modified": "Mon, 02 Jan 2006 15:04:05 GMT", "Retry-After": "30", "Content-Disposition": `attachment; filename=pass.txt`}
	for k, v := range want {
		if got := a.Header.Get(k); got != v {
			t.Errorf("%s: %q, want %q", k, got, v)
		}
	}
	if len(a.Header) != len(want) {
		t.Errorf("more than the allowed: %v", a.Header)
	}
}

func TestAResponseHeaderWithABadValueIsDropped(t *testing.T) {
	for name, kv := range map[string][]string{
		"a type that is not one":           {"Content-Type", "not a type"},
		"a disposition of another kind":    {"Content-Disposition", "form-data; name=x"},
		"a value that is too long":         {"Cache-Control", strings.Repeat("a", maxHeaderValue+1)},
		"a value with bytes outside ASCII": {"Pragma", "caf\xc3\xa9"},
	} {
		var told []string
		a, ref := answerWith(t, setting(kv...), nil, func(n string) { told = append(told, n) })
		if ref != nil || len(a.Header) != 0 || len(told) != 1 {
			t.Errorf("%s: %v %v %v", name, a, ref, told)
		}
	}
	// Only the first value of a header is kept.
	a, _ := answerWith(t, setting("Cache-Control", "no-store", "Cache-Control", "public"), nil, nil)
	if got := a.Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
		t.Errorf("%v", got)
	}
}

// An answer that is encoded, or whose status the daemon would not pass on, is refused rather than forwarded with its header taken off.
func TestAnEncodedOrOddAnswerIsRefused(t *testing.T) {
	if _, ref := answerWith(t, setting("Content-Encoding", "gzip"), nil, nil); ref == nil || ref.Status != 502 || ref.Code != api.CodePluginBadAnswer || !strings.Contains(ref.Message, "Content-Encoding") {
		t.Errorf("an encoded answer: %v, want 502 plugin_bad_answer (the plugin is up, so not plugin_down)", ref)
	}
	if a, ref := answerWith(t, setting("Content-Encoding", "identity"), nil, nil); ref != nil || a.Status != 200 {
		t.Errorf("identity is no encoding: %v %v", a, ref)
	}
	sw := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusSwitchingProtocols) })
	if a, ref := answerWith(t, sw, nil, nil); ref == nil || ref.Status != 502 || ref.Code != api.CodePluginBadAnswer {
		t.Errorf("a 101: %v %v, want 502 plugin_bad_answer", a, ref)
	}
}

// The plugin is asked for no compression, and never sees a credential or a Wei-* header the caller wrote.
func TestWhatTheCallerWroteThatAPluginMustNotSee(t *testing.T) {
	var mu sync.Mutex
	var got http.Header
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
	})
	in := http.Header{"Authorization": {"Bearer secret"}, "Cookie": {"session=secret"}, "Cookie2": {"x"}, "Proxy-Authorization": {"Basic x"}, "Accept-Encoding": {"gzip"},
		"Wei-Machine": {"evil"}, "wei-caller": {"daemon"}, "X-Mine": {"1"}, "Accept": {"application/json"}}
	if _, ref := answerWith(t, h, in, nil); ref != nil {
		t.Fatal(ref)
	}
	for _, n := range []string{"Authorization", "Cookie", "Cookie2", "Proxy-Authorization", "Accept-Encoding"} {
		if v := got.Get(n); v != "" {
			t.Errorf("the plugin got %s: %q", n, v)
		}
	}
	if got.Get("Wei-Machine") != "web" || got.Get("Wei-Caller") != "machine" || got.Get("X-Mine") != "1" || got.Get("Accept") != "application/json" {
		t.Errorf("%v", got)
	}
}
