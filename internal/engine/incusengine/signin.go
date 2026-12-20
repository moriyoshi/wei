package incusengine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

// The console's automatic sign-in of a Windows machine's user (api/signin.go, docs/windows.md).
//
// The password is made here, kept in a file of mode 0600 in the machine's directory of the state directory
// (next to its SSH key, and removed with it when the machine is destroyed) and handed to the guest agent in the
// body of one request. It is in no other place: the instance's configuration (readable by anyone who can use
// Incus) holds only the record of the state (api.ConsoleSignIn); no log line, step, note, error or event holds
// it, and what the guest says back is scrubbed of it before it is used.

const (
	signInFile = "console-password"
	// signInEarlier keeps the passwords the host set before the current one (newest first, three at most), so that a
	// disk restored from a snapshot is known for the host's own. Same directory, same mode, removed with it.
	signInEarlier = "console-password.earlier"
	signInKeep    = 3
	// signInNote starts the machine note that says why sign-in is not on, so that the next run replaces it.
	signInNote = "Console sign-in: "
	// signInProbe is how long the check for a signed-in console takes at most.
	signInProbe = 15 * time.Second
	// signInRestartWhy is said when the machine restarts so that the console signs in.
	signInRestartWhy = "Restarting so that the console signs in"
)

func (e *Engine) signInPath(instance string) string {
	return filepath.Join(keysDir(e.o.Store.Root()), instance, signInFile)
}

// readSignInPassword returns the kept password, or "".
func (e *Engine) readSignInPassword(instance string) string {
	e.keyMu.Lock()
	defer e.keyMu.Unlock()
	b, err := os.ReadFile(e.signInPath(instance))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (e *Engine) writeSignInPassword(instance, pw string) error {
	e.keyMu.Lock()
	defer e.keyMu.Unlock()
	path := e.signInPath(instance)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if b, err := os.ReadFile(path); err == nil {
		if old := strings.TrimSpace(string(b)); old != "" && old != pw {
			earlier := []string{old}
			for _, p := range e.readEarlierLocked(instance) {
				if p != old && p != pw && len(earlier) < signInKeep {
					earlier = append(earlier, p)
				}
			}
			if err := writeFile(filepath.Join(filepath.Dir(path), signInEarlier), []byte(strings.Join(earlier, "\n")+"\n"), 0o600); err != nil {
				return err
			}
		}
	}
	return writeFile(path, []byte(pw+"\n"), 0o600)
}

func (e *Engine) readEarlierLocked(instance string) []string {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(e.signInPath(instance)), signInEarlier))
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func (e *Engine) readEarlier(instance string) []string {
	e.keyMu.Lock()
	defer e.keyMu.Unlock()
	return e.readEarlierLocked(instance)
}

// forgetSignIn removes what the host keeps of the password and says in the instance that there is none.
func (e *Engine) forgetSignIn(instance string) {
	e.keyMu.Lock()
	defer e.keyMu.Unlock()
	d := filepath.Dir(e.signInPath(instance))
	_ = os.Remove(filepath.Join(d, signInFile))
	_ = os.Remove(filepath.Join(d, signInEarlier))
}

// scrub removes the passwords from text that came from the guest or from a system call before it is shown.
func scrub(s string, secrets ...string) string {
	for _, p := range secrets {
		if p != "" {
			s = strings.ReplaceAll(s, p, "***")
		}
	}
	return s
}

func specSignIn(spec api.MachineSpec) bool { return spec.AutoSignIn == nil || *spec.AutoSignIn }

func specUser(spec api.MachineSpec) string {
	if spec.SSH.User != "" {
		return spec.SSH.User
	}
	return api.DefaultSSHUser
}

