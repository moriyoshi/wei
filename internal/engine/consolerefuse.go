package engine

import "github.com/moriyoshi/wei/api"

// Why programs can't be started on a machine's console now: the answers of
// ConsoleRefused. They are the same whatever guest and test double says them.
const (
	ConsoleNoSession          = "no_session"           // nobody is signed in (a sign-in screen, a text login, still booting)
	ConsoleLocked             = "locked"               // the screen is locked
	ConsoleNoGraphicalSession = "no_graphical_session" // the session on the screen is a text console, or not ready
	ConsoleOtherUser          = "other_user"           // root, or for a command not the machine's own user
)

// ConsoleRefused is the refusal to start a program on a machine's console,
// in words for a model that has to decide what to do next. The words are
// ours: nothing the guest said goes into them.
func ConsoleRefused(reason string) *Error {
	switch reason {
	case ConsoleNoSession:
		return ConflictCode(api.CodeNoSession, "Nobody is signed in on the machine's screen: it shows a sign-in screen or a text login, or is still starting. Take a screenshot to see which; sign in with screen_input (the user's name and password), then try again.")
	case ConsoleLocked:
		return ConflictCode(api.CodeSecureDesktop, "The machine's screen is locked, and nothing is started behind a lock. Unlock it with screen_input (the password is the user's to give), then try again.")
	case ConsoleNoGraphicalSession:
		return ConflictCode(api.CodeScreenUnavailable, "The session on the machine's screen is not a graphical one (a text console, or a desktop that is still starting). Take a screenshot to see which; start the desktop with screen_input, or wait a few seconds.")
	case ConsoleOtherUser:
		return ConflictCode(api.CodeScreenUnavailable, "Nothing was started: the session on the screen is root's, or another user's than the machine's own, and a command may start only in the machine's own user's session (an application from the menu, `app`, may start in anyone's but root's). Sign in as the machine's own user with screen_input, or use `app`.")
	}
	return ConflictCode(api.CodeScreenUnavailable, "Nothing was started on the machine's screen.")
}
