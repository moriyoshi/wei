//go:build !windows

package guest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// proxyRig is an egress manager (the agent's half) with a host that answers each opening as the test says.
type proxyRig struct {
	t    *testing.T
	m    *egressManager
	root string
	addr string

	mu     sync.Mutex
	opens  []api.EgressOpen
	answer func(api.EgressOpen) (api.EgressOpened, func(st *mux.Stream, br *bufio.Reader))
	host   *mux.Session
}

func newProxyRig(t *testing.T) *proxyRig {
	t.Helper()
	r := &proxyRig{t: t, root: t.TempDir()}
	r.m = newEgressManager(t.TempDir(), nil)
	r.m.settings = newRootedEgressSettings(r.root)
	r.m.listenAddrs = func(int) []string { return []string{"127.0.0.1:0"} }
	r.m.openTimeout = 3 * time.Second
	t.Cleanup(r.m.close)
	st, err := r.m.set(api.EgressConfig{Proxy: &api.EgressProxy{Port: 3128}})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Listening) == 0 {
		t.Fatalf("no listener: %+v", st)
	}
	r.addr = st.Listening[0]
	return r
}

// attach connects a host that answers through r.answer.
func (r *proxyRig) attach() {
	a, b := net.Pipe()
	go r.m.attach(a, bufio.NewReader(a))
	sess, err := mux.Server(bufio.NewReader(b), b, b, mux.Config{})
	if err != nil {
		r.t.Fatal(err)
	}
	r.host = sess
	r.t.Cleanup(func() { _ = sess.Close() })
	go func() {
		for {
			st, _, err := sess.Accept(context.Background())
			if err != nil {
				return
			}
			go r.serve(st)
		}
	}()
	for i := 0; i < 200 && r.m.session() == nil; i++ {
		time.Sleep(5 * time.Millisecond)
	}
}

func (r *proxyRig) serve(st *mux.Stream) {
	defer st.Close()
	br := bufio.NewReader(st)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return
	}
	var o api.EgressOpen
	if json.Unmarshal(line, &o) != nil {
		return
	}
	r.mu.Lock()
	r.opens = append(r.opens, o)
	ans := r.answer
	r.mu.Unlock()
	reply, after := api.EgressOpened{OK: true}, func(st *mux.Stream, br *bufio.Reader) {}
	if ans != nil {
		reply, after = ans(o)
	}
	b, _ := json.Marshal(reply)
	_, _ = st.Write(append(b, '\n'))
	if !reply.OK {
		_ = st.CloseWrite()
		_, _ = io.Copy(io.Discard, st)
		return
	}
	after(st, br)
}

func (r *proxyRig) lastOpen() api.EgressOpen {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.opens) == 0 {
		r.t.Fatal("the host got no opening")
	}
	return r.opens[len(r.opens)-1]
}

