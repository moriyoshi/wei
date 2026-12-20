package incustest

import (
	"context"
	"fmt"
	"io"
	"sync"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
)

// The SSH server of a fake machine, as the agent watches it (agent/api/sshwatch.go): the world says whether a box has an
// SSH server (NoSSHServer, for every machine; SetSSHServer, for one), and a machine's open streams hear of a change at once, as
// the real agent's loop would tell it within its period. What arrives is checked as the host's stream checks it
// (host.ValidSSHState), so that a fake that lets through what the real one refuses fails here.

type fakeSSHWatch struct {
	w    *World
	name string
	ch   chan agentapi.SSHWatchEvent
	done chan struct{}
	once sync.Once
}

func (s *fakeSSHWatch) Next() (agentapi.SSHState, error) {
	select {
	case ev := <-s.ch:
		if ev.Unsupported != "" {
			return agentapi.SSHState{}, fmt.Errorf("%w: %s", host.ErrSSHWatchUnsupported, ev.Unsupported)
		}
		return host.ValidSSHState(ev.SSH)
	case <-s.done:
		return agentapi.SSHState{}, io.EOF
	}
}

func (s *fakeSSHWatch) Close() error { s.finish(); return nil }

func (s *fakeSSHWatch) finish() { s.once.Do(func() { close(s.done) }) }

func (s *fakeSSHWatch) isDone() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// sshStateLocked is what the SSH server of a machine is now: the machine's own, else the world's.
func (w *World) sshStateLocked(instance string) agentapi.SSHState {
	if st, ok := w.sshServers[instance]; ok {
		return st
	}
	return worldSSH(w.noSSH)
}

func worldSSH(none bool) agentapi.SSHState {
	if none {
		return agentapi.SSHState{Detail: "no SSH server is installed in this machine"}
	}
	return agentapi.SSHState{Available: true, Running: true, Enabled: true, Port: 22, HostKeys: []string{"ssh-ed25519 AAAAFAKEHOSTKEY"}}
}

// OpenSSHWatch implements incus.SSHWatchAgent.
func (a *agentConn) OpenSSHWatch(ctx context.Context) (host.SSHWatchStream, error) {
	if _, err := a.guest(); err != nil {
		return nil, err
	}
	if a.isWindows() {
		return nil, fmt.Errorf("%w: a Windows machine has no SSH server of ours", host.ErrSSHWatchUnsupported)
	}
	a.w.mu.Lock()
	old := a.w.oldSSHWatch
	st := a.w.sshStateLocked(a.name)
	a.w.mu.Unlock()
	if old {
		return nil, fmt.Errorf("%w: the agent in the machine is older than this", host.ErrSSHWatchUnsupported)
	}
	s := &fakeSSHWatch{w: a.w, name: a.name, ch: make(chan agentapi.SSHWatchEvent, 64), done: make(chan struct{})}
	s.ch <- agentapi.SSHWatchEvent{SSH: st}
	a.w.mu.Lock()
	a.w.sshStreams = append(a.w.sshStreams, s)
	a.w.mu.Unlock()
	return s, nil
}

// NoSSHServer says whether the machines of this world have no SSH server (true) or one that runs (false), now: it is what a
// new user finds at `up` and `provision`, and what the open SSH watch streams of every machine without a state of its own say.
func (w *World) NoSSHServer(v bool) {
	w.mu.Lock()
	w.noSSH = v
	w.mu.Unlock()
	w.sshSay("")
}

// SetSSHServer sets the SSH server of one machine, whatever the world says: what the guest agent finds there. A watching stream
// hears it at once.
func (w *World) SetSSHServer(instance string, st agentapi.SSHState) {
	w.mu.Lock()
	if w.sshServers == nil {
		w.sshServers = map[string]agentapi.SSHState{}
	}
	w.sshServers[instance] = st
	w.mu.Unlock()
	w.sshSay(instance)
}

// OldSSHWatch makes the Linux agents the ones before the SSH watch: they don't say CapSSHWatch.
func (w *World) OldSSHWatch(v bool) { w.mu.Lock(); w.oldSSHWatch = v; w.mu.Unlock() }

// SSHWatchOpen is the number of SSH watch streams open on an instance now.
func (w *World) SSHWatchOpen(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, s := range w.sshStreams {
		if s.name == instance && !s.isDone() {
			n++
		}
	}
	return n
}

// SSHWatchInject sends a line as the guest could (not what its own checks would make): the host must refuse what is not valid.
func (w *World) SSHWatchInject(instance string, ev agentapi.SSHWatchEvent) {
	for _, s := range w.sshOpen(instance) {
		select {
		case s.ch <- ev:
		case <-s.done:
		}
	}
}

func (w *World) sshOpen(instance string) []*fakeSSHWatch {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []*fakeSSHWatch
	for _, s := range w.sshStreams {
		if (instance == "" || s.name == instance) && !s.isDone() {
			out = append(out, s)
		}
	}
	return out
}

// sshSay sends the state to the open streams of an instance ("": of every instance).
func (w *World) sshSay(instance string) {
	for _, s := range w.sshOpen(instance) {
		w.mu.Lock()
		st := w.sshStateLocked(s.name)
		w.mu.Unlock()
		select {
		case s.ch <- agentapi.SSHWatchEvent{SSH: st}:
		case <-s.done:
		}
	}
}
