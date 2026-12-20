package incusengine

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/machine"
)

// Real passwords never appear in a test's output: a test asks the fake whether the guest has the password the host
// keeps (WindowsPasswordIs), and reads the host's file only to compare.

func (r *rig) keptPassword(env, name string) string {
	r.t.Helper()
	return r.eng.readSignInPassword(machine.InstanceName(env, name))
}

func upWin(r *rig, mut ...func(*api.MachineSpec)) api.Operation {
	r.t.Helper()
	windowsImage(r)
	r.put("shop", windowsSpec("win", mut...))
	return r.ok(r.eng.Up(context.Background(), "shop", upReq()))
}

func TestWindowsUpSetsAPasswordAndSignsTheUserIn(t *testing.T) {
	r := newRig(t)
	op := upWin(r)
	m := r.machine("shop", "win")
	pw := r.keptPassword("shop", "win")
	if pw == "" || !machine.WindowsPasswordOK(pw, "vagrant") || !r.world.WindowsPasswordIs(m.Instance, pw) {
		t.Fatal("the host does not keep the password the guest has")
	}
	user, on, ok := r.world.WindowsSignIn(m.Instance)
	if user != "vagrant" || !on || !ok {
		t.Fatalf("%v %v %v", user, on, ok)
	}
	if m.SignIn == nil || m.SignIn.State != api.SignInOn || !m.SignIn.HasPassword || m.SignIn.User != "vagrant" {
		t.Fatalf("%+v", m.SignIn)
	}
	fi, err := os.Stat(r.eng.signInPath(m.Instance))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	// The console had nobody signed in, so the machine restarted once to sign the user in.
	if s := r.steps(op.ID); !strings.Contains(s, "Restarting so that the console signs in") {
		t.Errorf("no restart:\n%s", s)
	}
	// Nowhere else.
	inst, _ := r.inc.Instance(m.Instance)
	for k, v := range inst.Config {
		if strings.Contains(v, pw) {
			t.Fatalf("the password is in %s", k)
		}
	}
	for _, s := range []string{r.steps(op.ID), r.output(op.ID, "")} {
		if strings.Contains(s, pw) {
			t.Fatal("the password is in the operation's output")
		}
	}
}

func TestUpAgainKeepsThePasswordAndDoesNotRestart(t *testing.T) {
	r := newRig(t)
	upWin(r)
	pw := r.keptPassword("shop", "win")
	op := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if r.keptPassword("shop", "win") != pw {
		t.Fatal("the password changed")
	}
	if s := r.steps(op.ID); strings.Contains(s, "Restarting") {
		t.Errorf("restarted:\n%s", s)
	}
}

func TestAPasswordChangedInTheMachineIsNotOverwritten(t *testing.T) {
	r := newRig(t)
	upWin(r)
	m := r.machine("shop", "win")
	pw := r.keptPassword("shop", "win")
	r.world.ChangeWindowsPassword(m.Instance, "changed-by-a-person-1A!")
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	m = r.machine("shop", "win")
	if m.SignIn == nil || m.SignIn.State != api.SignInChanged || m.SignIn.HasPassword {
		t.Fatalf("%+v", m.SignIn)
	}
	if !r.world.WindowsPasswordIs(m.Instance, "changed-by-a-person-1A!") {
		t.Fatal("the person's password was overwritten")
	}
	if _, on, _ := r.world.WindowsSignIn(m.Instance); on {
		t.Fatal("sign-in stayed on with a secret that no longer fits")
	}
	found := false
	for _, n := range m.Notes {
		found = found || (strings.HasPrefix(n, "Console sign-in: off:") && strings.Contains(n, "changed in the machine") && strings.Contains(n, "password --reset"))
		if strings.Contains(n, pw) {
			t.Fatal("password in a note")
		}
	}
	if !found {
		t.Fatalf("no note: %v", m.Notes)
	}
	// What is kept is not the account's password, so it is not given out.
	if _, err := r.eng.SignInPassword(context.Background(), "shop", "win"); err == nil {
		t.Fatal("gave out a password that is not the account's")
	}
	// Take it back.
	rec, err := r.eng.ResetSignIn(context.Background(), "shop", "win")
	if err != nil || rec.State != api.SignInOn {
		t.Fatalf("%+v %v", rec, err)
	}
	npw := r.keptPassword("shop", "win")
	if npw == pw || !r.world.WindowsPasswordIs(m.Instance, npw) {
		t.Fatal("not a new password, or not the account's")
	}
	m = r.machine("shop", "win")
	for _, n := range m.Notes {
		if strings.HasPrefix(n, "Console sign-in") {
			t.Fatalf("the note stayed: %s", n)
		}
	}
	got, err := r.eng.SignInPassword(context.Background(), "shop", "win")
	if err != nil || got.Password != npw || got.User != "vagrant" {
		t.Fatalf("%v", err)
	}
}

