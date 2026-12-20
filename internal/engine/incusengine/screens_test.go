package incusengine

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// vmRig has a running VM "vm" and a running container "web" in "shop".
func vmRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.put("shop", vmSpec("vm"), machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	return r
}

func openConsole(r *rig, takeOver bool) (engine.Screen, error) {
	return r.eng.OpenScreen(context.Background(), "shop", "vm", api.ScreenRequest{Kind: api.ScreenConsole, TakeOver: takeOver})
}

// link speaks the SPICE link to one channel of a screen and returns the
// connection once the server has answered, and a function that waits for the
// screen's side to end.
func link(t *testing.T, s engine.Screen, typ uint8) (net.Conn, <-chan error) {
	t.Helper()
	a, b := net.Pipe()
	errc := make(chan error, 1)
	go func() { errc <- s.Channel(context.Background(), b) }()
	_ = a.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := a.Write(spice.LinkMess{ChannelType: typ}.Encode()); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 4)
	if _, err := a.Read(reply); err != nil || !bytes.Equal(reply, []byte("REDQ")) {
		t.Fatalf("link reply %q: %v", reply, err)
	}
	return a, errc
}

func asEngineError(t *testing.T, err error) *engine.Error {
	t.Helper()
	var ee *engine.Error
	if !errors.As(err, &ee) {
		t.Fatalf("want an engine error, got %T %v", err, err)
	}
	return ee
}

func TestScreenInfosSayWhyNot(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	infos, err := r.eng.ScreenInfos(ctx, "shop", "vm")
	if err != nil || len(infos) != 2 || infos[0].Kind != api.ScreenConsole || !infos[0].Available {
		t.Fatalf("%v %v", infos, err)
	}
	web, _ := r.eng.ScreenInfos(ctx, "shop", "web")
	if web[0].Available || !strings.Contains(web[0].Reason, "container") {
		t.Fatalf("a container's console: %+v", web[0])
	}
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	infos, _ = r.eng.ScreenInfos(ctx, "shop", "vm")
	if infos[0].Available || !strings.Contains(infos[0].Reason, "stopped") {
		t.Fatalf("a stopped VM's console: %+v", infos[0])
	}
	if _, err := r.eng.ScreenInfos(ctx, "shop", "nope"); asEngineError(t, err).Kind != engine.KindNotFound {
		t.Fatalf("%v", err)
	}
	// Opening it says the same, as a 409 with the code.
	_, err = openConsole(r, false)
	if ee := asEngineError(t, err); ee.Kind != engine.KindConflict || ee.Code != api.CodeScreenUnavailable || !strings.Contains(ee.Message, "stopped") {
		t.Fatalf("%+v", ee)
	}
	if r.inc.ConsolesOpened() != 0 {
		t.Fatal("Incus was asked for a console of a stopped machine")
	}
}

func TestConsoleOfAContainerIsRefusedBeforeIncusIsAsked(t *testing.T) {
	r := vmRig(t)
	_, err := r.eng.OpenScreen(context.Background(), "shop", "web", api.ScreenRequest{Kind: api.ScreenConsole})
	if ee := asEngineError(t, err); ee.Code != api.CodeScreenUnavailable || !strings.Contains(ee.Message, "container") {
		t.Fatalf("%+v", ee)
	}
	if r.inc.ConsolesOpened() != 0 {
		t.Fatal("Incus was asked")
	}
}

func TestConsoleChannelsAndCleanUp(t *testing.T) {
	r := vmRig(t)
	s, err := openConsole(r, false)
	if err != nil {
		t.Fatal(err)
	}
	if s.Kind() != api.ScreenConsole || s.Password() != "" {
		t.Fatalf("%v %q", s.Kind(), s.Password())
	}
	var conns []net.Conn
	var ends []<-chan error
	for _, typ := range []uint8{spice.ChannelMain, spice.ChannelDisplay, spice.ChannelInputs, spice.ChannelCursor} {
		c, e := link(t, s, typ)
		conns, ends = append(conns, c), append(ends, e)
	}
	if r.inc.OpenConsoles() != 1 || r.inc.ConsoleChannels() != 4 {
		t.Fatalf("consoles %d channels %d", r.inc.OpenConsoles(), r.inc.ConsoleChannels())
	}
	s.Close()
	for i, e := range ends {
		select {
		case <-e:
		case <-time.After(5 * time.Second):
			t.Fatalf("channel %d did not end when the screen was closed", i)
		}
		conns[i].Close()
	}
	until(t, "Incus to have no console left", func() bool { return r.inc.OpenConsoles() == 0 && r.inc.ConsoleChannels() == 0 })
	// Closing again is harmless.
	s.Close()
}

