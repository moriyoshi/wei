package termsession

import (
	"context"
	"regexp"
	"time"

	"github.com/moriyoshi/wei/api"
)

// Why a wait ended.
const (
	WaitMatch   = "match"   // the pattern matched new output
	WaitSilence = "silence" // no output for the silence time
	WaitExit    = "exit"    // the shell ended
	WaitEnded   = "ended"   // the session ended for another reason: closed, idle, machine stopped
	WaitTimeout = "timeout" // the time limit
	WaitCancel  = "cancelled"
)

// matchWindow bounds the text a pattern is matched against: the last part of
// the output since the wait began.
const matchWindow = 256 << 10

// recheck is the least time between two looks at new output, so that a flood
// of small writes costs a few matches a second, not thousands.
const recheck = 20 * time.Millisecond

// WaitOptions says what to wait for. Any of them ends the wait; Timeout is
// the limit and is required.
type WaitOptions struct {
	// From is the position the wait starts at. Output before it never
	// matches, so that a prompt that was already there can't satisfy a wait
	// for the next one. Negative means now.
	From int64
	// Pattern is an RE2 regular expression, matched against the text of the
	// output since From (see Plain), or against the screen if OnScreen. A
	// screen only counts once output has come after From.
	Pattern  *regexp.Regexp
	OnScreen bool
	// Silence ends the wait when the shell has written nothing for this long.
	Silence time.Duration
	Timeout time.Duration
}

// WaitResult says which condition ended the wait.
type WaitResult struct {
	Reason string
	// Match is the text that matched (cut to 1 KiB).
	Match string
	// Position is the end of the output at that moment.
	Position int64
}

// Wait blocks until output matches, goes quiet, the shell ends, the time is
// up, or ctx ends. The whole wait counts as use of the session.
func (s *Session) Wait(ctx context.Context, o WaitOptions) WaitResult {
	s.mu.Lock()
	s.waiters++
	s.touch()
	if o.From < 0 {
		o.From = s.ring.end
	}
	begun := s.m.now()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.waiters--
		s.touch()
		s.mu.Unlock()
	}()

	deadline := time.NewTimer(o.Timeout)
	defer deadline.Stop()
	var lastChecked int64 = -1
	for {
		s.mu.Lock()
		now := s.m.now()
		res, wake := s.checkLocked(o, begun, now, &lastChecked)
		notify := s.notify
		s.mu.Unlock()
		if res != nil {
			return *res
		}
		var tick <-chan time.Time
		var tm *time.Timer
		if wake > 0 {
			tm = time.NewTimer(wake)
			tick = tm.C
		}
		select {
		case <-notify:
			// Many small writes arrive together: look at them once.
			select {
			case <-time.After(recheck):
			case <-ctx.Done():
			}
		case <-tick:
		case <-deadline.C:
			if tm != nil {
				tm.Stop()
			}
			return s.result(WaitTimeout, "")
		case <-ctx.Done():
			if tm != nil {
				tm.Stop()
			}
			return s.result(WaitCancel, "")
		}
		if tm != nil {
			tm.Stop()
		}
	}
}

func (s *Session) result(reason, match string) WaitResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	return WaitResult{Reason: reason, Match: match, Position: s.ring.end}
}

// checkLocked looks at the conditions. If none holds it says how long to
// wait before the silence one could.
func (s *Session) checkLocked(o WaitOptions, begun, now time.Time, lastChecked *int64) (*WaitResult, time.Duration) {
	end := s.ring.end
	if o.Pattern != nil && end > o.From && end != *lastChecked {
		*lastChecked = end
		text := ""
		if o.OnScreen {
			if s.emu != nil {
				text = joinLines(s.emu.Lines())
			}
		} else {
			from := max2(o.From, s.ring.start())
			if end-from > matchWindow {
				from = end - matchWindow
			}
			data, _ := s.ring.read(from, int(end-from))
			text = Plain(data[:safeCut(data)])
		}
		if loc := o.Pattern.FindStringIndex(text); loc != nil {
			m := text[loc[0]:loc[1]]
			if len(m) > 1024 {
				m = m[:1024]
			}
			return &WaitResult{Reason: WaitMatch, Match: m, Position: end}, 0
		}
	}
	switch s.state {
	case api.TerminalExited:
		return &WaitResult{Reason: WaitExit, Position: end}, 0
	case api.TerminalEnded:
		return &WaitResult{Reason: WaitEnded, Position: end}, 0
	}
	if o.Silence > 0 {
		since := s.lastOutput
		if since.Before(begun) {
			since = begun
		}
		if left := o.Silence - now.Sub(since); left <= 0 {
			return &WaitResult{Reason: WaitSilence, Position: end}, 0
		} else {
			return nil, left
		}
	}
	return nil, 0
}

func joinLines(lines []string) string {
	n := 0
	for _, l := range lines {
		n += len(l) + 1
	}
	b := make([]byte, 0, n)
	for i, l := range lines {
		if i > 0 {
			b = append(b, '\n')
		}
		b = append(b, l...)
	}
	return string(b)
}