// signInExchange does what the machine's setting says on the guest: sets the password and turns automatic sign-in
// on, turns it off, or finds that the password was changed. It never fails: what goes wrong is in the record. reset
// makes a new password and sets it whatever the user has now.
func (m *mc) signInExchange(ctx context.Context, a incus.Agent, user string, want, reset bool, old api.ConsoleSignIn) api.ConsoleSignIn {
	rec := api.ConsoleSignIn{User: user}
	stored := m.e.readSignInPassword(m.inst)
	unavailable := func(format string, args ...any) api.ConsoleSignIn {
		rec.State = api.SignInUnavailable
		rec.HasPassword = stored != "" && old.State != api.SignInChanged
		rec.Detail = fmt.Sprintf(format, args...)
		return rec
	}
	sa, ok := a.(incus.SignInAgent)
	if !ok {
		return unavailable("the agent of this machine can't set a password")
	}
	if !want {
		if old.State == api.SignInOn || old.State == api.SignInUnavailable {
			if _, err := sa.SetSignIn(ctx, agentapi.SignInRequest{Name: user, Enable: false}); err != nil {
				return unavailable("could not turn automatic sign-in off: %s", scrub(err.Error(), stored))
			}
		}
		rec.State = api.SignInOff
		rec.HasPassword = stored != "" && old.State != api.SignInChanged
		return rec
	}
	pw, fresh := stored, false
	if pw == "" || reset {
		var err error
		if pw, err = machine.NewWindowsPassword(user); err != nil {
			return unavailable("could not make a password: %v", err)
		}
		fresh = true
	}
	req := agentapi.SignInRequest{Name: user, Enable: true, Password: pw, Previous: stored, Reset: reset, Earlier: m.e.readEarlier(m.inst)}
	st, err := sa.SetSignIn(ctx, req)
	if err != nil {
		var re *host.RemoteError
		if errors.As(err, &re) && re.Status == 404 {
			return unavailable("%s", m.e.agentOldText(m.env, m.name, "the console sign-in"))
		}
		return unavailable("%s", scrub(err.Error(), pw, stored))
	}
	switch st.State {
	case agentapi.SignInOn:
		if fresh || stored != pw {
			if err := m.e.writeSignInPassword(m.inst, pw); err != nil {
				return unavailable("the password was set but could not be kept on the host: %v", err)
			}
		}
		rec.State, rec.HasPassword = api.SignInOn, true
	case agentapi.SignInChanged:
		rec.State = api.SignInChanged
		rec.Detail = "the password was changed in the machine, so it was not overwritten and automatic sign-in is off; " +
			"`wei password --reset` takes the account back"
		if stored == "" {
			rec.Detail = "the password of the account was not set by this program, so it was not overwritten and automatic sign-in is off; " +
				"`wei password --reset` takes the account back"
		}
	default:
		rec.State = api.SignInOff
		rec.HasPassword = stored != ""
	}
	return rec
}

// recordSignIn stores the state in the instance and the sentence of a state that needs one in the notes.
func (m *mc) recordSignIn(ctx context.Context, rec api.ConsoleSignIn) error {
	var notes []string
	if inst, _, err := m.current(ctx); err == nil && inst != nil {
		machine.Decode(inst.Config, machine.KeyNotes, &notes)
	}
	var kept []string
	for _, n := range notes {
		if !strings.HasPrefix(n, signInNote) {
			kept = append(kept, n)
		}
	}
	switch rec.State {
	case api.SignInChanged:
		kept = append(kept, signInNote+"off: "+rec.Detail)
	case api.SignInUnavailable:
		kept = append(kept, signInNote+"not set: "+rec.Detail)
	}
	return m.setKeys(ctx, map[string]string{machine.KeySignIn: machine.Encode(rec), machine.KeyNotes: encodeNotes(kept)})
}

// signInStep is what `up` does about the console's sign-in. It is for Windows machines; for another machine it
// refuses a setting that says anything about it. restart says that the machine has to start again for the
// console to sign in now (the first time, with nobody signed in).
func (m *mc) signInStep(ctx context.Context, a incus.Agent, spec api.MachineSpec, inst *iapi.InstanceFull) (restart bool, err error) {
	if m.traits(inst).OS != agentapi.OSWindows {
		if spec.AutoSignIn != nil {
			return false, errors.New("auto_sign_in: only a Windows machine (config.vm.guest = :windows) signs a user in on its console")
		}
		return false, nil
	}
	var old api.ConsoleSignIn
	machine.Decode(inst.Config, machine.KeySignIn, &old)
	want := specSignIn(spec)
	if want && old.State != api.SignInOn {
		m.step("Setting up automatic sign-in on the console")
	}
	rec := m.signInExchange(ctx, a, specUser(spec), want, false, old)
	if rec.State == api.SignInOn && old.State != api.SignInOn && m.consoleNeedsSignIn(ctx, a) {
		restart = true
	}
	if rec.State == api.SignInUnavailable || rec.State == api.SignInChanged {
		m.step("%s%s", signInNote, rec.Detail)
	}
	if err := m.recordSignIn(ctx, rec); err != nil {
		return false, err
	}
	return restart, nil
}

// consoleNeedsSignIn: nobody is signed in on the console now, so sign-in at boot shows only after a restart.
func (m *mc) consoleNeedsSignIn(ctx context.Context, a incus.Agent) bool {
	da, ok := a.(incus.DesktopAgent)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, signInProbe)
	defer cancel()
	_, err := da.DesktopWindows(ctx)
	var re *host.RemoteError
	return errors.Is(err, host.ErrNoSession) || (errors.As(err, &re) && re.Code == agentapi.CodeNoSession)
}

