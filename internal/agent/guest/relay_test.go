//go:build !windows

package guest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

type relayRig struct {
	t    *testing.T
	s    *Server
	srv  *httptest.Server
	root string
	user string
}

func newRelayRig(t *testing.T) *relayRig {
	t.Helper()
	root, err := os.MkdirTemp("", "relay")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	s, err := NewServer(Options{StateDir: t.TempDir(), RelayRoot: root, HostsFile: filepath.Join(root, "hosts")})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { s.CloseRelays(); srv.Close() })
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return &relayRig{t: t, s: s, srv: srv, root: root, user: u.Username}
}

func (r *relayRig) call(method, name string, body any) (int, []byte) {
	r.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, r.srv.URL+api.PathRelays+"/"+name, rd)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.Bytes()
}

func (r *relayRig) put(name string) api.RelayStatus {
	r.t.Helper()
	code, b := r.call("PUT", name, api.RelayConfig{User: r.user, Protocol: "test"})
	if code != 200 {
		r.t.Fatalf("PUT %s: %d %s", name, code, b)
	}
	var st api.RelayStatus
	_ = json.Unmarshal(b, &st)
	return st
}

// control opens the host's end of the relay's control session, as the daemon does.
func (r *relayRig) control(name string) *mux.Session {
	r.t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(r.srv.URL, "http://"))
	if err != nil {
		r.t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", "http://agent"+api.PathRelays+"/"+name+"/control", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.RelayUpgrade)
	_ = req.Write(c)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, req)
	if err != nil || resp.StatusCode != 101 {
		r.t.Fatalf("control %s: %v %v", name, resp, err)
	}
	sess, err := mux.Server(br, c, c, mux.Config{Agent: "test-host"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { sess.Close() })
	// The agent writes the 101 before it takes the session as the relay's control, so a program's connection in between is closed
	// (nobody to ask). Wait until the status says connected, as the daemon's first opening would not be in that moment either.
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, b := r.call("GET", name, nil)
		var st api.RelayStatus
		if code == 200 && json.Unmarshal(b, &st) == nil && st.Connected {
			break
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("control %s: never connected (%d %s)", name, code, b)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return sess
}

// answerer plays the daemon: each stream of the session gets its opening read and answered, then echoes lines upper-cased with the
// relay's name in front, so a test sees which relay carried a line.
func answerer(t *testing.T, sess *mux.Session, opens chan<- api.RelayOpen) {
	go func() {
		for {
			st, target, err := sess.Accept(context.Background())
			if err != nil {
				return
			}
			go func() {
				defer st.Close()
				line, err := api.ReadRelayLine(st)
				if err != nil {
					return
				}
				var o api.RelayOpen
				if json.Unmarshal(line, &o) != nil || o.Check(target) != nil {
					_, _ = st.Write([]byte(`{"ok":false,"reason":"bad opening"}` + "\n"))
					return
				}
				if opens != nil {
					opens <- o
				}
				_, _ = st.Write([]byte(`{"ok":true}` + "\n"))
				br := bufio.NewReader(st)
				for {
					l, err := br.ReadString('\n')
					if err != nil {
						_ = st.CloseWrite()
						return
					}
					_, _ = st.Write([]byte(target + ":" + strings.ToUpper(l)))
				}
			}()
		}
	}()
}

func relayRoundTrip(t *testing.T, sock, line string) string {
	t.Helper()
	c, err := net.DialTimeout("unix", sock, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte(line + "\n"))
	got, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("%s: %v", sock, err)
	}
	return strings.TrimSpace(got)
}

