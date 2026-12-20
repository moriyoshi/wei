package egress

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// The budgets of the names that no rule covers (.agents/docs/design/agent-resolver.md, "Limits", the unmatched-names bucket, phase 4). With
// `egress.dns.gate: connect` a lookup of a name that no allow rule covers is answered without a question to a person, so the DNS of such a machine is a way
// out for a few bytes a name. Real traffic looks up few distinct names a minute; a tunnel is a stream of distinct, long names. Two budgets per machine
// bound it:
//
//   - the distinct names that no rule covers: DefaultUnmatchedNamesPerMinute (120) a minute;
//   - of those, the names with a label of LongLabel (40) characters or more: DefaultLongLabelNamesPerMinute (20) a minute.
//
// Past a budget the lookup is REFUSED (EDE "prohibited"), counted and written as one aggregated `limit` line a minute; a name that was counted already
// in the last minute is answered again (a repeat carries nothing new). A tunnel then gets about two names a second, some 300 bytes a second, instead
// of the 50 lookups a second of the rate limit. The numbers are the design's proposals: **no real traffic of a development machine was measured**
// (package managers and CDNs have long labels), which is why they are settings (`egress.dns.limits`) and -1 turns a budget off.

// The defaults of the budgets and what they count.
const (
	DefaultUnmatchedNamesPerMinute = 120
	DefaultLongLabelNamesPerMinute = 20
	// LongLabel is the length of a label that makes a name a long-label name.
	LongLabel = 40
	// NoDNSLimit as a setting turns a budget off.
	NoDNSLimit = -1

	dnsBudgetWindow = time.Minute
)

// DNSLimits are the budgets of one machine's unmatched names (0: the default of each; NoDNSLimit: no budget).
type DNSLimits struct {
	UnmatchedNamesPerMinute int
	LongLabelNamesPerMinute int
}

func (l *DNSLimits) defaults() {
	if l.UnmatchedNamesPerMinute == 0 {
		l.UnmatchedNamesPerMinute = DefaultUnmatchedNamesPerMinute
	}
	if l.LongLabelNamesPerMinute == 0 {
		l.LongLabelNamesPerMinute = DefaultLongLabelNamesPerMinute
	}
}

// longLabel says whether a name has a label of LongLabel characters or more.
func longLabel(name string) bool {
	for {
		i := strings.IndexByte(name, '.')
		l := len(name)
		if i >= 0 {
			l = i
		}
		if l >= LongLabel {
			return true
		}
		if i < 0 {
			return false
		}
		name = name[i+1:]
	}
}

// distinctWindow counts the distinct names seen in the last minute. A name counts from the moment it was first seen and stops counting a minute later.
type distinctWindow struct {
	seen map[string]time.Time
	q    []stamped
}

type stamped struct {
	name string
	at   time.Time
}

func (w *distinctWindow) expire(now time.Time) {
	for len(w.q) > 0 && now.Sub(w.q[0].at) >= dnsBudgetWindow {
		if w.seen[w.q[0].name].Equal(w.q[0].at) {
			delete(w.seen, w.q[0].name)
		}
		w.q = w.q[1:]
	}
	if len(w.q) == 0 {
		w.q = nil
	}
}

func (w *distinctWindow) has(name string) bool { _, ok := w.seen[name]; return ok }

func (w *distinctWindow) add(name string, now time.Time) {
	if w.seen == nil {
		w.seen = map[string]time.Time{}
	}
	w.seen[name] = now
	w.q = append(w.q, stamped{name, now})
}

// nameBudget is the budgets of one machine.
type nameBudget struct {
	mu   sync.Mutex
	all  distinctWindow
	long distinctWindow
}

// take says why a lookup of a name that no rule covers is over the machine's budgets, or "" when it is within them (and counts it).
func (b *nameBudget) take(name string, now time.Time, l DNSLimits) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.all.expire(now)
	b.long.expire(now)
	if b.all.has(name) {
		return "" // counted in the last minute: a repeat carries nothing new
	}
	long := longLabel(name)
	if l.UnmatchedNamesPerMinute > 0 && len(b.all.seen) >= l.UnmatchedNamesPerMinute {
		return fmt.Sprintf("over the %d different names a minute that no rule covers (egress.dns.limits.unmatched_names_per_minute)", l.UnmatchedNamesPerMinute)
	}
	if long && l.LongLabelNamesPerMinute > 0 && len(b.long.seen) >= l.LongLabelNamesPerMinute {
		return fmt.Sprintf("over the %d names a minute with a label of %d+ characters that no rule covers (egress.dns.limits.long_label_names_per_minute)", l.LongLabelNamesPerMinute, LongLabel)
	}
	b.all.add(name, now)
	if long {
		b.long.add(name, now)
	}
	return ""
}

// unmatchedOver is the check the judgement makes for a lookup that no rule covers and that dns.gate: connect lets through: it says why the lookup is
// refused, or "".
func (s *Service) unmatchedOver(m *machine, name string) string {
	l := s.cfg().DNSLimits
	l.defaults()
	return m.names.take(name, s.now(), l)
}
