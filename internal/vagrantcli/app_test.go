package vagrantcli

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func valkeyMachine(databases string) vagrantfile.Machine {
	m := machine("cache")
	m.Box = "wei/valkey"
	m.Parameters = []vagrantfile.Parameter{param("databases", databases)}
	return m
}

type appFake interface {
	SimulateAppRestart(env, machine string) error
}

// A changed `restart` answer: `up` without a terminal applies it and exits 0 saying "restart pending" (it never restarts unasked); `status`
// and `app status` say so; `app restart` restarts and clears it.
func TestAChangedRestartAnswerLeavesTheApplicationPendingWithoutATerminal(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{valkeyMachine("16")}})
	p.must("up")
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{valkeyMachine("32")}}
	up := p.must("up")
	all := up.out + up.errOut
	contains(t, "up", all, "Hook configure", "Restart pending", "databases", "app restart cache")
	lacks(t, "up", all, "Restart the application on")
	contains(t, "status", p.must("status").out, "restart pending", "databases")
	contains(t, "app status", p.must("app", "status").out, "restart pending for databases")
	contains(t, "app", p.must("app").out, "restart pending for databases")
	contains(t, "mr", p.must("status", "--machine-readable").out, "restart-pending")
	res := p.must("app", "restart", "cache")
	contains(t, "restart", res.out+res.errOut, "Restarting the application")
	contains(t, "app status", p.must("app", "status").out, "up to date")
	lacks(t, "status", p.must("status").out, "restart pending")
}

// On a terminal `up` asks "Restart the application on M now? [y/N]": yes restarts, anything else leaves it pending; --restart-app does not ask,
// and --no-restart-app neither asks nor restarts.
func TestUpAsksBeforeItRestartsTheApplicationOnATerminal(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{valkeyMachine("16")}})
	p.must("up")

	change := func(v string) { p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{valkeyMachine(v)}} }
	change("20")
	p.tty, p.stdin = true, "n\n"
	up := p.must("up")
	contains(t, "up", up.out+up.errOut, "Restart the application on cache now? [y/N]", "Restart pending")
	contains(t, "status", p.must("app", "status").out, "restart pending")

	// The same Vagrantfile again: nothing changed, the application still waits, and the question comes again; yes restarts.
	p.stdin = "yes\n"
	up = p.must("up")
	contains(t, "up", up.out+up.errOut, "Restart the application on cache now? [y/N]", "Restarting the application")
	contains(t, "app status", p.must("app", "status").out, "up to date")

	// --restart-app: no question.
	change("24")
	p.stdin = ""
	up = p.must("up", "--restart-app")
	lacks(t, "up", up.out+up.errOut, "Restart the application on")
	contains(t, "app status", p.must("app", "status").out, "up to date")

	// --no-restart-app: no question and no restart, on a terminal too.
	change("28")
	p.stdin = "y\n"
	up = p.must("up", "--no-restart-app")
	lacks(t, "up", up.out+up.errOut, "Restart the application on")
	contains(t, "up", up.out+up.errOut, "Restart pending")
	contains(t, "app status", p.must("app", "status").out, "restart pending")

	// A manual restart in the machine clears it, and `up` has nothing to say.
	f := r.d.Fake().(appFake)
	if err := f.SimulateAppRestart(envNameOf(t, p), "cache"); err != nil {
		t.Fatal(err)
	}
	up = p.must("up")
	lacks(t, "up", up.out+up.errOut, "Restart pending")
	if strings.Contains(p.must("app", "status").out, "restart pending") {
		t.Error("a manual restart did not clear it")
	}
}

// A halted machine applies its configure step and restarts at the next `up` without a question.
func TestAHaltedMachineIsRestartedWithItsNewAnswerAtUp(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{valkeyMachine("16")}})
	p.must("up")
	p.must("halt")
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{valkeyMachine("40")}}
	p.tty, p.stdin = true, ""
	up := p.must("up")
	all := up.out + up.errOut
	contains(t, "up", all, "Hook configure", "Restarting the application")
	lacks(t, "up", all, "Restart the application on", "Restart pending")
}

// `app restart` of a machine that is not running or has no application says so naming what is wrong, and `--restart-app` is not for `reload`.
func TestAppRestartRefusalsNameTheProblem(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{valkeyMachine("16"), machine("plain")}})
	p.must("up")
	bad := p.do("app", "restart", "plain")
	if bad.code == 0 {
		t.Fatal("a machine without an application was restarted")
	}
	contains(t, "refusal", bad.out+bad.errOut, "nothing to restart")
	p.must("halt", "cache")
	bad = p.do("app", "restart", "cache")
	if bad.code == 0 {
		t.Fatal("a halted machine was restarted")
	}
	contains(t, "refusal", bad.out+bad.errOut, "not running")
}
