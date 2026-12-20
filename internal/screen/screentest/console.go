package screentest

import (
	"fmt"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// ConsoleSeat is who is signed in on a fake machine's console, for the
// listing and starting of programs there (see api.DesktopOpen's TargetConsole).
// Its zero value is the machine's own user, signed in and not locked.
type ConsoleSeat struct {
	// User is who is signed in ("" is DefaultConsoleUser); Own is the
	// machine's own user ("" is the same as User).
	User, Own string
	// Refuse, when set, is why nothing can be started: one of the Console*
	// reasons below (the words of package engine's ConsoleRefused). The menu
	// can still be listed behind a lock.
	Refuse string
}

// DefaultConsoleUser is who is signed in on a console by default.
const DefaultConsoleUser = "dev"

// Why a console refuses (the same words as package engine's Console*).
const (
	ConsoleNoSession          = "no_session"
	ConsoleLocked             = "locked"
	ConsoleNoGraphicalSession = "no_graphical_session"
	ConsoleOtherUser          = "other_user"
)

// ConsoleRefusal is the error of a console that can't take a program now.
type ConsoleRefusal struct{ Reason string }

func (e *ConsoleRefusal) Error() string { return "the console refuses: " + e.Reason }

func (s ConsoleSeat) user() string {
	if s.User == "" {
		return DefaultConsoleUser
	}
	return s.User
}

// FindConsole lists the menu of the session on the console, which has no
// windows; running is refused, as the agent does.
func (m *Menu) FindConsole(s ConsoleSeat, q api.DesktopAppsQuery) (*api.DesktopApps, error) {
	q.Target = api.TargetConsole
	if err := q.Validate(); err != nil {
		return nil, err
	}
	if s.Refuse != "" && s.Refuse != ConsoleLocked {
		return nil, &ConsoleRefusal{Reason: s.Refuse}
	}
	q.Target = ""
	return m.Find(nil, q)
}

// OpenConsole starts a program in the session on the console, as the agent
// does: the answer is started (or exited, for the programs that end), never a
// window. A command starts only in the session of req.CommandUser.
func (m *Menu) OpenConsole(s ConsoleSeat, req api.DesktopOpen) (*api.DesktopOpened, error) {
	if req.Target != api.TargetConsole {
		return nil, fmt.Errorf("not a console request")
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if s.Refuse != "" {
		return nil, &ConsoleRefusal{Reason: s.Refuse}
	}
	user := s.user()
	if len(req.Command) > 0 && (req.CommandUser == "" || req.CommandUser != user) {
		return nil, &ConsoleRefusal{Reason: ConsoleOtherUser}
	}
	if req.App != "" {
		found := false
		for _, a := range m.Apps {
			found = found || a.ID == req.App
		}
		if !found {
			return nil, fmt.Errorf("%w %q", ErrNoApp, req.App)
		}
		return &api.DesktopOpened{Outcome: api.OpenStarted, PID: 4400, Running: true, User: user}, nil
	}
	switch baseOf(req.Command[0]) {
	case CommandEnds:
		return &api.DesktopOpened{Outcome: api.OpenExited, PID: 4401, Exited: true, User: user}, nil
	case CommandFails:
		return &api.DesktopOpened{Outcome: api.OpenExited, PID: 4402, Exited: true, ExitCode: 1, Output: FailsOutput, User: user}, nil
	}
	return &api.DesktopOpened{Outcome: api.OpenStarted, PID: 4403, Running: true, User: user}, nil
}

func baseOf(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[i+1:]
		}
	}
	return p
}