// raw sends bytes to the proxy and reads the answer's head.
func (r *proxyRig) raw(req string) (*http.Response, string) {
	r.t.Helper()
	c, err := net.Dial("tcp", r.addr)
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(c, req)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		r.t.Fatalf("%q: %v", req, err)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestProxyTurnsRequestsIntoOpenings(t *testing.T) {
	r := newProxyRig(t)
	r.attach()
	r.answer = func(o api.EgressOpen) (api.EgressOpened, func(*mux.Stream, *bufio.Reader)) {
		return api.EgressOpened{OK: true}, func(st *mux.Stream, br *bufio.Reader) {
			// echo what the program sends, upper-cased, to see both directions
			buf := make([]byte, 64)
			n, _ := br.Read(buf)
			_, _ = st.Write(bytes.ToUpper(buf[:n]))
			_ = st.CloseWrite()
			_, _ = io.Copy(io.Discard, br)
		}
	}
	for in, want := range map[string]api.EgressOpen{
		"CONNECT example.org:443 HTTP/1.1\r\nHost: example.org:443\r\n\r\n": {Kind: "connect", Host: "example.org", Port: 443},
		"CONNECT 8.8.8.8:853 HTTP/1.1\r\n\r\n":                              {Kind: "connect", Host: "8.8.8.8", Port: 853},
		"CONNECT [2606:4700::1111]:443 HTTP/1.1\r\n\r\n":                    {Kind: "connect", Host: "2606:4700::1111", Port: 443},
		"CONNECT Example.ORG.:8443 HTTP/1.1\r\n\r\n":                        {Kind: "connect", Host: "example.org", Port: 8443},
	} {
		c, err := net.Dial("tcp", r.addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		io.WriteString(c, in)
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%q: %v %v", in, resp, err)
		}
		io.WriteString(c, "ping")
		got, _ := io.ReadAll(br)
		c.Close()
		if string(got) != "PING" {
			t.Errorf("%q: the bytes came back as %q", in, got)
		}
		o := r.lastOpen()
		if tg, err := o.Check(); err != nil || o.Kind != want.Kind || tg.Host() != want.Host || o.Port != want.Port {
			t.Errorf("%q: the host was asked for %+v, want %+v", in, o, want)
		}
	}
	// A request in absolute form is passed on in origin form with the Host of the address, once.
	r.answer = func(o api.EgressOpen) (api.EgressOpened, func(*mux.Stream, *bufio.Reader)) {
		return api.EgressOpened{OK: true}, func(st *mux.Stream, br *bufio.Reader) {
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			_, _ = io.WriteString(st, "HTTP/1.1 200 OK\r\nContent-Length: "+itoa(len(req.RequestURI+"|"+req.Host+"|"+req.Header.Get("Proxy-Connection")))+"\r\n\r\n"+req.RequestURI+"|"+req.Host+"|"+req.Header.Get("Proxy-Connection"))
			_ = st.CloseWrite()
			// Like the host (relay.go, finish): a Close before the agent has finished its side sends a reset, which drops the
			// answer the agent has not read yet. It failed under load with "unexpected EOF".
			_, _ = io.Copy(io.Discard, br)
		}
	}
	resp, body := r.raw("GET http://Example.org:8080/a/b?x=1 HTTP/1.1\r\nHost: Example.org:8080\r\nProxy-Connection: keep-alive\r\n\r\n")
	if resp.StatusCode != 200 || body != "/a/b?x=1|Example.org:8080|" {
		t.Errorf("%d %q", resp.StatusCode, body)
	}
	if o := r.lastOpen(); o.Kind != "http" || !strings.EqualFold(o.Host, "example.org") || o.Port != 8080 {
		t.Errorf("%+v", o)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestProxyAnswersWhatItWillNotTake(t *testing.T) {
	r := newProxyRig(t)
	r.attach()
	for name, tc := range map[string]struct {
		req    string
		status int
	}{
		"origin form":     {"GET /index.html HTTP/1.1\r\nHost: x\r\n\r\n", 400},
		"https absolute":  {"GET https://example.org/ HTTP/1.1\r\n\r\n", 400},
		"userinfo":        {"GET http://u:p@example.org/ HTTP/1.1\r\n\r\n", 400},
		"bad port":        {"CONNECT example.org:0 HTTP/1.1\r\n\r\n", 400},
		"no port":         {"CONNECT example.org HTTP/1.1\r\n\r\n", 400},
		"huge port":       {"CONNECT example.org:70000 HTTP/1.1\r\n\r\n", 400},
		"empty host":      {"CONNECT :443 HTTP/1.1\r\n\r\n", 400},
		"bad name":        {"CONNECT a_b/c:443 HTTP/1.1\r\n\r\n", 400},
		"newline in host": {"CONNECT a.example%0d%0a:443 HTTP/1.1\r\n\r\n", 400},
		"garbage":         {"\x16\x03\x01\x02\x00\x01\x00\x01\xfc\x03\x03\r\n\r\n", 400},
		"unicode name":    {"CONNECT Bücher.example:443 HTTP/1.1\r\n\r\n", 400},
		"long header":     {"GET http://example.org/ HTTP/1.1\r\nX: " + strings.Repeat("a", 20000) + "\r\n\r\n", 400},
	} {
		resp, body := r.raw(tc.req)
		if resp.StatusCode != tc.status || resp.Header.Get("X-Wei-Egress") != "bad" || !strings.HasPrefix(body, "wei egress: ") {
			t.Errorf("%s: %d %v %q", name, resp.StatusCode, resp.Header, body)
		}
	}
	r.mu.Lock()
	n := len(r.opens)
	r.mu.Unlock()
	if n != 0 {
		t.Errorf("the host was asked %d times for requests that are not valid", n)
	}
}

func TestProxyShapesTheHostsRefusals(t *testing.T) {
	r := newProxyRig(t)
	// Nobody is attached: 503.
	resp, body := r.raw("CONNECT example.org:443 HTTP/1.1\r\n\r\n")
	if resp.StatusCode != 503 || resp.Header.Get("X-Wei-Egress") != "away" || !strings.Contains(body, "try again") {
		t.Errorf("not attached: %d %v %q", resp.StatusCode, resp.Header, body)
	}
	r.attach()
	for code, status := range map[string]int{"denied": 403, "refused": 403, "limit": 429, "unreachable": 502, "away": 503, "timeout": 504, "bad": 400} {
		r.answer = func(api.EgressOpen) (api.EgressOpened, func(*mux.Stream, *bufio.Reader)) {
			return api.EgressOpened{Code: code, Reason: "because\r\nof " + code}, nil
		}
		resp, body := r.raw("CONNECT example.org:443 HTTP/1.1\r\n\r\n")
		if resp.StatusCode != status || resp.Header.Get("X-Wei-Egress") != code || body != "wei egress: because  of "+code+"\n" {
			t.Errorf("%s: %d %v %q", code, resp.StatusCode, resp.Header, body)
		}
	}
	// A host that never answers: the agent does not wait for ever.
	r.answer = func(api.EgressOpen) (api.EgressOpened, func(*mux.Stream, *bufio.Reader)) {
		time.Sleep(6 * time.Second)
		return api.EgressOpened{OK: false, Code: "denied"}, nil
	}
	r.m.openTimeout = 300 * time.Millisecond
	resp, _ = r.raw("CONNECT example.org:443 HTTP/1.1\r\n\r\n")
	if resp.StatusCode != 504 || resp.Header.Get("X-Wei-Egress") != "timeout" {
		t.Errorf("no answer: %d %v", resp.StatusCode, resp.Header)
	}
}

func TestProxyCarriesBigBodiesBothWays(t *testing.T) {
	r := newProxyRig(t)
	r.attach()
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1<<19) // 8 MiB
	hostDone := make(chan struct{})
	r.answer = func(api.EgressOpen) (api.EgressOpened, func(*mux.Stream, *bufio.Reader)) {
		return api.EgressOpened{OK: true}, func(st *mux.Stream, br *bufio.Reader) {
			defer close(hostDone)
			done := make(chan struct{})
			go func() { _, _ = st.Write(payload); _ = st.CloseWrite(); close(done) }()
			got, _ := io.ReadAll(br)
			<-done
			if !bytes.Equal(got, payload) {
				t.Errorf("the host received %d bytes of %d", len(got), len(payload))
			}
		}
	}
	c, err := net.Dial("tcp", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	io.WriteString(c, "CONNECT example.org:443 HTTP/1.1\r\n\r\n")
	br := bufio.NewReader(c)
	if resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"}); err != nil || resp.StatusCode != 200 {
		t.Fatal(resp, err)
	}
	go func() { _, _ = c.Write(payload); c.(*net.TCPConn).CloseWrite() }()
	got, err := io.ReadAll(br)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("the program received %d bytes of %d (%v)", len(got), len(payload), err)
	}
	select {
	case <-hostDone:
	case <-time.After(20 * time.Second):
		t.Fatal("the host did not get the upload")
	}
}

func TestProxyStopsWhenTheHostLeavesAndComesBack(t *testing.T) {
	r := newProxyRig(t)
	r.attach()
	if st := r.m.status(); st.State != api.EgressStateOK || !st.Attached {
		t.Fatalf("%+v", st)
	}
	_ = r.host.Close()
	for i := 0; i < 200 && r.m.session() != nil; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if st := r.m.status(); st.State != api.EgressStateAway {
		t.Fatalf("%+v", st)
	}
	resp, _ := r.raw("CONNECT example.org:443 HTTP/1.1\r\n\r\n")
	if resp.StatusCode != 503 {
		t.Errorf("%d", resp.StatusCode)
	}
	r.attach()
	if st := r.m.status(); st.State != api.EgressStateOK {
		t.Fatalf("%+v", st)
	}
}

func TestProxyPortInUseIsSaid(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	m := newEgressManager(t.TempDir(), nil)
	m.settings = newRootedEgressSettings(t.TempDir())
	m.listenAddrs = func(int) []string { return []string{ln.Addr().String()} }
	st, err := m.set(api.EgressConfig{Proxy: &api.EgressProxy{Port: 3128}})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != api.EgressStateDown || !strings.Contains(st.Problem, "already in use") {
		t.Errorf("%+v", st)
	}
	// Programs are not pointed at a port that is not ours.
	if _, err := os.Stat(filepath.Join(m.settings.(*unixEgressSettings).root, "etc/profile.d/wei-egress.sh")); err == nil {
		t.Error("the settings were written for a proxy that is not listening")
	}
}

func TestProxyRestoresAfterARestart(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	mk := func() *egressManager {
		m := newEgressManager(dir, nil)
		m.settings = newRootedEgressSettings(root)
		m.listenAddrs = func(int) []string { return []string{"127.0.0.1:0"} }
		return m
	}
	m := mk()
	if _, err := m.set(api.EgressConfig{Proxy: &api.EgressProxy{Port: 3129}}); err != nil {
		t.Fatal(err)
	}
	m.close()
	m2 := mk()
	m2.restore()
	defer m2.close()
	if st := m2.status(); !st.Enabled || st.Port != 3129 || len(st.Listening) == 0 {
		t.Fatalf("%+v", st)
	}
	if _, err := m2.remove(); err != nil {
		t.Fatal(err)
	}
	m3 := mk()
	m3.restore()
	if m3.enabled() {
		t.Error("a removed proxy came back")
	}
}

func TestEgressHTTPRoutes(t *testing.T) {
	root := t.TempDir()
	s, err := NewServer(Options{StateDir: t.TempDir(), EgressRoot: root, EgressListen: func(int) []string { return []string{"127.0.0.1:0"} }})
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(root, "etc"), 0o755)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	do := func(method, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+api.PathEgress, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for name, body := range map[string]string{
		"port too low":  `{"proxy":{"port":80}}`,
		"port too high": `{"proxy":{"port":70000}}`,
		"unknown field": `{"proxy":{"port":3128,"admin":true}}`,
		"bad no_proxy":  `{"proxy":{"port":3128,"no_proxy":["a b"]}}`,
		"not json":      `{`,
	} {
		if st, b := do("PUT", body); st != 400 {
			t.Errorf("%s: %d %s", name, st, b)
		}
	}
	if st, b := do("PUT", `{"proxy":{"port":3128,"no_proxy":["10.0.0.0/8","corp.example"]}}`); st != 200 || !strings.Contains(b, `"enabled":true`) {
		t.Fatalf("%d %s", st, b)
	}
	if st, b := do("GET", ""); st != 200 || !strings.Contains(b, `"state":"away"`) {
		t.Errorf("%d %s", st, b)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/environment")); err != nil {
		t.Errorf("no environment file: %v", err)
	}
	if st, _ := do("DELETE", ""); st != 200 {
		t.Errorf("delete %d", st)
	}
	if st, b := do("GET", ""); st != 200 || !strings.Contains(b, `"state":"off"`) {
		t.Errorf("%d %s", st, b)
	}
	// The control stream needs the proxy and the upgrade header.
	resp, err := http.Get(srv.URL + api.PathEgressControl)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("control without upgrade: %d", resp.StatusCode)
	}
}