func TestConsoleInUseIsAnotherSessionAndTakeOverForcesIt(t *testing.T) {
	r := vmRig(t)
	first, err := openConsole(r, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = openConsole(r, false)
	ee := asEngineError(t, err)
	if ee.Kind != engine.KindConflict || ee.Code != api.CodeScreenInUse {
		t.Fatalf("%+v", ee)
	}
	if !strings.Contains(ee.Message, "Take it over") {
		t.Errorf("the message should say what to do: %q", ee.Message)
	}
	if r.inc.OpenConsoles() != 1 {
		t.Fatalf("a refused console left %d open", r.inc.OpenConsoles())
	}

	second, err := openConsole(r, true)
	if err != nil {
		t.Fatalf("take over: %v", err)
	}
	select {
	case <-first.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the taken-over screen was not told")
	}
	if !strings.Contains(first.Reason(), "taken") && !strings.Contains(first.Reason(), "another viewer") {
		t.Errorf("reason: %q", first.Reason())
	}
	// The old screen's close must not end the new console.
	first.Close()
	if r.inc.OpenConsoles() != 1 {
		t.Fatalf("%d consoles after the old one closed", r.inc.OpenConsoles())
	}
	c, e := link(t, second, spice.ChannelMain)
	c.Close()
	<-e
	second.Close()
	until(t, "no console left", func() bool { return r.inc.OpenConsoles() == 0 })
}

func TestConsoleEndsWhenTheMachineStops(t *testing.T) {
	r := vmRig(t)
	s, err := openConsole(r, false)
	if err != nil {
		t.Fatal(err)
	}
	c, e := link(t, s, spice.ChannelMain)
	defer c.Close()
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the screen outlived its machine")
	}
	select {
	case <-e:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel outlived its machine")
	}
	if s.Reason() == "" {
		t.Error("no reason given")
	}
	if r.inc.OpenConsoles() != 0 {
		t.Fatal("Incus's console remains")
	}
}

func TestConsoleRefusalsFromIncusAreExplained(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		code string
		want string
	}{
		"no SPICE":    {incus.Errorf(400, "SPICE is not supported by the host"), api.CodeScreenUnavailable, "QEMU has no SPICE"},
		"restricted":  {incus.Errorf(403, "Forbidden: restricted.virtual-machines.lowlevel is not allowed by project %q", "p"), api.CodeScreenUnavailable, "restricted.virtual-machines.lowlevel"},
		"not running": {incus.Errorf(400, "Instance is not running"), api.CodeScreenUnavailable, "not running"},
		"in use":      {incus.Errorf(500, "This console is already connected. Force is required to take it over."), api.CodeScreenInUse, "Take it over"},
	} {
		t.Run(name, func(t *testing.T) {
			r := vmRig(t)
			r.inc.FailNext("OpenVGAConsole", "", c.err, 1)
			_, err := openConsole(r, false)
			ee := asEngineError(t, err)
			if ee.Kind != engine.KindConflict || ee.Code != c.code || !strings.Contains(ee.Message, c.want) {
				t.Fatalf("%+v", ee)
			}
		})
	}
}

func TestConsoleWhenIncusIsDown(t *testing.T) {
	r := vmRig(t)
	r.inc.SetDown("incusd is not running")
	_, err := openConsole(r, false)
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("%v", err)
	}
	if ee := (*engine.Error)(nil); errors.As(err, &ee) && ee.Code != "" {
		t.Fatalf("an outage is not a screen error: %+v", ee)
	}
}

func TestShuttingDownClosesConsoles(t *testing.T) {
	r := vmRig(t)
	s, err := openConsole(r, false)
	if err != nil {
		t.Fatal(err)
	}
	c, e := link(t, s, spice.ChannelMain)
	defer c.Close()
	r.stop()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the screen outlived the engine")
	}
	<-e
	until(t, "no console left", func() bool { return r.inc.OpenConsoles() == 0 })
}

// A virtual machine's screen is its console: no VM, Linux or Windows, lists a
// desktop it can open, and asking for one is refused before the agent is asked.
func TestAVirtualMachineHasNoDesktop(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	check := func(env, name string) {
		t.Helper()
		infos, err := r.eng.ScreenInfos(ctx, env, name)
		if err != nil || len(infos) != 2 || infos[1].Kind != api.ScreenDesktop {
			t.Fatalf("%v %v", infos, err)
		}
		if d := infos[1]; d.Available || d.Windows || d.Running != nil || d.Enabled != nil || !strings.Contains(d.Reason, "console") {
			t.Fatalf("the desktop of a VM: %+v", d)
		}
		for _, req := range []api.ScreenRequest{{Kind: api.ScreenDesktop}, {Kind: api.ScreenDesktop, Width: 800, Height: 600, TakeOver: true}} {
			_, err := r.eng.OpenScreen(ctx, env, name, req)
			if ee := asEngineError(t, err); ee.Kind != engine.KindConflict || ee.Code != api.CodeScreenUnavailable || !strings.Contains(ee.Message, "console") {
				t.Fatalf("%+v", ee)
			}
		}
		if _, err := r.eng.InstallDesktopDeps(ctx, env, name); asEngineError(t, err).Code != api.CodeScreenUnavailable {
			t.Fatalf("%v", err)
		}
		if _, err := r.eng.SetDesktopKeymap(ctx, env, name, "us"); asEngineError(t, err).Code != api.CodeScreenUnavailable {
			t.Fatalf("%v", err)
		}
	}
	check("shop", "vm")
	if r.world.Desktops() != 0 {
		t.Fatal("a desktop was started in a VM")
	}
	// A container's is as it was.
	infos, _ := r.eng.ScreenInfos(ctx, "shop", "web")
	if !infos[1].Available {
		t.Fatalf("%+v", infos[1])
	}
	// So is a Windows machine's: its console stays the way to its applications.
	w, _ := windowsConsoleRig(t)
	infos, _ = w.eng.ScreenInfos(ctx, "shop", "win")
	if infos[1].Available || !strings.Contains(infos[1].Reason, "console") {
		t.Fatalf("%+v", infos[1])
	}
	if _, err := openDesktop2(w, "win"); asEngineError(t, err).Code != api.CodeScreenUnavailable {
		t.Fatalf("%v", err)
	}
	if o, err := windowsOpen(w, agentapi.DesktopOpen{App: "foot", WaitMS: 100}); err != nil || o == nil {
		t.Fatalf("the console of a Windows machine must still start applications: %v", err)
	}
}
