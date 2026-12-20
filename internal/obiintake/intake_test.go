package obiintake

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/internal/otlprouter"
)

type got struct {
	env, machine, source string
	sig                  otlprouter.Signal
	json                 bool
	body                 []byte
}

type rec struct {
	mu  sync.Mutex
	got []got
}

func (r *rec) Submit(env, machine, source string, sig otlprouter.Signal, isJSON bool, body []byte) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, got{env, machine, source, sig, isJSON, append([]byte(nil), body...)})
	return 1
}

func (r *rec) all() []got {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]got(nil), r.got...)
}

func do(t *testing.T, port int, method, path string, hdr map[string]string, body []byte) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestTheTokenSaysWhichMachineAndTheBodyIsNotRead(t *testing.T) {
	r := &rec{}
	in := New(r)
	defer in.Close()
	port, err := in.Port()
	if err != nil {
		t.Fatal(err)
	}
	if p2, _ := in.Port(); p2 != port {
		t.Fatal("another listener")
	}
	a, b := in.Token(Key{"shop", "a"}), in.Token(Key{"shop", "b"})
	if len(a) != 32 || a == b || in.Token(Key{"shop", "a"}) != a {
		t.Fatalf("%q %q", a, b)
	}
	forged := []byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"wei.machine","value":{"stringValue":"b"}}]}}]}`)
	if code, _ := do(t, port, "POST", "/v1/traces", map[string]string{"Authorization": "Bearer " + a, "Content-Type": "application/json; charset=utf-8"}, forged); code != 200 {
		t.Fatal(code)
	}
	opaque := []byte{0xff, 0x00, 0x01}
	if code, _ := do(t, port, "POST", "/v1/metrics", map[string]string{"Authorization": "Bearer " + b, "Content-Type": "application/x-protobuf"}, opaque); code != 200 {
		t.Fatal(code)
	}
	g := r.all()
	if len(g) != 2 {
		t.Fatalf("%+v", g)
	}
	if g[0].env != "shop" || g[0].machine != "a" || g[0].source != "otlp" || g[0].sig != otlprouter.Traces || !g[0].json || !bytes.Equal(g[0].body, forged) {
		t.Errorf("%+v", g[0])
	}
	if g[1].machine != "b" || g[1].sig != otlprouter.Metrics || g[1].json || !bytes.Equal(g[1].body, opaque) {
		t.Errorf("%+v", g[1])
	}
	if s := in.StatsOf(Key{"shop", "a"}); s.Requests != 1 || s.Bytes != int64(len(forged)) {
		t.Errorf("%+v", s)
	}
}

func TestRefusals(t *testing.T) {
	r := &rec{}
	in := New(r)
	defer in.Close()
	port, _ := in.Port()
	tok := in.Token(Key{"shop", "a"})
	good := map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"}
	with := func(k, v string) map[string]string {
		m := map[string]string{}
		for kk, vv := range good {
			m[kk] = vv
		}
		if v == "" {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	for _, c := range []struct {
		name         string
		method, path string
		hdr          map[string]string
		body         []byte
		want         int
	}{
		{"no token", "POST", "/v1/traces", with("Authorization", ""), []byte("{}"), 401},
		{"a token nobody has", "POST", "/v1/traces", with("Authorization", "Bearer "+strings.Repeat("0", 32)), []byte("{}"), 401},
		{"short token", "POST", "/v1/traces", with("Authorization", "Bearer abc"), []byte("{}"), 401},
		{"basic", "POST", "/v1/traces", with("Authorization", "Basic "+tok), []byte("{}"), 401},
		{"logs are not taken", "POST", "/v1/logs", good, []byte("{}"), 404},
		{"get", "GET", "/v1/traces", good, nil, 405},
		{"content type", "POST", "/v1/traces", with("Content-Type", "text/plain"), []byte("{}"), 415},
		{"compressed", "POST", "/v1/traces", with("Content-Encoding", "gzip"), []byte("{}"), 415},
		{"too large", "POST", "/v1/traces", good, make([]byte, MaxBody+1), 413},
	} {
		if code, _ := do(t, port, c.method, c.path, c.hdr, c.body); code != c.want {
			t.Errorf("%s: %d, want %d", c.name, code, c.want)
		}
	}
	if len(r.all()) != 0 {
		t.Fatalf("a refused request was passed on: %d", len(r.all()))
	}
	in.Forget(Key{"shop", "a"})
	if code, _ := do(t, port, "POST", "/v1/traces", good, []byte("{}")); code != 401 {
		t.Errorf("a forgotten token: %d", code)
	}
}