func TestTwoRelaysCarryTheirOwnConnectionsOverTheirOwnSessions(t *testing.T) {
	r := newRelayRig(t)
	a, b := r.put("mcp"), r.put("certs")
	if a.Socket == b.Socket || a.Name != "mcp" || b.Name != "certs" {
		t.Fatalf("%+v %+v", a, b)
	}
	for _, st := range []api.RelayStatus{a, b} {
		fi, err := os.Stat(st.Socket)
		if err != nil || fi.Mode().Perm() != 0o600 || fi.Mode()&os.ModeSocket == 0 {
			t.Errorf("%s: %v %v", st.Socket, fi, err)
		}
		if filepath.Base(filepath.Dir(st.Socket)) != st.Name {
			t.Errorf("%s is not in a folder of its own", st.Socket)
		}
	}
	opens := make(chan api.RelayOpen, 4)
	answerer(t, r.control("mcp"), opens)
	answerer(t, r.control("certs"), nil)
	if got := relayRoundTrip(t, a.Socket, "hello"); got != "mcp:HELLO" {
		t.Errorf("mcp relay: %q", got)
	}
	if got := relayRoundTrip(t, b.Socket, "hi"); got != "certs:HI" {
		t.Errorf("certs relay: %q", got)
	}
	select {
	case o := <-opens:
		// The opening names the relay and carries the host's label; nothing the program said.
		if o.Relay != "mcp" || o.Protocol != "test" {
			t.Errorf("%+v", o)
		}
	case <-time.After(3 * time.Second):
		t.Error("no opening")
	}
}

