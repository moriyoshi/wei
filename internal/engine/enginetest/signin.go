package enginetest

import (
	"context"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	machinepkg "github.com/moriyoshi/wei/internal/machine"
)

var _ engine.ConsoleSignIn = (*Fake)(nil)

// fakeSignIn is a Windows machine's console sign-in: what the real engine keeps in a file and in the instance.
type fakeSignIn struct {
	password string
	changed  bool // somebody changed the password in the machine
}

// MakeWindows makes a machine of the fake a Windows machine: it has a console sign-in, with a password of the
// daemon's making, from the time it exists (unless its spec says auto_sign_in false).
func (f *Fake) MakeWindows(env, machine string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.signins == nil {
		f.signins = map[string]*fakeSignIn{}
	}
	pw, _ := machinePassword()
	f.signins[env+"/"+machine] = &fakeSignIn{password: pw}
}

// ChangeWindowsPassword plays a person who changed the user's password in the machine.
func (f *Fake) ChangeWindowsPassword(env, machine string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.signins[env+"/"+machine]; s != nil {
		s.changed = true
	}
}

// WindowsPassword is for tests: the password the fake keeps for a machine, which no test may print.
func (f *Fake) WindowsPassword(env, machine string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.signins[env+"/"+machine]; s != nil {
		return s.password
	}
	return ""
}

func machinePassword() (string, error) { return machinepkg.NewWindowsPassword(api.DefaultSSHUser) }

// signInView is the machine's record, for machineView; nil for a machine that isn't Windows or isn't created.
func (f *Fake) signInView(env string, e *fakeEnv, name string) *api.ConsoleSignIn {
	s := f.signins[env+"/"+name]
	if s == nil || e.machines[name].state == api.StateNotCreated {
		return nil
	}
	spec, _ := machineSpec(e, name)
	user := spec.SSH.User
	if user == "" {
		user = api.DefaultSSHUser
	}
	switch {
	case spec.AutoSignIn != nil && !*spec.AutoSignIn:
		return &api.ConsoleSignIn{User: user, State: api.SignInOff, HasPassword: false}
	case s.changed:
		return &api.ConsoleSignIn{User: user, State: api.SignInChanged, Detail: "the password was changed in the machine"}
	}
	return &api.ConsoleSignIn{User: user, State: api.SignInOn, HasPassword: true}
}

// SignInPassword implements engine.ConsoleSignIn.
func (f *Fake) SignInPassword(ctx context.Context, env, name string) (api.SignInPassword, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, _, err := f.machine(env, name)
	if err != nil {
		return api.SignInPassword{}, err
	}
	v := f.signInView(env, e, name)
	if v != nil && v.State == api.SignInChanged {
		return api.SignInPassword{}, engine.ConflictCode(api.CodeNoSignIn, "the password of %s was changed in the machine; `wei password --reset` sets a new one", v.User)
	}
	if v == nil || !v.HasPassword {
		return api.SignInPassword{}, engine.ConflictCode(api.CodeNoSignIn, "machine %q has no password to give", name)
	}
	return api.SignInPassword{User: v.User, Password: f.signins[env+"/"+name].password, State: v.State}, nil
}

// ResetSignIn implements engine.ConsoleSignIn.
func (f *Fake) ResetSignIn(ctx context.Context, env, name string) (api.ConsoleSignIn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, fm, err := f.machine(env, name)
	if err != nil {
		return api.ConsoleSignIn{}, err
	}
	s := f.signins[env+"/"+name]
	if s == nil {
		return api.ConsoleSignIn{}, engine.ConflictCode(api.CodeNoSignIn, "machine %q is not a Windows machine", name)
	}
	if fm.state != api.StateRunning {
		return api.ConsoleSignIn{}, engine.Conflict("machine %q is not running", name)
	}
	s.password, _ = machinePassword()
	s.changed = false
	return *f.signInView(env, e, name), nil
}