// SignInPassword implements engine.ConsoleSignIn.
func (e *Engine) SignInPassword(ctx context.Context, env, name string) (api.SignInPassword, error) {
	mv, err := e.machineRef(env, name)
	if err != nil {
		return api.SignInPassword{}, err
	}
	none := func(format string, args ...any) error { return engine.ConflictCode(api.CodeNoSignIn, format, args...) }
	if mv.SignIn == nil {
		return api.SignInPassword{}, none("machine %q has no console sign-in: it is not a Windows machine, or `up` has not set it up", name)
	}
	if mv.SignIn.State == api.SignInChanged {
		return api.SignInPassword{}, none("the password of %s in machine %q was changed in the machine, so the one kept here is not its password; `wei password --reset` sets a new one", mv.SignIn.User, name)
	}
	inst := e.instanceFor(env, name)
	if inst == nil {
		return api.SignInPassword{}, none("machine %q is not created", name)
	}
	pw := e.readSignInPassword(inst.Name)
	if pw == "" {
		return api.SignInPassword{}, none("no password is kept for %s in machine %q", mv.SignIn.User, name)
	}
	return api.SignInPassword{User: mv.SignIn.User, Password: pw, State: mv.SignIn.State}, nil
}

// ResetSignIn implements engine.ConsoleSignIn.
func (e *Engine) ResetSignIn(ctx context.Context, env, name string) (api.ConsoleSignIn, error) {
	mv, err := e.machineRef(env, name)
	if err != nil {
		return api.ConsoleSignIn{}, err
	}
	inst := e.instanceFor(env, name)
	if inst == nil || machine.TraitsOfConfig(inst.ExpandedConfig).OS != agentapi.OSWindows {
		return api.ConsoleSignIn{}, engine.ConflictCode(api.CodeNoSignIn, "machine %q is not a Windows machine", name)
	}
	if mv.State != api.StateRunning {
		return api.ConsoleSignIn{}, engine.Conflict("machine %q is not running", name)
	}
	if mv.Operation != "" {
		return api.ConsoleSignIn{}, engine.Conflict("machine %q is busy with an operation; try again when it ends", name)
	}
	m := e.newMC(env, name, nil, false)
	spec, _, err := m.spec()
	if err != nil {
		return api.ConsoleSignIn{}, engine.Conflict("%v", err)
	}
	a, _, err := e.o.Agents.Ensure(ctx, inst.Name)
	if err != nil {
		return api.ConsoleSignIn{}, engine.Conflict("the agent of machine %q can't be reached: %v", name, err)
	}
	var old api.ConsoleSignIn
	if mv.SignIn != nil {
		old = *mv.SignIn
	}
	rec := m.signInExchange(ctx, a, specUser(spec), true, true, old)
	if rec.State != api.SignInOn {
		return rec, engine.Conflict("could not take the account back: %s", rec.Detail)
	}
	if err := m.recordSignIn(ctx, rec); err != nil {
		return api.ConsoleSignIn{}, err
	}
	e.refresh(ctx, inst.Name)
	return rec, nil
}

// scrubSignIn is what packaging a Windows machine does about the console sign-in: a box must never carry a password
// the host made, nor a secret that signs a user in. With the machine halted it starts it, has the agent turn automatic
// sign-in off, delete the secret and give the account a new random password that nobody knows, halts it again and
// forgets the host's copy. Any failure fails the packaging: nothing is published with the password in it.
func (m *mc) scrubSignIn(ctx context.Context, inst *iapi.InstanceFull) error {
	if m.traits(inst).OS != agentapi.OSWindows {
		return nil
	}
	var rec api.ConsoleSignIn
	if !machine.Decode(inst.Config, machine.KeySignIn, &rec) && m.e.readSignInPassword(m.inst) == "" {
		return nil
	}
	spec, owner, err := m.spec()
	if err != nil {
		return fmt.Errorf("the machine has a console sign-in password and is not in the environment's spec, so it can't be started to remove it: %w", err)
	}
	m.step("Removing the console sign-in password from the machine, so that the box does not carry it")
	if err := m.startFromStopped(ctx, spec, owner); err != nil {
		return fmt.Errorf("start the machine to remove its sign-in password: %w", err)
	}
	a, err := m.waitAgent(ctx, m.bootLimit(spec, nil))
	if err != nil {
		return fmt.Errorf("reach the machine to remove its sign-in password: %w", err)
	}
	sa, ok := a.(incus.SignInAgent)
	if !ok {
		return errors.New("the agent in this machine can't remove the sign-in password, so the machine is not packaged: run `up` to upgrade the agent, then package again")
	}
	user := specUser(spec)
	if _, err := sa.SetSignIn(ctx, agentapi.SignInRequest{Name: user, Enable: false, Forget: true}); err != nil {
		return fmt.Errorf("remove the sign-in password from the machine (not packaged): %s", scrub(err.Error(), m.e.readSignInPassword(m.inst)))
	}
	if err := m.stop(ctx, false); err != nil {
		return err
	}
	m.e.forgetSignIn(m.inst)
	return m.recordSignIn(ctx, api.ConsoleSignIn{User: user, State: api.SignInOff})
}