func TestRelayRefusesWhatItShouldNot(t *testing.T) {
	r := newRelayRig(t)
	for _, name := range []string{"ssh", "volumes", "Mcp", "a--b", "-x", strings.Repeat("a", 40), "a.b"} {
		if code, b := r.call("PUT", name, api.RelayConfig{User: r.user}); code != 400 || !strings.Contains(string(b), "name") {
			t.Errorf("%q: %d %s", name, code, b)
		}
		if code, _ := r.call("DELETE", name, nil); code != 400 {
			t.Errorf("DELETE %q: %d", name, code)
		}
	}
	for _, c := range []api.RelayConfig{{}, {User: "no-such-user-xyz"}, {User: r.user, MaxConns: 1000}, {User: r.user, Protocol: "a b"}} {
		if code, b := r.call("PUT", "mcp", c); code != 400 {
			t.Errorf("%+v: %d %s", c, code, b)
		}
	}
	// A body with a field the agent does not know is refused, not ignored.
	req, _ := http.NewRequest("PUT", r.srv.URL+api.PathRelays+"/mcp", strings.NewReader(`{"user":"`+r.user+`","dir":"/etc"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("an unknown field: %d", resp.StatusCode)
	}
	if code, _ := r.call("GET", "mcp", nil); code != 404 {
		t.Errorf("a relay that was refused exists: %d", code)
	}
	// The upgrade is needed for the control route.
	if code, _ := r.call("GET", "mcp/control", nil); code != 400 {
		t.Errorf("control without Upgrade: %d", code)
	}
}

func TestAMachineHasAtMostMaxRelaysAndAnOldOneCanBeReplaced(t *testing.T) {
	r := newRelayRig(t)
	for i := 0; i < api.MaxRelays; i++ {
		r.put(fmt.Sprintf("r%d", i))
	}
	if code, b := r.call("PUT", "one-more", api.RelayConfig{User: r.user}); code != 409 {
		t.Fatalf("%d %s", code, b)
	}
	if code, _ := r.call("DELETE", "r0", nil); code != 204 {
		t.Fatalf("DELETE: %d", code)
	}
	r.put("one-more")
}

func TestRelayIsIdempotentAndRemakesTheSocketWhenTheWishChanges(t *testing.T) {
	r := newRelayRig(t)
	a := r.put("mcp")
	if b := r.put("mcp"); b.Socket != a.Socket {
		t.Errorf("%+v %+v", a, b)
	}
	if code, b := r.call("PUT", "mcp", api.RelayConfig{User: r.user, MaxConns: 2}); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	if _, err := os.Stat(a.Socket); err != nil {
		t.Errorf("the socket was lost with the new wish: %v", err)
	}
	if code, _ := r.call("DELETE", "mcp", nil); code != 204 {
		t.Fatal(code)
	}
	if _, err := os.Stat(a.Socket); !os.IsNotExist(err) {
		t.Errorf("the socket stayed: %v", err)
	}
	if code, _ := r.call("DELETE", "mcp", nil); code != 204 {
		t.Errorf("a second DELETE: %d", code)
	}
}

func TestTheSocketGoesWhenTheControlSessionEnds(t *testing.T) {
	r := newRelayRig(t)
	st := r.put("mcp")
	sess := r.control("mcp")
	answerer(t, sess, nil)
	if got := relayRoundTrip(t, st.Socket, "x"); got != "mcp:X" {
		t.Fatal(got)
	}
	_ = sess.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(st.Socket); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the socket outlived its session")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOnlyMaxConnsConnectionsAreCarriedAtOnce(t *testing.T) {
	r := newRelayRig(t)
	if code, b := r.call("PUT", "mcp", api.RelayConfig{User: r.user, MaxConns: 2}); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	var st api.RelayStatus
	_, b := r.call("GET", "mcp", nil)
	_ = json.Unmarshal(b, &st)
	answerer(t, r.control("mcp"), nil)
	var held []net.Conn
	for i := 0; i < 2; i++ {
		c, err := net.Dial("unix", st.Socket)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		held = append(held, c)
	}
	time.Sleep(100 * time.Millisecond)
	c, err := net.Dial("unix", st.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Error("a third connection was carried")
	}
	_ = held
}

// A relay with a port listens on the machine's loopback and carries its connections as a socket's; a port that is taken or not allowed is
// refused, and a change of the port makes the listener again.
func TestARelayCanListenOnALoopbackPort(t *testing.T) {
	r := newRelayRig(t)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	code, b := r.call("PUT", "lo", api.RelayConfig{User: r.user, Protocol: "test", Port: port})
	if code != 200 {
		t.Fatalf("PUT: %d %s", code, b)
	}
	var st api.RelayStatus
	_ = json.Unmarshal(b, &st)
	if want := fmt.Sprintf("127.0.0.1:%d", port); st.Socket != want {
		t.Fatalf("socket %q, want %q", st.Socket, want)
	}
	answerer(t, r.control("lo"), nil)
	c, err := net.DialTimeout("tcp", st.Socket, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte("hi\n"))
	if got, _ := bufio.NewReader(c).ReadString('\n'); strings.TrimSpace(got) != "lo:HI" {
		t.Errorf("answer %q", got)
	}
	c.Close()
	// The same wish again is the same listener; a port that somebody holds is refused, naming it.
	if code, _ := r.call("PUT", "lo", api.RelayConfig{User: r.user, Protocol: "test", Port: port}); code != 200 {
		t.Errorf("again: %d", code)
	}
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	if code, b := r.call("PUT", "lo2", api.RelayConfig{User: r.user, Port: busy.Addr().(*net.TCPAddr).Port}); code != 409 || !strings.Contains(string(b), "not free") {
		t.Errorf("a port that is taken: %d %s", code, b)
	}
	if code, b := r.call("PUT", "lo3", api.RelayConfig{User: r.user, Port: 80}); code != 400 || !strings.Contains(string(b), "port") {
		t.Errorf("a port of the system's: %d %s", code, b)
	}
}

// A daemon that ends its side of a stream (a plugin that turned the connection away) is seen by the program as an end of file, with the program's
// own side still open: it must not be left waiting for an answer that will not come (found by gossip_hostile: a hundred Git clients at once, and
// the ones turned away by the endpoint's limit hung until their own timeout).
func TestAProgramSeesTheEndOfAStreamTheDaemonEnded(t *testing.T) {
	r := newRelayRig(t)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	if code, b := r.call("PUT", "end", api.RelayConfig{User: r.user, Protocol: "test", Port: port}); code != 200 {
		t.Fatalf("PUT: %d %s", code, b)
	}
	sess := r.control("end")
	go func() {
		for {
			st, _, err := sess.Accept(context.Background())
			if err != nil {
				return
			}
			go func() {
				defer st.Close()
				if _, err := api.ReadRelayLine(st); err != nil {
					return
				}
				_, _ = st.Write([]byte(`{"ok":true}` + "\n"))
				finishStream(st) // the daemon's refusal after the opening: it says nothing and ends its side
			}()
		}
	}()
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	// The program never closes its own side: only the daemon's end can end this read.
	if n, err := c.Read(make([]byte, 16)); n != 0 || err != io.EOF {
		t.Fatalf("read %d bytes, %v: want the end of file", n, err)
	}
}

// A relay with a Host has a line in the hosts file and an info file for as long as it lives, and no other line of the file is touched.
func TestARelayWithAHostHasALineInTheHostsFile(t *testing.T) {
	r := newRelayRig(t)
	hosts := filepath.Join(r.root, "hosts")
	orig := "127.0.0.1 localhost\n10.0.0.5 other # not ours\n"
	if err := os.WriteFile(hosts, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	free, _ := net.Listen("tcp", "127.0.0.1:0")
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	cfg := api.RelayConfig{User: r.user, Protocol: "test", Port: port, Host: "gossip.e.wei.internal"}
	if code, b := r.call("PUT", "gossip-git", cfg); code != 200 {
		t.Fatalf("PUT: %d %s", code, b)
	}
	b, _ := os.ReadFile(hosts)
	if want := orig + "127.0.0.1 gossip.e.wei.internal # wei-relay-gossip-git\n"; string(b) != want {
		t.Fatalf("hosts:\n%s", b)
	}
	info, err := os.ReadFile(filepath.Join(r.root, "gossip-git", api.RelayInfoFile))
	if err != nil {
		// The folder is the relay's own under the root; the name may be wei-agent-prefixed.
		info, err = os.ReadFile(filepath.Join(r.s.relays.dir("gossip-git"), api.RelayInfoFile))
	}
	if err != nil {
		t.Fatal(err)
	}
	var ri api.RelayInfo
	if err := json.Unmarshal(info, &ri); err != nil || ri.Host != "gossip.e.wei.internal" || ri.Port != port {
		t.Fatalf("%s %v", info, err)
	}
	// The same wish again changes nothing; another host replaces the line.
	if code, _ := r.call("PUT", "gossip-git", cfg); code != 200 {
		t.Fatal("again")
	}
	cfg.Host = "gossip.f.wei.internal"
	if code, b := r.call("PUT", "gossip-git", cfg); code != 200 {
		t.Fatalf("PUT: %d %s", code, b)
	}
	b, _ = os.ReadFile(hosts)
	if want := orig + "127.0.0.1 gossip.f.wei.internal # wei-relay-gossip-git\n"; string(b) != want {
		t.Fatalf("hosts after a change:\n%s", b)
	}
	// The relay goes: the line goes with it.
	if code, b := r.call("DELETE", "gossip-git", nil); code != 200 && code != 204 {
		t.Fatalf("DELETE: %d %s", code, b)
	}
	b, _ = os.ReadFile(hosts)
	if string(b) != orig {
		t.Fatalf("hosts after the relay went:\n%s", b)
	}
	// A Host without a port, or a bad name, is refused.
	if code, b := r.call("PUT", "x1", api.RelayConfig{User: r.user, Host: "a.example"}); code != 400 || !strings.Contains(string(b), "host") {
		t.Errorf("a host without a port: %d %s", code, b)
	}
	for _, bad := range []string{"a b", "a\nb", "-a.x", "a..b", "a_b.c", strings.Repeat("a", 64) + ".x", strings.Repeat("a.", 130)} {
		if code, _ := r.call("PUT", "x2", api.RelayConfig{User: r.user, Port: port, Host: bad}); code != 400 {
			t.Errorf("host %q: %d", bad, code)
		}
	}
}

// A line a former agent left is taken away when the agent starts, and only a line of its own kind.
func TestTheAgentSweepsTheRelayLinesOfAFormerAgent(t *testing.T) {
	root := t.TempDir()
	hosts := filepath.Join(root, "hosts")
	keep := "127.0.0.1 localhost\n127.0.0.1 mine.example # wei-relay stays: not a relay line\n127.0.0.1 a b # wei-relay-x\n"
	if err := os.WriteFile(hosts, []byte(keep+"127.0.0.1 gossip.e.wei.internal # wei-relay-gossip-git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(Options{StateDir: t.TempDir(), RelayRoot: root, HostsFile: hosts})
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseRelays()
	b, _ := os.ReadFile(hosts)
	if string(b) != keep {
		t.Fatalf("hosts:\n%s", b)
	}
}

func TestUpdateRelayHosts(t *testing.T) {
	for _, c := range []struct{ in, name, host, want string }{
		{"", "r", "h.x", "127.0.0.1 h.x # wei-relay-r\n"},
		{"127.0.0.1 localhost\n", "r", "h.x", "127.0.0.1 localhost\n127.0.0.1 h.x # wei-relay-r\n"},
		{"127.0.0.1 localhost", "r", "h.x", "127.0.0.1 localhost\n127.0.0.1 h.x # wei-relay-r\n"},
		{"127.0.0.1 h.x # wei-relay-r\n", "r", "g.x", "127.0.0.1 g.x # wei-relay-r\n"},
		{"127.0.0.1 h.x # wei-relay-r\n127.0.0.1 l\n", "r", "", "127.0.0.1 l\n"},
		{"127.0.0.1 h.x # wei-relay-r\n", "r", "", ""},
		{"127.0.0.1 h.x # wei-relay-r\n127.0.0.1 i.x # wei-relay-s\n", "r", "", "127.0.0.1 i.x # wei-relay-s\n"},
		{"127.0.0.1 h.x # wei-relay-r\n127.0.0.1 i.x # wei-relay-s\n", "", "", ""},
		{"::1 h.x # wei-relay-r\n", "r", "", "::1 h.x # wei-relay-r\n"},
	} {
		if got := UpdateRelayHosts(c.in, c.name, c.host); got != c.want {
			t.Errorf("%q %s %s: %q, want %q", c.in, c.name, c.host, got, c.want)
		}
	}
}

// Whatever the file holds, a line that does not end in a relay's marker is never lost, and the result has at most one line for the relay.
func FuzzUpdateRelayHosts(f *testing.F) {
	f.Add("127.0.0.1 localhost\n127.0.0.1 h.x # wei-relay-r\n", "r", "g.x")
	f.Add("", "r", "")
	f.Add("a\r\nb # wei-relay-r", "r", "h")
	f.Fuzz(func(t *testing.T, in, name, host string) {
		if name == "" || strings.IndexFunc(name+host, unicode.IsSpace) >= 0 || strings.Contains(name+host, "#") || strings.ContainsRune(name+host, 0x85) {
			return
		}
		out := UpdateRelayHosts(in, name, host)
		own := 0
		for _, l := range strings.Split(out, "\n") {
			if relayLine(strings.TrimSpace(l)) && strings.HasSuffix(strings.TrimSpace(l), " "+relayMarker(name)) {
				own++
			}
		}
		if host != "" && own != 1 || host == "" && own != 0 {
			t.Fatalf("%d lines of the relay in %q", own, out)
		}
		for _, l := range strings.Split(strings.TrimRight(in, "\n"), "\n") {
			if l != "" && !(relayLine(strings.TrimSpace(l)) && strings.HasSuffix(strings.TrimSpace(l), " "+relayMarker(name))) && !strings.Contains(out, l) {
				t.Fatalf("the line %q was lost: %q", l, out)
			}
		}
	})
}

// finishStream ends a stream's own side and waits a moment for the peer's, as the host does.
func finishStream(st *mux.Stream) {
	_ = st.CloseWrite()
	_ = st.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = io.Copy(io.Discard, io.LimitReader(st, 64<<10))
}