// ---- the settings files ----

func readFile(t *testing.T, root, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, p))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func TestSettingsAreWrittenAndPutBack(t *testing.T) {
	root := t.TempDir()
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("etc/environment", "PATH=\"/usr/bin\"\nLANG=C\n")
	write("etc/profile.d/keep", "x")
	write("etc/apt/apt.conf.d/keep", "x")
	write("etc/dnf/dnf.conf", "[main]\ngpgcheck=1\n\n[updates]\nenabled=1\n")
	write("etc/systemd/keep", "x")
	s := newRootedEgressSettings(root)
	p := api.EgressProxy{Port: 3128, NoProxy: []string{"corp.example", "localhost"}}
	what, warn, err := s.Apply(p)
	if err != nil || len(warn) != 0 {
		t.Fatalf("%v %v %v", what, warn, err)
	}
	for _, want := range []string{"/etc/environment", "/etc/profile.d", "apt", "dnf", "systemd services"} {
		found := false
		for _, w := range what {
			found = found || w == want
		}
		if !found {
			t.Errorf("%q is missing from %v", want, what)
		}
	}
	env := readFile(t, root, "etc/environment")
	if !strings.HasPrefix(env, "PATH=\"/usr/bin\"\nLANG=C\n") || !strings.Contains(env, "https_proxy=http://127.0.0.1:3128 # wei-egress") ||
		!strings.Contains(env, "no_proxy=localhost,127.0.0.0/8,::1,corp.example # wei-egress") {
		t.Errorf("environment:\n%s", env)
	}
	if got := readFile(t, root, "etc/apt/apt.conf.d/99wei-egress"); !strings.Contains(got, `Acquire::https::Proxy "http://127.0.0.1:3128";`) {
		t.Errorf("apt:\n%s", got)
	}
	if got := readFile(t, root, "etc/dnf/dnf.conf"); !strings.Contains(got, "[main]\n# wei-egress") || !strings.Contains(got, "proxy=http://127.0.0.1:3128\ngpgcheck=1") {
		t.Errorf("dnf:\n%s", got)
	}
	if got := readFile(t, root, "etc/systemd/system.conf.d/wei-egress.conf"); !strings.Contains(got, "DefaultEnvironment=") {
		t.Errorf("systemd:\n%s", got)
	}
	// Again, and with another port: no growth.
	if _, _, err := s.Apply(p); err != nil {
		t.Fatal(err)
	}
	p.Port = 3130
	if _, _, err := s.Apply(p); err != nil {
		t.Fatal(err)
	}
	env = readFile(t, root, "etc/environment")
	if strings.Count(env, "https_proxy=") != 1 || strings.Count(env, "3130") != 4 || strings.Contains(env, "3128") {
		t.Errorf("environment after a change:\n%s", env)
	}
	if got := readFile(t, root, "etc/dnf/dnf.conf"); strings.Count(got, "proxy=") != 1 || !strings.Contains(got, "3130") {
		t.Errorf("dnf after a change:\n%s", got)
	}
	if err := s.Remove(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, "etc/environment"); got != "PATH=\"/usr/bin\"\nLANG=C\n" {
		t.Errorf("environment after the removal:\n%q", got)
	}
	if got := readFile(t, root, "etc/dnf/dnf.conf"); got != "[main]\ngpgcheck=1\n\n[updates]\nenabled=1\n" {
		t.Errorf("dnf after the removal:\n%q", got)
	}
	for _, f := range []string{"etc/profile.d/wei-egress.sh", "etc/apt/apt.conf.d/99wei-egress", "etc/systemd/system.conf.d/wei-egress.conf", "etc/systemd/user.conf.d/wei-egress.conf"} {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
	for _, f := range []string{"etc/profile.d/keep", "etc/apt/apt.conf.d/keep", "etc/systemd/keep"} {
		if readFile(t, root, f) != "x" {
			t.Errorf("%s was touched", f)
		}
	}
	// And again: nothing to remove is no error.
	if err := s.Remove(); err != nil {
		t.Error(err)
	}
}

func TestSettingsLeaveForeignFilesAlone(t *testing.T) {
	root := t.TempDir()
	for p, s := range map[string]string{
		"etc/apt/apt.conf.d/99wei-egress": "// somebody else's\nAcquire::http::Proxy \"http://corp:3128\";\n",
		"etc/dnf/dnf.conf":                "[main]\nproxy=http://corp:3128\n",
		"etc/profile.d/wei-egress.sh":     "# mine\n",
	} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		_ = os.WriteFile(filepath.Join(root, p), []byte(s), 0o644)
	}
	s := newRootedEgressSettings(root)
	_, warn, err := s.Apply(api.EgressProxy{Port: 3128})
	if err == nil || !strings.Contains(err.Error(), "not the agent's") {
		t.Errorf("the foreign files were not noticed: %v", err)
	}
	if len(warn) == 0 || !strings.Contains(strings.Join(warn, " "), "dnf") {
		t.Errorf("no warning for the dnf proxy of the machine: %v", warn)
	}
	if err := s.Remove(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, "etc/apt/apt.conf.d/99wei-egress"); !strings.HasPrefix(got, "// somebody else's") {
		t.Errorf("apt: %q", got)
	}
	if got := readFile(t, root, "etc/dnf/dnf.conf"); got != "[main]\nproxy=http://corp:3128\n" {
		t.Errorf("dnf: %q", got)
	}
	if got := readFile(t, root, "etc/profile.d/wei-egress.sh"); got != "# mine\n" {
		t.Errorf("profile: %q", got)
	}
}

