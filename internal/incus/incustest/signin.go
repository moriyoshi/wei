package incustest

import (
	"context"
	"fmt"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
)

// signInState is what a Windows guest has of an account's password and Winlogon: the password of the account
// (which, like the real agent's, starts as a random one nobody knows), and the user and secret of the
// automatic sign-in.
type signInState struct {
	password string
	initial  bool
	autoUser string
	secret   string
	autoOn   bool
}

func (g *guest) signInLocked() *signInState {
	if g.signin == nil {
		g.signin = &signInState{password: "random-nobody-knows", initial: true}
	}
	return g.signin
}

// SetSignIn implements incus.SignInAgent with the rules of the real agent (guest/signin.go).
func (a *agentConn) SetSignIn(ctx context.Context, req agentapi.SignInRequest) (*agentapi.SignInStatus, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if !a.isWindows() {
		return nil, &host.RemoteError{Status: 409, Code: agentapi.CodeUnsupported, Message: "automatic sign-in is for Windows machines"}
	}
	bad := func(format string, args ...any) error {
		return &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: fmt.Sprintf(format, args...)}
	}
	if !agentapi.ValidWindowsUserName(req.Name) {
		return nil, bad("name: %q is not a valid local account name", req.Name)
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if _, ok := g.users[req.Name]; !ok {
		return nil, bad("name: the account %s does not exist", req.Name)
	}
	s := g.signInLocked()
	st := &agentapi.SignInStatus{Name: req.Name}
	if !req.Enable {
		if req.Forget {
			s.password, s.initial = "random-forgotten", true
		}
		s.autoOn, s.secret = false, ""
		st.State, st.Detail = agentapi.SignInOff, "automatic sign-in is off"
		return st, nil
	}
	if req.Password == "" {
		return nil, bad("password: required to turn automatic sign-in on")
	}
	may := req.Reset || s.initial || (req.Previous != "" && req.Previous == s.password)
	for _, e := range req.Earlier {
		may = may || e == s.password
	}
	if !may {
		if req.Previous != "" {
			s.autoOn, s.secret = false, ""
		}
		st.State, st.Detail = agentapi.SignInChanged, "the password of the account was changed in the machine, so it was left as it is"
		return st, nil
	}
	s.password, s.initial = req.Password, false
	s.autoOn, s.autoUser, s.secret = true, req.Name, req.Password
	st.State, st.PasswordIsSet, st.Detail = agentapi.SignInOn, true, "the console signs "+req.Name+" in at boot"
	return st, nil
}

// WindowsSignIn reports the automatic sign-in of a Windows machine: the user, whether it is on, and whether
// the secret is the account's password (the fake has no registry, so a clear-text copy can't exist).
func (w *World) WindowsSignIn(instance string) (user string, on, secretIsPassword bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	g := w.guests[instance]
	if g == nil || g.signin == nil {
		return "", false, false
	}
	return g.signin.autoUser, g.signin.autoOn, g.signin.autoOn && g.signin.secret == g.signin.password
}

// ChangeWindowsPassword plays a person who changed the account's password in the machine.
func (w *World) ChangeWindowsPassword(instance, password string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		s := g.signInLocked()
		s.password, s.initial = password, false
	}
}

// WindowsPasswordIs says whether the account's password is pw (for tests that must not print it).
func (w *World) WindowsPasswordIs(instance, pw string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	g := w.guests[instance]
	return g != nil && g.signin != nil && g.signin.password == pw
}

// RestoreWindowsDisk plays a restore of a snapshot: the account has the password it had then (initial: the random
// one the agent made, before the host set any) and Winlogon has no sign-in configured.
func (w *World) RestoreWindowsDisk(instance, password string, initial bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		g.signin = &signInState{password: password, initial: initial}
	}
}

// WindowsPasswordForgotten says that the account has a password nobody knows (set again by the agent as when it made
// the account) and no sign-in.
func (w *World) WindowsPasswordForgotten(instance string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	g := w.guests[instance]
	return g != nil && g.signin != nil && g.signin.initial && !g.signin.autoOn && g.signin.secret == ""
}