func TestAutoSignInCanBeTurnedOffAndOn(t *testing.T) {
	r := newRig(t)
	off := false
	upWin(r, func(m *api.MachineSpec) { m.AutoSignIn = &off })
	m := r.machine("shop", "win")
	if m.SignIn == nil || m.SignIn.State != api.SignInOff || m.SignIn.HasPassword || r.keptPassword("shop", "win") != "" {
		t.Fatalf("%+v", m.SignIn)
	}
	if _, on, _ := r.world.WindowsSignIn(m.Instance); on {
		t.Fatal("on")
	}
	// Turn it on: a password is made. Turn it off again: the secret goes, the password stays.
	r.put("shop", windowsSpec("win"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if m = r.machine("shop", "win"); m.SignIn.State != api.SignInOn {
		t.Fatalf("%+v", m.SignIn)
	}
	pw := r.keptPassword("shop", "win")
	r.put("shop", windowsSpec("win", func(m *api.MachineSpec) { m.AutoSignIn = &off }))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	m = r.machine("shop", "win")
	if m.SignIn.State != api.SignInOff || !m.SignIn.HasPassword || r.keptPassword("shop", "win") != pw || !r.world.WindowsPasswordIs(m.Instance, pw) {
		t.Fatalf("%+v", m.SignIn)
	}
	if _, on, _ := r.world.WindowsSignIn(m.Instance); on {
		t.Fatal("still on")
	}
}

func TestDestroyForgetsThePassword(t *testing.T) {
	r := newRig(t)
	upWin(r)
	m := r.machine("shop", "win")
	r.ok(r.eng.Destroy(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	if _, err := os.Stat(r.eng.signInPath(m.Instance)); !os.IsNotExist(err) {
		t.Fatalf("the file stays: %v", err)
	}
}

func TestOnlyAWindowsMachineMaySayAutoSignIn(t *testing.T) {
	r := newRig(t)
	on := true
	r.put("shop", vmSpec("vm", func(m *api.MachineSpec) { m.AutoSignIn = &on }))
	op, err := r.eng.Up(context.Background(), "shop", upReq())
	op = r.wait(op, err)
	if op.Status == api.OpSucceeded || !strings.Contains(op.Error, "auto_sign_in") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	// A Linux machine without the setting has no sign-in at all, and no password to give.
	r.put("shop", vmSpec("vm"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if m := r.machine("shop", "vm"); m.SignIn != nil {
		t.Fatalf("%+v", m.SignIn)
	}
	if _, err := r.eng.SignInPassword(context.Background(), "shop", "vm"); err == nil {
		t.Fatal("a password for a Linux machine")
	}
}

// A snapshot taken before the first password (or before a reset) brings back a disk that the host's copy does not
// fit: the host's own earlier password or the account's first random one is set again; a person's is left alone.
func TestRestoredDiskGetsTheHostsPasswordAgain(t *testing.T) {
	r := newRig(t)
	upWin(r)
	m := r.machine("shop", "win")
	first := r.keptPassword("shop", "win")
	ctx := context.Background()

	// A reset after the snapshot, then a restore of the disk that had the first one.
	if _, err := r.eng.ResetSignIn(ctx, "shop", "win"); err != nil {
		t.Fatal(err)
	}
	second := r.keptPassword("shop", "win")
	r.world.RestoreWindowsDisk(m.Instance, first, false)
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if got := r.machine("shop", "win"); got.SignIn.State != api.SignInOn || r.keptPassword("shop", "win") != second || !r.world.WindowsPasswordIs(m.Instance, second) {
		t.Fatalf("an earlier password of the host was not set again: %+v", got.SignIn)
	}
	if _, on, ok := r.world.WindowsSignIn(m.Instance); !on || !ok {
		t.Fatal("sign-in not fixed")
	}

	// A snapshot from before any password: the account has the agent's random one and no sign-in.
	r.world.RestoreWindowsDisk(m.Instance, "random-nobody-knows", true)
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if got := r.machine("shop", "win"); got.SignIn.State != api.SignInOn || !r.world.WindowsPasswordIs(m.Instance, second) {
		t.Fatalf("%+v", got.SignIn)
	}

	// A snapshot from after a person changed the password: left alone.
	r.world.RestoreWindowsDisk(m.Instance, "a-persons-own-1A!", false)
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	got := r.machine("shop", "win")
	if got.SignIn.State != api.SignInChanged || !r.world.WindowsPasswordIs(m.Instance, "a-persons-own-1A!") {
		t.Fatalf("%+v", got.SignIn)
	}
}

// A box made from a Windows machine carries no password of the host's and no sign-in; the packaging fails rather than
// publish it otherwise.
func TestPackageRemovesTheSignInPassword(t *testing.T) {
	r := newRig(t)
	upWin(r)
	m := r.machine("shop", "win")
	pw := r.keptPassword("shop", "win")
	ctx := context.Background()
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{}))
	op := r.ok(r.eng.Package(ctx, "shop", "win", api.PackageRequest{Box: "mine/win"}))
	if s := r.steps(op.ID); !strings.Contains(s, "Removing the console sign-in password") || strings.Contains(s, pw) {
		t.Fatalf("steps:\n%s", s)
	}
	if !r.world.WindowsPasswordForgotten(m.Instance) || r.world.WindowsPasswordIs(m.Instance, pw) {
		t.Fatal("the machine, and so the box, still has the password")
	}
	if r.keptPassword("shop", "win") != "" {
		t.Fatal("the host still keeps it")
	}
	got := r.machine("shop", "win")
	if got.State != api.StatePoweroff || got.SignIn == nil || got.SignIn.State != api.SignInOff || got.SignIn.HasPassword {
		t.Fatalf("%s %+v", got.State, got.SignIn)
	}
	// The next `up` makes a new one.
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if np := r.keptPassword("shop", "win"); np == "" || np == pw || r.machine("shop", "win").SignIn.State != api.SignInOn {
		t.Fatal("no new password after the box was made")
	}
}
