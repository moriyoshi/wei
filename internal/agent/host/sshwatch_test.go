package host

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func TestValidSSHStateChecksWhatTheGuestSays(t *testing.T) {
	good := api.SSHState{Available: true, Running: true, Enabled: true, Port: 2222, Detail: "fine\nreally",
		HostKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGKEY+/=", "sk-ssh-ed25519@openssh.com AAAA", "ecdsa-sha2-nistp256 AAAA"}}
	out, err := ValidSSHState(good)
	if err != nil {
		t.Fatal(err)
	}
	if out.Port != 2222 || len(out.HostKeys) != 3 || out.Detail != "fine really" {
		t.Errorf("%+v", out)
	}
	if _, err := ValidSSHState(api.SSHState{}); err != nil {
		t.Errorf("no server at all: %v", err)
	}
	if out, err := ValidSSHState(api.SSHState{Available: true, Port: 0}); err != nil || out.Port != 0 {
		t.Errorf("a port that is not said stays 0: %+v %v", out, err)
	}
	if out, _ := ValidSSHState(api.SSHState{Detail: "x\x1b[31m red"}); strings.ContainsRune(out.Detail, 0x1b) {
		t.Errorf("a control character got through: %q", out.Detail)
	}
	bad := map[string]api.SSHState{
		"port 65536":            {Available: true, Port: 65536},
		"port -1":               {Available: true, Port: -1},
		"running but absent":    {Running: true},
		"17 keys":               {Available: true, HostKeys: strings.Fields(strings.Repeat("ssh-ed25519,AAAA ", 17))},
		"a key with one field":  {Available: true, HostKeys: []string{"ssh-ed25519"}},
		"a key with a comment":  {Available: true, HostKeys: []string{"ssh-ed25519 AAAA me@host"}},
		"a key of a bad type":   {Available: true, HostKeys: []string{"ssh ed25519 AAAA"}},
		"an upper case type":    {Available: true, HostKeys: []string{"SSH-ED25519 AAAA"}},
		"a path as the type":    {Available: true, HostKeys: []string{"/etc/passwd AAAA"}},
		"a key that is not b64": {Available: true, HostKeys: []string{"ssh-ed25519 AA$AA"}},
		"a key with a tab":      {Available: true, HostKeys: []string{"ssh-ed25519\tAAAA\x00"}},
		"a key over 2048 bytes": {Available: true, HostKeys: []string{"ssh-ed25519 " + strings.Repeat("A", 2100)}},
		"a key with non ASCII":  {Available: true, HostKeys: []string{"ssh-ed25519 AAAAé"}},
	}
	for what, st := range bad {
		if _, err := ValidSSHState(st); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func lineConn(t *testing.T, lines ...string) *SSHWatchConn {
	t.Helper()
	a, b := net.Pipe()
	go func() {
		for _, l := range lines {
			if _, err := b.Write([]byte(l)); err != nil {
				return
			}
		}
		b.Close()
	}()
	t.Cleanup(func() { a.Close(); b.Close() })
	return &SSHWatchConn{st: a, br: bufio.NewReader(a), c: &Client{}}
}

func TestSSHWatchNextRefusesWhatIsNotAValidLine(t *testing.T) {
	c := lineConn(t,
		`{"ssh":{"available":true,"running":true,"port":22,"host_keys":["ssh-ed25519 AAAA"]}}`+"\n",
		`not json`+"\n",
	)
	st, err := c.Next()
	if err != nil || !st.Running || st.Port != 22 || len(st.HostKeys) != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := c.Next(); err == nil || !strings.Contains(err.Error(), "not a state") {
		t.Errorf("%v", err)
	}
}

func TestSSHWatchNextRefusesAnInvalidStateAndAnUnsupportedAgentAndALongLine(t *testing.T) {
	if _, err := lineConn(t, `{"ssh":{"available":true,"running":true,"port":99999}}`+"\n").Next(); !errors.Is(err, ErrInvalidReply) {
		t.Errorf("a bad port: %v", err)
	}
	if _, err := lineConn(t, `{"unsupported":"a Windows machine has no SSH server of ours"}`+"\n").Next(); !errors.Is(err, ErrSSHWatchUnsupported) {
		t.Errorf("an unsupported agent: %v", err)
	}
	if _, err := lineConn(t, strings.Repeat("x", api.MaxSSHWatchLine+10)+"\n").Next(); err == nil || !strings.Contains(err.Error(), "over the limit") {
		t.Errorf("a long line: %v", err)
	}
	if _, err := lineConn(t, `{"ssh":{"available":tr`).Next(); err == nil {
		t.Error("a line cut short")
	}
}

func TestOpenSSHWatchOverTheSessionTellsTheStateAtOnce(t *testing.T) {
	g := newRealGuest(t)
	c := NewClient(g, "i", Options{Mux: MuxAuto, MuxLossDelay: 30 * time.Millisecond})
	t.Cleanup(c.Close)
	c.guestOS = func(context.Context) (api.GuestOS, error) { return api.OSLinux, nil }
	w, err := c.OpenSSHWatch(bg())
	if err != nil {
		t.Fatal(err)
	}
	// whatever this machine has (a server or none), the state arrives, checked
	done := make(chan error, 1)
	go func() { _, err := w.Next(); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the first state: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no state")
	}
	if err := w.Close(); err != nil {
		t.Log(err)
	}
	if n := len(c.sshw); n != 0 {
		t.Errorf("%d streams are still held by the client", n)
	}
}

func TestOpenSSHWatchWithTheSessionOffIsUnsupported(t *testing.T) {
	g := newRealGuest(t)
	c := NewClient(g, "i", Options{Mux: MuxOff})
	t.Cleanup(c.Close)
	if _, err := c.OpenSSHWatch(bg()); !errors.Is(err, ErrSSHWatchUnsupported) {
		t.Errorf("%v", err)
	}
}
