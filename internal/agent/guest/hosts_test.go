//go:build !windows

package guest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func TestUpdateHostsBlockReplacesItsOwnLinesOnly(t *testing.T) {
	in := "127.0.0.1 localhost\n127.0.1.1 web web # wei\n10.99.1.9 old # wei-peers\n10.0.0.1 db\n"
	out := UpdateHostsBlock(in, []api.HostEntry{{Address: "10.99.1.3", Names: []string{"db", "db.shop"}}, {Address: "10.99.1.2", Names: []string{"web"}}})
	want := "127.0.0.1 localhost\n127.0.1.1 web web # wei\n10.0.0.1 db\n10.99.1.2 web # wei-peers\n10.99.1.3 db db.shop # wei-peers\n"
	if out != want {
		t.Fatalf("got %q", out)
	}
	if UpdateHostsBlock(out, []api.HostEntry{{Address: "10.99.1.2", Names: []string{"web"}}, {Address: "10.99.1.3", Names: []string{"db", "db.shop"}}}) != out {
		t.Fatal("not idempotent, or depends on the order of the list")
	}
	if got := UpdateHostsBlock(out, nil); got != "127.0.0.1 localhost\n127.0.1.1 web web # wei\n10.0.0.1 db\n" {
		t.Fatalf("removed: %q", got)
	}
	if got := UpdateHostsBlock("", nil); got != "" {
		t.Fatalf("empty: %q", got)
	}
	// The hostname line of the agent and the peers' lines live together.
	if got := UpdateHosts(out, "web"); !strings.Contains(got, "# wei-peers") || strings.Count(got, "# wei\n") != 1 {
		t.Fatalf("UpdateHosts touched the block: %q", got)
	}
}

func TestValidateNetworkConfigChecksHosts(t *testing.T) {
	ok := api.NetworkConfig{Hosts: []api.HostEntry{{Address: "10.99.1.2", Names: []string{"web", "web.shop"}}}}
	if err := ValidateNetworkConfig(&ok); err != nil {
		t.Fatal(err)
	}
	for desc, h := range map[string]api.HostEntry{
		"not an address":       {Address: "web", Names: []string{"a"}},
		"loopback":             {Address: "127.0.0.1", Names: []string{"a"}},
		"link-local":           {Address: "169.254.1.1", Names: []string{"a"}},
		"no names":             {Address: "10.99.1.2"},
		"a name with a space":  {Address: "10.99.1.2", Names: []string{"a b"}},
		"a line break":         {Address: "10.99.1.2", Names: []string{"a\n127.0.0.1"}},
		"the marker as a name": {Address: "10.99.1.2", Names: []string{"#"}},
	} {
		cfg := api.NetworkConfig{Hosts: []api.HostEntry{h}}
		if err := ValidateNetworkConfig(&cfg); err == nil {
			t.Errorf("%s: accepted", desc)
		}
	}
	dup := api.NetworkConfig{Hosts: []api.HostEntry{{Address: "10.99.1.2", Names: []string{"a"}}, {Address: "10.99.1.2", Names: []string{"b"}}}}
	if err := ValidateNetworkConfig(&dup); err == nil {
		t.Error("an address listed twice")
	}
	many := api.NetworkConfig{}
	for i := 0; i <= maxHostEntries; i++ {
		many.Hosts = append(many.Hosts, api.HostEntry{Address: "10.99.1.2", Names: []string{"a"}})
	}
	if err := ValidateNetworkConfig(&many); err == nil {
		t.Error("too many entries")
	}
}

func TestTheAgentSaysItKeepsHosts(t *testing.T) {
	found := false
	for _, c := range Capabilities() {
		found = found || c == api.CapNetHosts
	}
	if !found {
		t.Fatal("net-hosts/1 is not in the capabilities: the host would not send the names")
	}
}

