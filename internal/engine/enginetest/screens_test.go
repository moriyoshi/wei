package enginetest

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

func screenFake(t *testing.T) *Fake {
	t.Helper()
	f, mgr := newFake(t)
	ctx := context.Background()
	sp := spec(t, func(s *api.EnvironmentSpec) { s.Machines[1].Type = api.MachineVM })
	if _, err := f.PutEnvironment(ctx, "shop", sp); err != nil {
		t.Fatal(err)
	}
	op, err := f.Up(ctx, "shop", api.ProvisioningRequest{Provision: api.ProvisionNever, Parallel: true})
	if got := wait(t, mgr, op, err); got.Status != api.OpSucceeded {
		t.Fatalf("up: %s", got.Error)
	}
	return f
}

func halt(t *testing.T, f *Fake) {
	t.Helper()
	// The manager is the fake's own; find it through a fresh wait.
	op, err := f.Halt(context.Background(), "shop", api.StoppingRequest{Parallel: true})
	if err != nil {
		t.Fatal(err)
	}
	for range 5000 {
		if f.openMachineState("shop", "db") != api.StateRunning {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("halt %s did not finish", op.ID)
}

func (f *Fake) openMachineState(env, name string) api.MachineState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.envs[env].machines[name].state
}

func linkTo(t *testing.T, s engine.Screen, typ uint8) (net.Conn, <-chan error) {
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

func code(err error) string {
	var ee *engine.Error
	if errors.As(err, &ee) {
		return ee.Code
	}
	return ""
}

func TestFakeConsoleRules(t *testing.T) {
	f := screenFake(t)
	ctx := context.Background()
	infos, err := f.ScreenInfos(ctx, "shop", "db")
	if err != nil || !infos[0].Available || infos[0].Kind != api.ScreenConsole {
		t.Fatalf("%+v %v", infos, err)
	}
	web, _ := f.ScreenInfos(ctx, "shop", "web")
	if web[0].Available || !strings.Contains(web[0].Reason, "container") {
		t.Fatalf("%+v", web[0])
	}
	if _, err := f.OpenScreen(ctx, "shop", "web", api.ScreenRequest{Kind: api.ScreenConsole}); code(err) != api.CodeScreenUnavailable {
		t.Fatalf("%v", err)
	}

	first, err := f.OpenScreen(ctx, "shop", "db", api.ScreenRequest{Kind: api.ScreenConsole})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.OpenScreen(ctx, "shop", "db", api.ScreenRequest{Kind: api.ScreenConsole}); code(err) != api.CodeScreenInUse {
		t.Fatalf("a second session: %v", err)
	}
	c, e := linkTo(t, first, spice.ChannelMain)
	defer c.Close()
	second, err := f.OpenScreen(ctx, "shop", "db", api.ScreenRequest{Kind: api.ScreenConsole, TakeOver: true})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-first.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the first session was not ended")
	}
	if !strings.Contains(first.Reason(), "taken over") {
		t.Errorf("%q", first.Reason())
	}
	select {
	case <-e:
	case <-time.After(5 * time.Second):
		t.Fatal("the first session's channel did not end")
	}
	if f.OpenScreens() != 1 {
		t.Fatalf("%d", f.OpenScreens())
	}
	second.Close()
	until := time.Now().Add(5 * time.Second)
	for (f.OpenScreens() != 0 || f.ScreenChannels() != 0) && time.Now().Before(until) {
		time.Sleep(5 * time.Millisecond)
	}
	if f.OpenScreens() != 0 || f.ScreenChannels() != 0 {
		t.Fatalf("leaked: %d screens, %d channels", f.OpenScreens(), f.ScreenChannels())
	}
}

func TestFakeScreensEndWhenTheMachineStops(t *testing.T) {
	f := screenFake(t)
	ctx := context.Background()
	con, err := f.OpenScreen(ctx, "shop", "db", api.ScreenRequest{Kind: api.ScreenConsole})
	if err != nil {
		t.Fatal(err)
	}
	desk, err := f.OpenScreen(ctx, "shop", "web", api.ScreenRequest{Kind: api.ScreenDesktop, Width: 640, Height: 480})
	if err != nil {
		t.Fatal(err)
	}
	// A VM has no desktop, as in the real engine.
	if _, err := f.OpenScreen(ctx, "shop", "db", api.ScreenRequest{Kind: api.ScreenDesktop}); err == nil {
		t.Fatal("a desktop opened in a VM")
	}
	if infos, _ := f.ScreenInfos(ctx, "shop", "db"); infos[1].Available || infos[1].Windows {
		t.Fatalf("%+v", infos[1])
	}
	c, e := linkTo(t, con, spice.ChannelDisplay)
	defer c.Close()
	halt(t, f)
	for name, s := range map[string]engine.Screen{"console": con, "desktop": desk} {
		select {
		case <-s.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("the %s outlived its machine", name)
		}
	}
	select {
	case <-e:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel outlived its machine")
	}
	// The real engine's watcher says "the machine stopped" for both kinds;
	// "the desktop was stopped" is for somebody stopping the desktop.
	if con.Reason() != "the machine stopped" || desk.Reason() != "the machine stopped" {
		t.Fatalf("reasons %q and %q", con.Reason(), desk.Reason())
	}
	infos, _ := f.ScreenInfos(ctx, "shop", "db")
	if infos[0].Available || !strings.Contains(infos[0].Reason, "stopped") || infos[1].Available {
		t.Fatalf("%+v", infos)
	}
	if _, err := f.OpenScreen(ctx, "shop", "db", api.ScreenRequest{Kind: api.ScreenConsole}); code(err) != api.CodeScreenUnavailable {
		t.Fatalf("%v", err)
	}
}

func TestFakeDesktop(t *testing.T) {
	f := screenFake(t)
	ctx := context.Background()
	if err := f.LaunchDesktopApp(ctx, "shop", "web", api.DesktopLaunch{App: "foot"}); code(err) != api.CodeScreenUnavailable {
		t.Fatalf("launch before the desktop runs: %v", err)
	}
	s, err := f.OpenScreen(ctx, "shop", "web", api.ScreenRequest{Kind: api.ScreenDesktop, Width: 800, Height: 600, Keymap: "jp"})
	if err != nil {
		t.Fatal(err)
	}
	infos, _ := f.ScreenInfos(ctx, "shop", "web")
	d := infos[1]
	if d.Running == nil || !*d.Running || d.Size.Width != 800 || d.Keymap != "jp" {
		t.Fatalf("%+v", d)
	}
	c, e := linkTo(t, s, spice.ChannelMain)
	c.Close()
	<-e
	s.Close()
	if infos, _ := f.ScreenInfos(ctx, "shop", "web"); !*infos[1].Running {
		t.Fatal("the desktop stopped with its viewer")
	}
	apps, err := f.DesktopApps(ctx, "shop", "web")
	if err != nil || len(apps) == 0 {
		t.Fatalf("%v %v", apps, err)
	}
	if err := f.LaunchDesktopApp(ctx, "shop", "web", api.DesktopLaunch{App: "foot"}); err != nil {
		t.Fatal(err)
	}
	if err := f.LaunchDesktopApp(ctx, "shop", "web", api.DesktopLaunch{App: "nope"}); err == nil {
		t.Fatal("an unknown app was launched")
	}
	if got := f.LaunchedApps("shop", "web"); len(got) != 1 || got[0].App != "foot" {
		t.Fatalf("%v", got)
	}
	if err := f.StopDesktop(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if infos, _ := f.ScreenInfos(ctx, "shop", "web"); *infos[1].Running {
		t.Fatal("the desktop still runs")
	}
	if _, err := f.OpenScreen(ctx, "shop", "nope", api.ScreenRequest{Kind: api.ScreenDesktop}); !isKind(err, engine.KindNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestFakeDesktopKeymapChangesWhileItRuns(t *testing.T) {
	f := screenFake(t)
	ctx := context.Background()
	if _, err := f.SetDesktopKeymap(ctx, "shop", "web", "jp"); code(err) != api.CodeScreenUnavailable {
		t.Fatalf("no desktop yet: %v", err)
	}
	s, err := f.OpenScreen(ctx, "shop", "web", api.ScreenRequest{Kind: api.ScreenDesktop})
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.SetDesktopKeymap(ctx, "shop", "web", "jp")
	if err != nil || info.Keymap != "jp" || info.Kind != api.ScreenDesktop {
		t.Fatalf("%+v %v", info, err)
	}
	select {
	case <-s.Done():
		t.Fatal("the screen ended with the change")
	default:
	}
	if _, err := f.SetDesktopKeymap(ctx, "shop", "web", "dvorak"); err == nil {
		t.Fatal("an unknown keymap was taken")
	}
	if info.ProfileScript == "" {
		t.Fatal("an enabled desktop names its profile script")
	}
	if err := f.StopDesktop(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if s.Reason() != "the desktop was stopped" {
		t.Fatalf("%q", s.Reason())
	}
}