func FuzzEgressOpenCheck(f *testing.F) {
	f.Add(`{"kind":"connect","host":"example.org","port":443}`)
	f.Add(`{"kind":"http","host":"[::1]","port":80}`)
	f.Fuzz(func(t *testing.T, in string) {
		var o api.EgressOpen
		if json.Unmarshal([]byte(in), &o) != nil {
			return
		}
		if tg, err := o.Check(); err == nil {
			if tg.Port < 1 || tg.Port > 65535 || tg.Host() == "" || strings.ContainsAny(tg.Host(), " \r\n\x00/\\@") {
				t.Fatalf("%+v became %+v", o, tg)
			}
		}
	})
}

func TestListenOnlyWritesNoSettings(t *testing.T) {
	root := t.TempDir()
	m := newEgressManager(t.TempDir(), nil)
	m.settings = newRootedEgressSettings(root)
	m.listenAddrs = func(int) []string { return []string{"127.0.0.1:0"} }
	defer m.close()
	st, err := m.set(api.EgressConfig{Proxy: &api.EgressProxy{Port: 3130, ListenOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	if st.State == api.EgressStateDown || len(st.Listening) == 0 {
		t.Fatalf("a listen-only proxy does not listen: %+v", st)
	}
	var files []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if len(files) != 0 {
		t.Errorf("a listen-only proxy wrote settings: %v", files)
	}
	// The mode survives a restart of the agent.
	m.close()
	m2 := newEgressManager(m.path[:len(m.path)-len("egress.json")], nil)
	m2.settings = newRootedEgressSettings(root)
	m2.listenAddrs = m.listenAddrs
	m2.restore()
	defer m2.close()
	if !m2.cfg.ListenOnly {
		t.Error("listen_only was not kept")
	}
}
