package incustest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/journal"
	"github.com/moriyoshi/wei/internal/agent/journal/journaltest"
)

// The journal of a fake machine: the real follower (package journal, the code the
// guest agent runs) over a fake journalctl (journaltest) that behaves as the real
// one does where the follower depends on it: cursors, sequence numbers that a
// vacuum or a restore take away, boot ids. What the machine's programs write is
// World.Journal(instance).Add(...). A reboot gives the journal a new boot id.

// Journal returns the fake journal of an instance, created when it is first
// asked for. It is the machine's own: a restart of the daemon (a new engine on
// the same World) finds it as it was.
func (w *World) Journal(instance string) *journaltest.Journal {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.journalLocked(instance)
}

func (w *World) journalLocked(instance string) *journaltest.Journal {
	if w.journals == nil {
		w.journals = map[string]*journaltest.Journal{}
	}
	j := w.journals[instance]
	if j == nil {
		j = journaltest.NewJournal()
		// Each machine has a journal of its own: the series differs.
		j.Replace(fmt.Sprintf("%016x%016x", hashOf(instance), hashOf(instance+"/series")), bootID(instance, 1))
		w.journals[instance] = j
	}
	// A start of the machine is a new boot: what is written from now on has its id.
	j.Reboot(bootID(instance, max(w.inc.Boots(instance), 1)))
	return j
}

func hashOf(s string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

func bootID(instance string, boots int) string {
	return fmt.Sprintf("%016x%016x", hashOf(instance+"/boot"), uint64(boots))
}

// NoJournal makes the machine one that has no systemd journal (an Alpine image).
func (w *World) NoJournal(instance string, v bool) {
	w.mu.Lock()
	if w.noJournal == nil {
		w.noJournal = map[string]bool{}
	}
	w.noJournal[instance] = v
	w.mu.Unlock()
}

// OldLogs makes the Linux agents the ones before the logs: they don't say CapLogs.
func (w *World) OldLogs(v bool) { w.mu.Lock(); w.oldLogs = v; w.mu.Unlock() }

// LogStreams counts the streams of logs of an instance that are open now.
func (w *World) LogStreams(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, s := range w.logStreams {
		if s.name == instance && !s.isDone() {
			n++
		}
	}
	return n
}

// DropLogs ends every stream of logs of the instance the way the loss of the
// session does.
func (w *World) DropLogs(instance string) {
	w.mu.Lock()
	var hit []*fakeLogs
	for _, s := range w.logStreams {
		if s.name == instance {
			hit = append(hit, s)
		}
	}
	w.mu.Unlock()
	for _, s := range hit {
		s.finish(true)
	}
}

// OpenLogs implements incus.LogsAgent. The Linux agent follows the journal on
// the session; the Windows agent says that its event log is not supported yet,
// as the real one does.
func (a *agentConn) OpenLogs(ctx context.Context, open agentapi.LogsOpen) (host.LogsStream, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	_ = g
	a.w.mu.Lock()
	old := a.w.oldLogs
	missing := a.w.noJournal[a.name]
	jr := a.w.journalLocked(a.name)
	a.w.mu.Unlock()
	if old && !a.isWindows() {
		return nil, fmt.Errorf("%w: the agent in the machine is older than its logs", host.ErrLogsUnsupported)
	}
	boots := a.w.inc.Boots(a.name)
	s := &fakeLogs{w: a.w, name: a.name, boots: boots, out: make(chan []byte), done: make(chan struct{})}
	sctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	a.w.mu.Lock()
	a.w.logStreams = append(a.w.logStreams, s)
	a.w.mu.Unlock()
	send := func(m agentapi.LogsMsg) error {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		select {
		case s.out <- append(b, '\n'):
			return nil
		case <-sctx.Done():
			return sctx.Err()
		}
	}
	go func() {
		defer s.finish(false)
		if a.isWindows() {
			_ = send(agentapi.LogsMsg{T: agentapi.LogsState, State: "unsupported", Reason: "the Windows event log is not supported yet"})
			<-sctx.Done()
			return
		}
		var run journal.Runner = jr
		if missing {
			run = noJournal{jr}
		}
		_ = journal.New(journal.Config{Runner: run, BackoffMin: 20 * time.Millisecond, BackoffMax: 200 * time.Millisecond, PosEvery: 200 * time.Millisecond}).Run(sctx, open, send)
		<-sctx.Done()
	}()
	return s, nil
}

type noJournal struct{ *journaltest.Journal }

func (noJournal) Unavailable() string { return "this machine has no journalctl (it has no systemd)" }

type fakeLogs struct {
	w      *World
	name   string
	boots  int
	out    chan []byte
	done   chan struct{}
	cancel context.CancelFunc
	once   sync.Once
	lost   bool
}

func (s *fakeLogs) isDone() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *fakeLogs) finish(lost bool) {
	s.once.Do(func() {
		s.lost = lost
		s.cancel()
		close(s.done)
	})
}

// Next also notices what the real stream does: the machine stopped or started
// again, and the session with it.
func (s *fakeLogs) Next() (agentapi.LogsMsg, int, error) {
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case b := <-s.out:
			var m agentapi.LogsMsg
			if err := json.Unmarshal(b, &m); err != nil {
				return m, len(b), err
			}
			return m, len(b), nil
		case <-s.done:
			if s.lost {
				return agentapi.LogsMsg{}, 0, fmt.Errorf("%w: the logs' session ended", host.ErrUnreachable)
			}
			return agentapi.LogsMsg{}, 0, errors.New("the stream of logs was closed")
		case <-tick.C:
			if _, err := s.w.guestFor(s.name); err != nil || s.w.inc.Boots(s.name) != s.boots {
				s.finish(true)
			}
		}
	}
}

func (s *fakeLogs) Ack() error { return nil }

func (s *fakeLogs) Close() error { s.finish(false); return nil }
