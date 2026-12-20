package guest

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Displacement (.agents/docs/design/agent-resolver.md, "When the agent is down, restarting or replaced", phase 4): something rewrites /etc/resolv.conf
// (dhclient, dhcpcd, NetworkManager, cloud-init) or removes the drop-in the agent wrote. The agent watches the directories of the files it keeps with
// inotify, as a signal and nothing more: an event for one of those names makes it look at the machine again (the same re-check that runs every 30
// seconds, which stays as the net under it, since inotify tells nothing of a file that changed while the agent was not running, and some
// systems have no inotify at all). When the look finds a file the agent had written changed, it writes it again and counts the displacement, which
// the status shows (counter, time, a warning) and the host writes as an `attach` line of the audit.

// fileWatcher says when a file of a set of names in a set of directories may have changed. It is a signal: its events carry nothing.
type fileWatcher interface {
	// events gets a value when something happened to a watched name since the last one was taken (events are merged).
	events() <-chan struct{}
	// watch makes the watched set the given one: directory to base names. Directories that do not exist yet are tried at the next call.
	watch(targets map[string][]string)
	close()
}

// watchTargeter is a pointer that knows which files it keeps (directory to base names).
type watchTargeter interface {
	watchTargets() map[string][]string
}

// The pace of the watcher's re-checks (variables, so that the tests shorten them).
var (
	// resolverEventDebounce is the wait after the first event, so that the several a write makes are one re-check.
	resolverEventDebounce = 250 * time.Millisecond
	// resolverEventsPerMinute is the most re-checks the events may start in a minute: past it the 30 s check is the only one, so that a program that
	// rewrites the file as fast as the agent writes it back costs a few writes a minute and not a loop.
	resolverEventsPerMinute = 10
)

// displacedWindow is how long a displacement shows as a warning of the status.
const displacedWindow = 10 * time.Minute

// recordDisplacementLocked counts a displacement: files are what the agent had to write again.
func (m *resolverManager) recordDisplacementLocked(files []string) {
	now := m.now()
	m.eng.ctr.displaced.Add(1)
	m.displacedAt, m.displacedFiles = now, files
	m.recent = append(m.recent, now)
	for len(m.recent) > 0 && now.Sub(m.recent[0]) > 5*time.Minute {
		m.recent = m.recent[1:]
	}
	m.logf("resolver: %s was changed by something else; written again", strings.Join(files, ", "))
}

// displacedWarningLocked is the line of the status that tells a person about a displacement (empty when there has been none lately).
func (m *resolverManager) displacedWarningLocked() string {
	if m.displacedAt.IsZero() || m.now().Sub(m.displacedAt) > displacedWindow {
		return ""
	}
	s := fmt.Sprintf("something else changed %s at %s and the agent wrote it again (%d times since the agent started)",
		strings.Join(m.displacedFiles, ", "), m.displacedAt.UTC().Format("15:04:05Z"), m.eng.ctr.displaced.Load())
	if len(m.recent) >= 5 {
		s += fmt.Sprintf("; it did so %d times in the last 5 minutes, which is a program that fights the agent for the file (dhclient, a network manager, cloud-init): find it and tell it to leave the file alone", len(m.recent))
	}
	return s
}

// watchLoop turns the watcher's events into re-checks, at most resolverEventsPerMinute a minute.
func (m *resolverManager) watchLoop(ctx context.Context, w fileWatcher, do func()) {
	var starts []time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.events():
		}
		// let the burst of events of one write end
		select {
		case <-ctx.Done():
			return
		case <-time.After(resolverEventDebounce):
		}
		select {
		case <-w.events():
		default:
		}
		now := time.Now()
		for len(starts) > 0 && now.Sub(starts[0]) > time.Minute {
			starts = starts[1:]
		}
		if len(starts) >= resolverEventsPerMinute {
			continue // the periodic check will look
		}
		starts = append(starts, now)
		do()
	}
}
