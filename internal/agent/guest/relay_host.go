package guest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// A relay on a port may have a name (api.RelayConfig.Host): the agent keeps one line of /etc/hosts for it, `127.0.0.1 NAME # wei-relay-RELAY`, and
// the file RelayInfoFile in the relay's folder says the name and the port, for the programs that use the relay (`wei-agent gossip`). The line goes with the
// relay: its cleanup removes it, and the agent removes the lines a former agent left when it starts. Only lines that end in the marker are ever changed.

// hostsMu orders the agent's own writes of the hosts file (the network manager's lines are written under it too).
var hostsMu sync.Mutex

func relayMarker(name string) string { return api.RelayHostsMarker + "-" + name }

// relayNames is the agent's resolver as the relays see it: it answers a relay's host name by 127.0.0.1 itself while it covers the machine, and
// then the hosts file has no line for the name (a hosts line beats the DNS, so a stale one would hide a correct answer). While it does not, the
// line is written as it always was.
type relayNames interface {
	setLocal(host string)
	clearLocal(host string)
	handles(host string) bool
}

// hostLine is the host name to put in the hosts file for a relay: none when the resolver answers it.
func (m *relayManager) hostLine(host string) string {
	if m.names != nil && m.names.handles(host) {
		return ""
	}
	return host
}

// syncHostLines makes the lines of the relays' names what coverage says now (the resolver calls it when it starts or stops covering the machine).
func (m *relayManager) syncHostLines() {
	if m.hostsFile == "" {
		return
	}
	type nh struct{ name, host string }
	var list []nh
	m.mu.Lock()
	for _, r := range m.relays {
		if r.host != "" && r.ln != nil {
			list = append(list, nh{r.name, r.host})
		}
	}
	m.mu.Unlock()
	hostsMu.Lock()
	defer hostsMu.Unlock()
	b, err := os.ReadFile(m.hostsFile)
	if err != nil {
		return
	}
	out := string(b)
	for _, r := range list {
		out = UpdateRelayHosts(out, r.name, m.hostLine(r.host))
	}
	if out != string(b) {
		_ = writeFileAtomic(m.hostsFile, []byte(out), 0o644)
	}
}

// setRelayHost writes the relay's line and its info file, and returns the function that takes them away.
func (m *relayManager) setRelayHost(name, host string, port int) (func(), error) {
	if m.hostsFile == "" {
		return nil, errCoded{status: 409, code: api.CodeUnsupported, msg: "this machine can't give a relay a name"}
	}
	if m.names != nil {
		m.names.setLocal(host)
	}
	hostsMu.Lock()
	defer hostsMu.Unlock()
	b, err := os.ReadFile(m.hostsFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := UpdateRelayHosts(string(b), name, m.hostLine(host))
	if out != string(b) {
		if err := writeFileAtomic(m.hostsFile, []byte(out), 0o644); err != nil {
			return nil, fmt.Errorf("write %s: %w", m.hostsFile, err)
		}
	}
	dir := m.dir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	info, _ := json.Marshal(api.RelayInfo{Host: host, Port: port})
	if err := writeFileAtomic(filepath.Join(dir, api.RelayInfoFile), append(info, '\n'), 0o644); err != nil {
		return nil, err
	}
	return func() { m.clearRelayHost(name, host) }, nil
}

// clearRelayHost removes the relay's line and info file.
func (m *relayManager) clearRelayHost(name, host string) {
	_ = os.Remove(filepath.Join(m.dir(name), api.RelayInfoFile))
	if m.names != nil {
		m.names.clearLocal(host)
	}
	if m.hostsFile == "" {
		return
	}
	hostsMu.Lock()
	defer hostsMu.Unlock()
	b, err := os.ReadFile(m.hostsFile)
	if err != nil {
		return
	}
	if out := UpdateRelayHosts(string(b), name, ""); out != string(b) {
		_ = writeFileAtomic(m.hostsFile, []byte(out), 0o644)
	}
}

// sweepRelayHosts removes every relay line of the hosts file: a relay does not outlive the agent that made it.
func (m *relayManager) sweepRelayHosts() {
	if m.hostsFile == "" {
		return
	}
	hostsMu.Lock()
	defer hostsMu.Unlock()
	b, err := os.ReadFile(m.hostsFile)
	if err != nil || !strings.Contains(string(b), api.RelayHostsMarker+"-") {
		return
	}
	if out := UpdateRelayHosts(string(b), "", ""); out != string(b) {
		_ = writeFileAtomic(m.hostsFile, []byte(out), 0o644)
	}
}

// UpdateRelayHosts returns hosts with the line of the relay `name` set to `127.0.0.1 host` (no line when host is empty), leaving every other line as it was.
// With name empty, every relay's line is taken away.
func UpdateRelayHosts(hosts, name, host string) string {
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(hosts, "\n"), "\n") {
		t := strings.TrimSpace(l)
		if relayLine(t) && (name == "" || strings.HasSuffix(t, " "+relayMarker(name))) {
			continue
		}
		lines = append(lines, l)
	}
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	if host != "" {
		lines = append(lines, "127.0.0.1 "+host+" "+relayMarker(name))
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// relayLine says whether a line is one the agent wrote for a relay: the loopback, one name, and the marker with a relay's name, nothing else.
func relayLine(t string) bool {
	f := strings.Fields(t)
	return len(f) == 4 && f[0] == "127.0.0.1" && f[2] == "#" && strings.HasPrefix(f[3], "wei-relay-")
}
