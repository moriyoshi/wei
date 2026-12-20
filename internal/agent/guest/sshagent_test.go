//go:build !windows

package guest

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

func sshMe(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return u.Username
}

// attachHost runs the host's end of the control session on the manager: every stream's first line is read into opens, answered with
// ok, and then echoed back upper-cased until the program closes.
func attachHost(t *testing.T, m *sshAgentManager, opens chan api.SSHAgentOpen, ok bool) *mux.Session {
	t.Helper()
	a, b := net.Pipe()
	go m.attach(a, bufio.NewReader(a))
	sess, err := mux.Server(bufio.NewReader(b), b, b, mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	go func() {
		for {
			st, target, err := sess.Accept(t.Context())
			if err != nil {
				return
			}
			if target != api.SSHAgentTarget {
				_ = st.Close()
				continue
			}
			go func() {
				defer st.Close()
				line, err := api.ReadSSHAgentLine(st)
				if err != nil {
					return
				}
				var o api.SSHAgentOpen
				if json.Unmarshal(line, &o) != nil {
					return
				}
				opens <- o
				ans, _ := json.Marshal(api.SSHAgentOpened{OK: ok})
				_, _ = st.Write(append(ans, '\n'))
				if !ok {
					return
				}
				buf := make([]byte, 64)
				for {
					n, err := st.Read(buf)
					if n > 0 {
						_, _ = st.Write([]byte(strings.ToUpper(string(buf[:n]))))
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return sess
}

func TestSSHAgentSocketIsPrivateAndGoesAway(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agents")
	m := newSSHAgentManager(dir, nil)
	s, err := m.put("s1", sshMe(t))
	if err != nil {
		t.Fatal(err)
	}
	if s.path != filepath.Join(dir, "s1", "agent.sock") {
		t.Fatalf("path %s", s.path)
	}
	st, err := os.Stat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 || st.Mode()&os.ModeSocket == 0 {
		t.Errorf("socket mode %v, want a socket with 0600", st.Mode())
	}
	if fi, _ := os.Stat(filepath.Join(dir, "s1")); fi.Mode().Perm() != 0o700 {
		t.Errorf("session folder mode %v, want 0700", fi.Mode().Perm())
	}
	// The same session and user again is the same socket; another user's is refused.
	if again, err := m.put("s1", sshMe(t)); err != nil || again != s {
		t.Errorf("put again = %v, %v", again, err)
	}
	other := "root"
	if sshMe(t) == "root" {
		other = "nobody"
	}
	if _, err := m.put("s1", other); err == nil {
		t.Errorf("a session of another user was shared")
	}
	m.remove("s1")
	if _, err := os.Stat(filepath.Join(dir, "s1")); !os.IsNotExist(err) {
		t.Errorf("the session's folder is still there: %v", err)
	}
	if _, err := m.put("../x", sshMe(t)); err == nil {
		t.Errorf("a session name with a slash was accepted")
	}
	if _, err := m.put("s2", "no-such-user-xyz"); err == nil {
		t.Errorf("an unknown user was accepted")
	}
}

func TestSSHAgentConnectionsGoThroughTheControlSession(t *testing.T) {
	m := newSSHAgentManager(filepath.Join(t.TempDir(), "a"), nil)
	opens := make(chan api.SSHAgentOpen, 4)
	attachHost(t, m, opens, true)
	time.Sleep(50 * time.Millisecond)
	s, err := m.put("s1", sshMe(t))
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("unix", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "HELLO" {
		t.Fatalf("got %q, %v", buf, err)
	}
	select {
	case o := <-opens:
		if o.Session != "s1" || o.Program == nil || o.Program.PID != os.Getpid() {
			t.Errorf("the open line is %+v (program %+v)", o, o.Program)
		}
	default:
		t.Error("the host was never told")
	}
}

func TestSSHAgentConnectionIsClosedWhenTheHostRefuses(t *testing.T) {
	m := newSSHAgentManager(filepath.Join(t.TempDir(), "a"), nil)
	opens := make(chan api.SSHAgentOpen, 4)
	attachHost(t, m, opens, false)
	time.Sleep(50 * time.Millisecond)
	s, _ := m.put("s1", sshMe(t))
	c, err := net.Dial("unix", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := c.Read(make([]byte, 1)); err == nil || n != 0 {
		t.Errorf("read %d, %v: the program should see the connection closed", n, err)
	}
}

func TestSSHAgentWithoutAControlSessionClosesConnections(t *testing.T) {
	m := newSSHAgentManager(filepath.Join(t.TempDir(), "a"), nil)
	s, _ := m.put("s1", sshMe(t))
	c, err := net.Dial("unix", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Errorf("a connection with nobody to ask stayed open")
	}
}

func TestSSHAgentSocketsEndWithTheControlSession(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a")
	m := newSSHAgentManager(dir, nil)
	sess := attachHost(t, m, make(chan api.SSHAgentOpen, 1), true)
	time.Sleep(50 * time.Millisecond)
	if _, err := m.put("s1", sshMe(t)); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close()
	deadline := time.Now().Add(5 * time.Second)
	for m.count() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if m.count() != 0 {
		t.Fatalf("%d sessions outlived the control session", m.count())
	}
	if _, err := os.Stat(filepath.Join(dir, "s1")); !os.IsNotExist(err) {
		t.Errorf("the folder is still there")
	}
}

func TestSSHAgentLimitsConnectionsPerSocket(t *testing.T) {
	m := newSSHAgentManager(filepath.Join(t.TempDir(), "a"), nil)
	attachHost(t, m, make(chan api.SSHAgentOpen, 64), true)
	time.Sleep(50 * time.Millisecond)
	s, _ := m.put("s1", sshMe(t))
	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i := 0; i < api.MaxSSHAgentConns; i++ {
		c, err := net.Dial("unix", s.path)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		if _, err := c.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
	}
	extra, err := net.Dial("unix", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer extra.Close()
	_ = extra.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _ = extra.Write([]byte("x"))
	if n, err := extra.Read(make([]byte, 1)); err == nil || n != 0 {
		t.Errorf("a connection over the limit was served (%d, %v)", n, err)
	}
}

func TestSSHAgentSweepsFoldersOfAnAgentThatDidNotEndWell(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a")
	if err := os.MkdirAll(filepath.Join(dir, "old1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old1", "agent.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	newSSHAgentManager(dir, nil)
	if _, err := os.Stat(filepath.Join(dir, "old1")); !os.IsNotExist(err) {
		t.Errorf("the stale folder was left: %v", err)
	}
}
