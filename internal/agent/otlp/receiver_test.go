package otlp

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func post(t *testing.T, h http.Handler, path, ct, enc string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, bytes.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if enc != "" {
		req.Header.Set("Content-Encoding", enc)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(b)
	zw.Close()
	return buf.Bytes()
}

func TestAcceptsTheThreeSignalsInBothFormats(t *testing.T) {
	r := New(Limits{})
	h := http.HandlerFunc(r.handle)
	for path, sig := range map[string]byte{"/v1/logs": Logs, "/v1/traces": Traces, "/v1/metrics": Metrics} {
		w := post(t, h, path, "application/x-protobuf", "", []byte("pb"+path))
		if w.Code != 200 || w.Body.Len() != 0 {
			t.Fatalf("%s: %d %q", path, w.Code, w.Body.String())
		}
		it, _ := r.Next()
		if it.Signal != sig || it.JSON || string(it.Body) != "pb"+path {
			t.Fatalf("%+v", it)
		}
		w = post(t, h, path, "application/json; charset=utf-8", "", []byte(`{"a":1}`))
		if w.Code != 200 || w.Body.String() != "{}" || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s: %d %q", path, w.Code, w.Body.String())
		}
		it, _ = r.Next()
		if !it.JSON || string(it.Body) != `{"a":1}` {
			t.Fatalf("%+v", it)
		}
	}
	if n, b := r.Accepted(); n != 6 || b == 0 {
		t.Fatal(n, b)
	}
}

func TestGzipIsUndoneAndBounded(t *testing.T) {
	r := New(Limits{MaxBody: 1000})
	h := http.HandlerFunc(r.handle)
	if w := post(t, h, "/v1/logs", "application/x-protobuf", "gzip", gz([]byte("hello"))); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if it, _ := r.Next(); string(it.Body) != "hello" {
		t.Fatalf("%q", it.Body)
	}
	// a small request that is large once undone
	if w := post(t, h, "/v1/logs", "application/x-protobuf", "gzip", gz(bytes.Repeat([]byte("a"), 100000))); w.Code != 413 {
		t.Fatalf("a gzip bomb: %d", w.Code)
	}
	if w := post(t, h, "/v1/logs", "application/x-protobuf", "gzip", []byte("not gzip")); w.Code != 400 {
		t.Fatalf("%d", w.Code)
	}
	if w := post(t, h, "/v1/logs", "application/x-protobuf", "br", []byte("x")); w.Code != 415 {
		t.Fatalf("%d", w.Code)
	}
	d := r.Drops()
	if d.Size != 1 || d.Format != 2 {
		t.Fatalf("%+v", d)
	}
}

func TestRefusesWhatIsNotOTLP(t *testing.T) {
	r := New(Limits{MaxBody: 100})
	h := http.HandlerFunc(r.handle)
	if w := post(t, h, "/v1/unknown", "application/json", "", nil); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := post(t, h, "/v1/logs", "text/plain", "", []byte("x")); w.Code != 415 {
		t.Fatal(w.Code)
	}
	req := httptest.NewRequest("GET", "/v1/logs", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Fatal(w.Code)
	}
	if w := post(t, h, "/v1/traces", "application/x-protobuf", "", make([]byte, 101)); w.Code != 413 {
		t.Fatal(w.Code)
	}
	// a body that lies about its length
	req = httptest.NewRequest("POST", "/v1/traces", io.MultiReader(strings.NewReader(strings.Repeat("a", 500))))
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.ContentLength = -1
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 413 {
		t.Fatal(w.Code)
	}
}

func TestTheQueueIsBoundedAndDropsAreCounted(t *testing.T) {
	r := New(Limits{QueueItems: 3, QueueBytes: 100})
	h := http.HandlerFunc(r.handle)
	for i := 0; i < 3; i++ {
		if w := post(t, h, "/v1/logs", "application/x-protobuf", "", []byte("x")); w.Code != 200 {
			t.Fatal(i, w.Code)
		}
	}
	w := post(t, h, "/v1/logs", "application/x-protobuf", "", []byte("x"))
	if w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("%d", w.Code)
	}
	r.Next()
	if w := post(t, h, "/v1/logs", "application/x-protobuf", "", make([]byte, 99)); w.Code != 503 {
		t.Fatalf("by bytes: %d", w.Code)
	}
	if w := post(t, h, "/v1/logs", "application/x-protobuf", "", []byte("x")); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if d := r.Drops(); d.Queue != 2 {
		t.Fatalf("%+v", d)
	}
}

func TestRateLimits(t *testing.T) {
	r := New(Limits{ReqRate: 1, ReqBurst: 5, BytesRate: 10, BytesBurst: 100})
	now := time.Unix(1000, 0)
	r.now = func() time.Time { return now }
	r.reqs.last, r.bytes.last = now, now
	h := http.HandlerFunc(r.handle)
	got429 := 0
	for i := 0; i < 8; i++ {
		if post(t, h, "/v1/logs", "application/x-protobuf", "", []byte("x")).Code == 429 {
			got429++
		}
	}
	if got429 != 3 {
		t.Fatalf("%d refused of 8 with a burst of 5", got429)
	}
	// by bytes
	now = now.Add(time.Minute)
	if w := post(t, h, "/v1/logs", "application/x-protobuf", "", make([]byte, 80)); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := post(t, h, "/v1/logs", "application/x-protobuf", "", make([]byte, 80)); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("%d", w.Code)
	}
	if d := r.Drops(); d.Rate != 4 {
		t.Fatalf("%+v", d)
	}
}

func TestTooManyAtOnce(t *testing.T) {
	r := New(Limits{InFlight: 2})
	srv := httptest.NewServer(http.HandlerFunc(r.handle))
	defer srv.Close()
	var pws []*io.PipeWriter
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		pr, pw := io.Pipe()
		pws = append(pws, pw)
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Post(srv.URL+"/v1/logs", "application/x-protobuf", pr)
			if err == nil {
				resp.Body.Close()
			}
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(r.inflight) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	resp, err := http.Post(srv.URL+"/v1/logs", "application/x-protobuf", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || r.Drops().Busy != 1 {
		t.Fatalf("%d %+v", resp.StatusCode, r.Drops())
	}
	for _, pw := range pws {
		pw.Close()
	}
	wg.Wait()
}

func TestCloseEndsNext(t *testing.T) {
	r := New(Limits{})
	h := http.HandlerFunc(r.handle)
	post(t, h, "/v1/logs", "application/x-protobuf", "", []byte("x"))
	r.Close()
	if _, ok := r.Next(); !ok {
		t.Fatal("the queue is drained first")
	}
	if _, ok := r.Next(); ok {
		t.Fatal("closed and empty")
	}
	if w := post(t, h, "/v1/logs", "application/x-protobuf", "", []byte("x")); w.Code != 503 {
		t.Fatal(w.Code)
	}
}

func TestListenIsLoopbackOnly(t *testing.T) {
	lns, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lns {
		l.Close()
		if !strings.HasPrefix(l.Addr().String(), "127.0.0.1:") && !strings.HasPrefix(l.Addr().String(), "[::1]:") {
			t.Errorf("listens on %s", l.Addr())
		}
	}
}