func TestApplyHostsBlockWritesOnlyWhenItDiffers(t *testing.T) {
	dir := t.TempDir()
	n := newNetManager(dir, nopLog{})
	n.hostsFile = filepath.Join(dir, "hosts")
	os.WriteFile(n.hostsFile, []byte("127.0.0.1 localhost\n"), 0o644)
	if err := n.applyHostsBlock(); err != nil {
		t.Fatal(err)
	}
	st1, _ := os.Stat(n.hostsFile)
	n.state.Hosts = []api.HostEntry{{Address: "10.99.1.2", Names: []string{"web"}}}
	if err := n.applyHostsBlock(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(n.hostsFile)
	if string(b) != "127.0.0.1 localhost\n10.99.1.2 web # wei-peers\n" {
		t.Fatalf("%q", b)
	}
	st2, _ := os.Stat(n.hostsFile)
	if err := n.applyHostsBlock(); err != nil {
		t.Fatal(err)
	}
	st3, _ := os.Stat(n.hostsFile)
	if !st3.ModTime().Equal(st2.ModTime()) || st1 == nil {
		t.Error("rewritten although nothing changed")
	}
	n.state.Hosts = nil
	if err := n.applyHostsBlock(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(n.hostsFile); string(b) != "127.0.0.1 localhost\n" {
		t.Fatalf("not removed: %q", b)
	}
}

func TestIsolatedDropInsComeAndGoAndNeverTouchOthers(t *testing.T) {
	dir := t.TempDir()
	unitDir := filepath.Join(dir, "etc")
	lib := filepath.Join(dir, "lib")
	os.MkdirAll(lib, 0o755)
	os.WriteFile(filepath.Join(lib, "systemd-networkd-wait-online.service"), nil, 0o644)
	// NetworkManager-wait-online is not installed: nothing is written for it.
	n := newNetManager(dir, nopLog{})
	var ran []string
	n.unitDir, n.unitSearch, n.hasSystemd = unitDir, []string{lib}, func() bool { return true }
	state := "starting"
	n.systemctl = func(a ...string) string {
		ran = append(ran, strings.Join(a, " "))
		if len(a) > 0 && a[0] == "is-system-running" {
			return state
		}
		return ""
	}
	file := filepath.Join(unitDir, "systemd-networkd-wait-online.service.d", isolatedDropIn)
	if err := n.applyIsolated(true); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(b), "ExecStart=/bin/true") || !strings.HasPrefix(string(b), isolatedMarker) {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(unitDir, "NetworkManager-wait-online.service.d")); err == nil {
		t.Error("a drop-in for a unit that is not there")
	}
	if got := strings.Join(ran, "|"); !strings.Contains(got, "daemon-reload") || !strings.Contains(got, "--no-block stop systemd-networkd-wait-online.service") {
		t.Errorf("a boot that was waiting was not released: %v", ran)
	}
	ran = nil
	if err := n.applyIsolated(true); err != nil || len(ran) != 0 {
		t.Errorf("again: %v %v (nothing changed: systemd is left alone)", err, ran)
	}
	state = "running"
	if err := n.applyIsolated(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the drop-in stayed")
	}
	if _, err := os.Stat(filepath.Dir(file)); err == nil {
		t.Error("the empty folder stayed")
	}
	// A file of that name that the agent did not write is never removed or replaced.
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte("[Service]\nTimeoutStartSec=5\n"), 0o644)
	if err := n.applyIsolated(true); err != nil {
		t.Fatal(err)
	}
	if err := n.applyIsolated(false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "TimeoutStartSec") {
		t.Errorf("somebody's file was changed: %q", b)
	}
	// Without systemd, nothing at all.
	n.hasSystemd = func() bool { return false }
	os.Remove(file)
	if err := n.applyIsolated(true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("written without systemd")
	}
}

type nopLog struct{}

func (nopLog) Printf(string, ...any) {}

// The server says whether the daemon isolated the machine, for the update over the network (cmd/wei-agent/netupdate.go), also
// after the agent restarted.
func TestServerSaysWhetherTheMachineIsIsolated(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(Options{StateDir: dir, SocketPath: t.TempDir() + "/r/a.sock"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Isolated() {
		t.Error("isolated before anybody said so")
	}
	s.net.mu.Lock()
	s.net.state.Isolated = true
	_ = s.net.saveLocked()
	s.net.mu.Unlock()
	if !s.Isolated() {
		t.Error("not isolated after the daemon said so")
	}
	s2, err := NewServer(Options{StateDir: dir, SocketPath: t.TempDir() + "/r/a.sock"})
	if err != nil {
		t.Fatal(err)
	}
	if !s2.Isolated() {
		t.Error("the isolation was forgotten by a restart")
	}
}
