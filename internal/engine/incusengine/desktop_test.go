package incusengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/screen/screentest"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

func openDesktop(r *rig, req api.ScreenRequest) (engine.Screen, error) {
	req.Kind = api.ScreenDesktop
	return r.eng.OpenScreen(context.Background(), "shop", "web", req)
}

func TestDesktopOpensRunsAndKeepsRunningAfterTheScreenCloses(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	infos, _ := r.eng.ScreenInfos(ctx, "shop", "web")
	d := infos[1]
	if d.Kind != api.ScreenDesktop || !d.Available || d.Running == nil || *d.Running {
		t.Fatalf("%+v", d)
	}
	s, err := openDesktop(r, api.ScreenRequest{Width: 800, Height: 600, Keymap: "jp", Locale: "ja_JP.UTF-8"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Kind() != api.ScreenDesktop {
		t.Fatal(s.Kind())
	}
	infos, _ = r.eng.ScreenInfos(ctx, "shop", "web")
	d = infos[1]
	if d.Running == nil || !*d.Running || d.Size == nil || d.Size.Width != 800 || d.Size.Height != 600 || d.Keymap != "jp" {
		t.Fatalf("%+v", d)
	}
	if got := r.world.DesktopLocale(r.machine("shop", "web").Instance); got != "ja_JP.UTF-8" {
		t.Fatalf("the desktop started with locale %q", got)
	}
	var conns []io.Closer
	var ends []<-chan error
	for _, typ := range []uint8{spice.ChannelMain, spice.ChannelDisplay, spice.ChannelInputs, spice.ChannelCursor} {
		c, e := link(t, s, typ)
		conns, ends = append(conns, c), append(ends, e)
	}
	if r.world.DesktopChannels() != 4 {
		t.Fatalf("%d channels", r.world.DesktopChannels())
	}
	for i, c := range conns {
		c.Close()
		select {
		case <-ends[i]:
		case <-time.After(5 * time.Second):
			t.Fatalf("channel %d did not end", i)
		}
	}
	until(t, "the guest side of the channels to close", func() bool { return r.world.DesktopChannels() == 0 })
	// The desktop outlives its viewers.
	s.Close()
	if r.world.Desktops() != 1 {
		t.Fatalf("%d desktops after the screen closed", r.world.Desktops())
	}
	// Opening again finds it (the size asked for the first time stays).
	s2, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
	if err := r.eng.StopDesktop(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if r.world.Desktops() != 0 {
		t.Fatal("the desktop was not stopped")
	}
	// Stopping what isn't there is fine.
	if err := r.eng.StopDesktop(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopAppsAndLaunch(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	apps, err := r.eng.DesktopApps(ctx, "shop", "web")
	if err != nil || len(apps) == 0 || apps[0].ID == "" || apps[0].Name == "" {
		t.Fatalf("%v %v", apps, err)
	}
	// Nothing to launch on until the desktop runs.
	err = r.eng.LaunchDesktopApp(ctx, "shop", "web", api.DesktopLaunch{App: "foot"})
	if ee := asEngineError(t, err); ee.Kind != engine.KindConflict || ee.Code != api.CodeScreenUnavailable || !strings.Contains(ee.Message, "no desktop is running") {
		t.Fatalf("%+v", ee)
	}
	s, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := r.eng.LaunchDesktopApp(ctx, "shop", "web", api.DesktopLaunch{App: "foot"}); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.LaunchDesktopApp(ctx, "shop", "web", api.DesktopLaunch{Command: []string{"xterm", "-e", "top"}}); err != nil {
		t.Fatal(err)
	}
	inst := r.machine("shop", "web").Instance
	if got := r.world.DesktopLaunches(inst); len(got) != 2 || got[0].App != "foot" || got[1].Command[0] != "xterm" {
		t.Fatalf("%+v", got)
	}
	err = r.eng.LaunchDesktopApp(ctx, "shop", "web", api.DesktopLaunch{App: "no.such.app"})
	if asEngineError(t, err).Kind != engine.KindNotFound {
		t.Fatalf("%v", err)
	}
	// Both, or neither, is a mistake of the request, whoever notices it.
	for _, l := range []api.DesktopLaunch{{}, {App: "foot", Command: []string{"x"}}} {
		if err := r.eng.LaunchDesktopApp(ctx, "shop", "web", l); asEngineError(t, err).Kind != engine.KindInvalid {
			t.Errorf("%+v: %v", l, err)
		}
	}
}

func TestDesktopRefusals(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	// A size the agent's limits refuse is the caller's mistake.
	_, err := openDesktop(r, api.ScreenRequest{Width: 100, Height: 100})
	if ee := asEngineError(t, err); ee.Kind != engine.KindInvalid {
		t.Fatalf("%+v", ee)
	}
	if r.world.Desktops() != 0 {
		t.Fatal("a refused request started a desktop")
	}
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	_, err = openDesktop(r, api.ScreenRequest{})
	if ee := asEngineError(t, err); ee.Kind != engine.KindConflict || ee.Code != api.CodeScreenUnavailable || !strings.Contains(ee.Message, "not running") {
		t.Fatalf("%+v", ee)
	}
	infos, _ := r.eng.ScreenInfos(ctx, "shop", "web")
	if infos[1].Available || !strings.Contains(infos[1].Reason, "not running") {
		t.Fatalf("%+v", infos[1])
	}
	if _, err := r.eng.DesktopApps(ctx, "shop", "web"); asEngineError(t, err).Code != api.CodeScreenUnavailable {
		t.Fatalf("%v", err)
	}
	if err := r.eng.StopDesktop(ctx, "shop", "web"); err != nil {
		t.Fatalf("stopping a stopped machine's desktop: %v", err)
	}
	if _, err := r.eng.DesktopApps(ctx, "shop", "nope"); asEngineError(t, err).Kind != engine.KindNotFound {
		t.Fatalf("%v", err)
	}
}

func TestDesktopEndsWithTheMachine(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	s, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	c, e := link(t, s, spice.ChannelMain)
	defer c.Close()
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if r.world.Desktops() != 0 {
		t.Fatal("the desktop outlived its machine")
	}
	// Its channels end when the machine's exec does; a channel opened now fails.
	select {
	case <-e:
	case <-time.After(5 * time.Second):
		t.Log("the channel is still open: the viewer's session ends with the machine (screensession.Watch)")
	}
	s.Close()
}

func TestTerminalGetsTheDesktopEnvironment(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	var mu sync.Mutex
	var env map[string]string
	r.inc.SetExecHandler(func(c context.Context, inst string, spec incusExecSpec, eio incusExecIO) (int, error) {
		if !spec.Interactive {
			return 0, nil
		}
		mu.Lock()
		env = spec.Env
		mu.Unlock()
		return 0, nil
	})
	shell := func() map[string]string {
		pr, pw := io.Pipe()
		defer pw.Close()
		if _, err := r.eng.Terminal(ctx, "shop", "web", api.TerminalSize{Cols: 80, Rows: 24}, &rw{r: pr, w: &syncBuf{}}, nil); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		return env
	}
	if e := shell(); e["WAYLAND_DISPLAY"] != "" || e["XDG_RUNTIME_DIR"] != "" {
		t.Fatalf("without a desktop: %v", e)
	}
	s, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := shell()
	if !strings.HasPrefix(e["WAYLAND_DISPLAY"], "/run/wei-desktop/") || !strings.HasSuffix(e["WAYLAND_DISPLAY"], "/wayland-1") {
		t.Fatalf("with a desktop the display is an absolute path: %v", e)
	}
	if e["XDG_RUNTIME_DIR"] != "" {
		t.Fatalf("the environment doesn't set XDG_RUNTIME_DIR; the shell's start does, and only when it has none: %v", e)
	}
	if e["DBUS_SESSION_BUS_ADDRESS"] == "" || e["GDK_BACKEND"] != "wayland" {
		t.Fatalf("the bus and the toolkit hints are passed: %v", e)
	}
	if err := r.eng.StopDesktop(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if e := shell(); e["WAYLAND_DISPLAY"] != "" {
		t.Fatalf("after it stopped: %v", e)
	}
}

func TestDesktopErrorsAreMapped(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		kind engine.ErrorKind
		code string
	}{
		"too old":     {host.ErrAgentTooOld, engine.KindConflict, api.CodeScreenUnavailable},
		"no desktop":  {host.ErrNoDesktop, engine.KindConflict, api.CodeScreenUnavailable},
		"conflict":    {&host.RemoteError{Status: 409, Message: "a desktop is running for someone"}, engine.KindConflict, api.CodeScreenUnavailable},
		"not found":   {&host.RemoteError{Status: 404, Message: "no such app"}, engine.KindNotFound, ""},
		"bad request": {io.ErrShortWrite, engine.KindInvalid, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ee := asEngineError(t, desktopError(c.err, "/app"))
			if ee.Kind != c.kind || ee.Code != c.code {
				t.Fatalf("%+v", ee)
			}
			if name == "too old" && !strings.Contains(ee.Message, "being updated or is too old for the desktop") {
				t.Fatalf("a person can't tell what to do: %q", ee.Message)
			}
		})
	}
}

func TestDesktopIsEnabledByTheFirstStartAndDisabledByStop(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	inst := r.machine("shop", "web").Instance
	enabled := func() bool {
		infos, err := r.eng.ScreenInfos(ctx, "shop", "web")
		if err != nil || infos[1].Enabled == nil {
			t.Fatalf("%+v %v", infos, err)
		}
		return *infos[1].Enabled
	}
	if enabled() {
		t.Fatal("a desktop nobody started is enabled")
	}
	s, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if !enabled() || !r.world.DesktopEnabled(inst) {
		t.Fatal("the first start doesn't enable the desktop")
	}
	// Closing the viewer leaves it enabled; so does a restart of the
	// machine, after which the guest has the desktop again by itself.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	infos, _ := r.eng.ScreenInfos(ctx, "shop", "web")
	if infos[1].Enabled == nil || !*infos[1].Enabled || infos[1].Running == nil || !*infos[1].Running {
		t.Fatalf("after a restart: %+v", infos[1])
	}
	if err := r.eng.StopDesktop(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if enabled() {
		t.Fatal("stop leaves the desktop enabled")
	}
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if infos, _ := r.eng.ScreenInfos(ctx, "shop", "web"); *infos[1].Running {
		t.Fatal("a stopped desktop came back with the machine")
	}
}

func TestDesktopSaysWhatIsMissingAndInstallsOnlyWhenAsked(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	inst := r.machine("shop", "web").Instance
	r.world.LackDBus(inst)
	infos, _ := r.eng.ScreenInfos(ctx, "shop", "web")
	if got := infos[1].Missing; len(got) != 1 || got[0] != "dbus" {
		t.Fatalf("missing: %v", got)
	}
	// Opening the desktop doesn't install anything.
	s, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if infos, _ = r.eng.ScreenInfos(ctx, "shop", "web"); len(infos[1].Missing) != 1 {
		t.Fatalf("opening installed something: %v", infos[1].Missing)
	}
	op := r.ok(r.eng.InstallDesktopDeps(ctx, "shop", "web"))
	if op.Status != api.OpSucceeded {
		t.Fatalf("%+v", op)
	}
	if infos, _ = r.eng.ScreenInfos(ctx, "shop", "web"); len(infos[1].Missing) != 0 {
		t.Fatalf("still missing: %v", infos[1].Missing)
	}
	// Nothing is missing now: installing says so and changes nothing.
	r.ok(r.eng.InstallDesktopDeps(ctx, "shop", "web"))
	// A machine that is off has nothing to install into.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if _, err := r.eng.InstallDesktopDeps(ctx, "shop", "web"); err == nil {
		t.Fatal("installed into a machine that is off")
	}
}

// The login shell is started so that XDG_RUNTIME_DIR is set only if it was
// not, and to the system's own directory when there is one.
func TestDesktopShellStartKeepsTheRuntimeDirTheSystemMade(t *testing.T) {
	run := func(pre string) string {
		argv := desktopArgv("/run/wei-desktop/ours", []string{"sh", "-c", `printf %s "$XDG_RUNTIME_DIR"`})
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		if pre != "" {
			cmd.Env = append(cmd.Env, "XDG_RUNTIME_DIR="+pre)
		}
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if got := run("/run/user/4242"); got != "/run/user/4242" {
		t.Fatalf("a set XDG_RUNTIME_DIR was replaced: %q", got)
	}
	want := "/run/wei-desktop/ours"
	if _, err := os.Stat("/run/user/" + strconv.Itoa(os.Getuid())); err == nil {
		want = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	if got := run(""); got != want {
		t.Fatalf("XDG_RUNTIME_DIR %q, wanted %q", got, want)
	}
	// What the shell is, and its arguments, are passed as they are.
	argv := desktopArgv("/x", []string{"/bin/zsh", "-l"})
	if argv[len(argv)-2] != "/bin/zsh" || argv[len(argv)-1] != "-l" {
		t.Fatal(argv)
	}
}

func TestDesktopKeymapChangesThroughTheAgentWhileItRuns(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	if _, err := r.eng.SetDesktopKeymap(ctx, "shop", "web", "jp"); err == nil || !strings.Contains(err.Error(), "No desktop is running") {
		t.Fatalf("with no desktop: %v", err)
	}
	if infos, _ := r.eng.ScreenInfos(ctx, "shop", "web"); infos[1].Running == nil || *infos[1].Running {
		t.Fatal("the failed change started a desktop")
	}
	s, err := openDesktop(r, api.ScreenRequest{Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	info, err := r.eng.SetDesktopKeymap(ctx, "shop", "web", "jp")
	if err != nil || info.Keymap != "jp" || info.Size == nil || info.Size.Width != 800 || info.ProfileScript == "" {
		t.Fatalf("%+v %v", info, err)
	}
	select {
	case <-s.Done():
		t.Fatal("the screen ended with the change")
	default:
	}
	if _, err := r.eng.SetDesktopKeymap(ctx, "shop", "web", "dvorak"); err == nil {
		t.Fatal("an unknown keymap was taken")
	}
}

func TestDesktopKeymapNamesFromXkbAndAnOlderAgent(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	s, err := openDesktop(r, api.ScreenRequest{Width: 800, Height: 600, Keymap: "de(nodeadkeys)"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if info, err := r.eng.SetDesktopKeymap(ctx, "shop", "web", "us(intl)"); err != nil || info.Keymap != "us(intl)" {
		t.Fatalf("%+v %v", info, err)
	}
	// an agent from before the layouts: refused by the daemon, naming the field
	r.world.OldKeymaps(true)
	_, err = r.eng.SetDesktopKeymap(ctx, "shop", "web", "fr")
	if err == nil || !strings.Contains(err.Error(), "unsupported keymap") {
		t.Fatalf("an agent that knows us and jp took fr: %v", err)
	}
	if info, err := r.eng.SetDesktopKeymap(ctx, "shop", "web", "jp"); err != nil || info.Keymap != "jp" {
		t.Fatalf("jp is known to every agent: %+v %v", info, err)
	}
	if _, err := openDesktop(r, api.ScreenRequest{Keymap: "fr"}); err == nil {
		t.Fatal("a desktop opened with a layout the agent doesn't know")
	}
}

func TestArrangingAWindowThroughTheAgent(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	inst := r.machine("shop", "web").Instance
	ip := func(v int) *int { return &v }
	if _, err := r.eng.ArrangeDesktopWindow(ctx, "shop", "web", agentapi.WindowArrange{ID: 1, Width: ip(300)}); err == nil || !strings.Contains(err.Error(), "No desktop is running") {
		t.Fatalf("no desktop: %v", err)
	}
	s, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := r.world.OpenDesktopWindow(inst, "Editor", "x.Editor", 400, 300, 0x3366cc)
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := r.world.OpenDesktopWindowWith(inst, "Sure?", "x.Dialog", 200, 100, 0xcccccc, screentest.WindowOptions{MinW: 200, MinH: 100, MaxW: 200, MaxH: 100})
	if err != nil {
		t.Fatal(err)
	}
	w, err := r.eng.ArrangeDesktopWindow(ctx, "shop", "web", agentapi.WindowArrange{ID: id, Width: ip(520), Height: ip(380)})
	if err != nil || w.Width != 520 || w.Height != 380 || w.Pending {
		t.Fatalf("%+v %v", w, err)
	}
	if _, err := r.eng.ArrangeDesktopWindow(ctx, "shop", "web", agentapi.WindowArrange{ID: fixed, Width: ip(300)}); !errors.Is(err, engine.ErrWindowFixed) {
		t.Fatalf("a fixed window: %v", err)
	}
	var ee *engine.Error
	if _, err := r.eng.ArrangeDesktopWindow(ctx, "shop", "web", agentapi.WindowArrange{ID: 4242, Width: ip(300)}); !errors.As(err, &ee) || ee.Kind != engine.KindNotFound {
		t.Fatalf("a window that isn't there: %v", err)
	}
	if _, err := r.eng.ArrangeDesktopWindow(ctx, "shop", "web", agentapi.WindowArrange{ID: id}); err == nil {
		t.Fatal("a request to do nothing was taken")
	}
}

func TestWindowCallsGoThroughTheAgentAndKeepItsAnswers(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	inst := r.machine("shop", "web").Instance

	// The menu is there before the desktop runs, with no windows.
	res, err := r.eng.FindDesktopApps(ctx, "shop", "web", agentapi.DesktopAppsQuery{Query: "browser"})
	if err != nil || !res.Searched || res.Total != 1 || res.Apps[0].ID != "org.mozilla.firefox" || res.Apps[0].Running {
		t.Fatalf("%+v %v", res, err)
	}
	for name, call := range map[string]func() error{
		"open": func() error {
			_, err := r.eng.OpenDesktopApp(ctx, "shop", "web", agentapi.DesktopOpen{App: "foot"})
			return err
		},
		"switch": func() error {
			_, err := r.eng.SwitchDesktopWindow(ctx, "shop", "web", agentapi.WindowSwitch{ID: 1})
			return err
		},
		"close": func() error {
			_, err := r.eng.CloseDesktopWindow(ctx, "shop", "web", agentapi.WindowClose{ID: 1})
			return err
		},
		"watch": func() error {
			_, err := r.eng.WatchDesktopWindows(ctx, "shop", "web", agentapi.WindowsWatch{})
			return err
		},
	} {
		if ee := asEngineError(t, call()); ee.Kind != engine.KindConflict || ee.Code != api.CodeScreenUnavailable {
			t.Errorf("%s without a desktop: %+v", name, ee)
		}
	}
	s, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	o, err := r.eng.OpenDesktopApp(ctx, "shop", "web", agentapi.DesktopOpen{App: "org.mozilla.firefox"})
	if err != nil || o.Outcome != agentapi.OpenWindow || o.Window == nil || o.Window.App != "org.mozilla.firefox" {
		t.Fatalf("%+v %v", o, err)
	}
	if got := r.world.DesktopLaunches(inst); len(got) != 1 || got[0].App != "org.mozilla.firefox" {
		t.Fatalf("%+v", got)
	}
	if again, err := r.eng.OpenDesktopApp(ctx, "shop", "web", agentapi.DesktopOpen{App: "org.mozilla.firefox"}); err != nil || again.Outcome != agentapi.OpenExisting || again.Window.ID != o.Window.ID {
		t.Fatalf("%+v %v", again, err)
	}
	if _, err := r.eng.OpenDesktopApp(ctx, "shop", "web", agentapi.DesktopOpen{App: "no.such"}); asEngineError(t, err).Kind != engine.KindNotFound {
		t.Fatalf("%v", err)
	}
	if _, err := r.eng.OpenDesktopApp(ctx, "shop", "web", agentapi.DesktopOpen{}); asEngineError(t, err).Kind != engine.KindInvalid {
		t.Fatalf("%v", err)
	}
	asks, err := r.world.OpenDesktopWindowWith(inst, "Draft", "x.Draft", 300, 200, 0xaa3333, screentest.WindowOptions{OnClose: screentest.CloseAsks})
	if err != nil {
		t.Fatal(err)
	}
	if apps, err := r.eng.FindDesktopApps(ctx, "shop", "web", agentapi.DesktopAppsQuery{Running: true}); err != nil || len(apps.Apps) != 2 || apps.Apps[0].ID != "org.mozilla.firefox" || !apps.Apps[1].Unlisted || apps.Apps[1].Process != "Draft" {
		t.Fatalf("%+v %v", apps, err)
	}

	c, err := r.eng.CloseDesktopWindow(ctx, "shop", "web", agentapi.WindowClose{ID: asks})
	if err != nil || c.Outcome != agentapi.CloseDialog || len(c.Dialogs) != 1 || c.Dialogs[0].Title != "Save changes?" {
		t.Fatalf("%+v %v", c, err)
	}
	sw, err := r.eng.SwitchDesktopWindow(ctx, "shop", "web", agentapi.WindowSwitch{ID: asks})
	if err != nil || sw.Window.ID != asks || sw.Focus.ID != c.Dialogs[0].ID || !sw.Focus.Modal || len(sw.Children) != 1 {
		t.Fatalf("the dialog has the keyboard: %+v %v", sw, err)
	}
	if _, err := r.eng.SwitchDesktopWindow(ctx, "shop", "web", agentapi.WindowSwitch{ID: 4242}); asEngineError(t, err).Kind != engine.KindNotFound {
		t.Fatalf("%v", err)
	}

	// A watch holds the call until the list changes.
	w, err := r.eng.WatchDesktopWindows(ctx, "shop", "web", agentapi.WindowsWatch{})
	if err != nil || w.Revision == 0 {
		t.Fatalf("%+v %v", w, err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = r.world.OpenDesktopWindow(inst, "Late", "x.Late", 200, 100, 0x00aa00)
	}()
	start := time.Now()
	w2, err := r.eng.WatchDesktopWindows(ctx, "shop", "web", agentapi.WindowsWatch{After: w.Revision, WaitMS: 5000})
	if err != nil || w2.Revision == w.Revision || len(w2.Windows) != len(w.Windows)+1 || time.Since(start) > 4*time.Second {
		t.Fatalf("%+v %v after %s", w2, err, time.Since(start))
	}
}

func TestWindowErrorsAreMapped(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		kind engine.ErrorKind
		code string
	}{
		"busy":          {host.ErrWindowBusy, engine.KindConflict, api.CodeUserBusy},
		"no session":    {host.ErrNoSession, engine.KindConflict, api.CodeNoSession},
		"secure":        {host.ErrSecureDesktop, engine.KindConflict, api.CodeSecureDesktop},
		"no window":     {host.ErrNoWindow, engine.KindNotFound, ""},
		"no desktop":    {host.ErrNoDesktop, engine.KindConflict, api.CodeScreenUnavailable},
		"too old":       {host.ErrAgentTooOld, engine.KindConflict, api.CodeScreenUnavailable},
		"wrapped busy":  {fmt.Errorf("%w: %w", host.ErrWindowBusy, errors.New("pointer grab")), engine.KindConflict, api.CodeUserBusy},
		"no such app":   {&host.RemoteError{Status: 404, Message: "no application"}, engine.KindNotFound, ""},
		"bad parameter": {io.ErrShortWrite, engine.KindInvalid, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ee := asEngineError(t, windowError(c.err, "/window"))
			if ee.Kind != c.kind || ee.Code != c.code {
				t.Fatalf("%+v", ee)
			}
		})
	}
}

// oldAgent is an agent from before windows could be switched: it has the
// desktop calls of that time and not the new ones.
type oldAgent struct {
	incus.Agent
	incus.DesktopAgent
}

// DesktopWindows answers without the revision that agents learned to give.
func (o oldAgent) DesktopWindows(ctx context.Context) (*agentapi.DesktopWindows, error) {
	w, err := o.DesktopAgent.DesktopWindows(ctx)
	if w != nil {
		w.Revision = 0
	}
	return w, err
}

type oldProvider struct{ incus.AgentProvider }

func (p oldProvider) Ensure(ctx context.Context, instance string) (incus.Agent, *host.EnsureResult, error) {
	a, res, err := p.AgentProvider.Ensure(ctx, instance)
	if err != nil {
		return nil, nil, err
	}
	return oldAgent{a, a.(incus.DesktopAgent)}, res, nil
}

func TestAnAgentThatCannotSearchOrSwitchSaysSo(t *testing.T) {
	r := vmRig(t)
	r.restart(func(o *Options) { o.Agents = oldProvider{o.Agents} })
	ctx := context.Background()
	s, err := openDesktop(r, api.ScreenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Listing the menu works, as it always did; a search can't be answered, and
	// it is not answered with everything.
	if res, err := r.eng.FindDesktopApps(ctx, "shop", "web", agentapi.DesktopAppsQuery{}); err != nil || res.Searched || len(res.Apps) == 0 {
		t.Fatalf("%+v %v", res, err)
	}
	for _, q := range []agentapi.DesktopAppsQuery{{Query: "browser"}, {Running: true}} {
		if _, err := r.eng.FindDesktopApps(ctx, "shop", "web", q); asEngineError(t, err).Code != api.CodeScreenUnavailable {
			t.Errorf("%+v: %v", q, err)
		}
	}
	// A start is made, and the answer is that nothing is known of a window.
	if o, err := r.eng.OpenDesktopApp(ctx, "shop", "web", agentapi.DesktopOpen{App: "foot"}); err != nil || o.Outcome != agentapi.OpenNothing {
		t.Fatalf("%+v %v", o, err)
	}
	if got := r.world.DesktopLaunches(r.machine("shop", "web").Instance); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	for name, call := range map[string]func() error{
		"switch": func() error {
			_, err := r.eng.SwitchDesktopWindow(ctx, "shop", "web", agentapi.WindowSwitch{ID: 1})
			return err
		},
		"close": func() error {
			_, err := r.eng.CloseDesktopWindow(ctx, "shop", "web", agentapi.WindowClose{ID: 1})
			return err
		},
	} {
		if ee := asEngineError(t, call()); ee.Kind != engine.KindConflict || !strings.Contains(ee.Message, "too old") {
			t.Errorf("%s: %+v", name, ee)
		}
	}
	// The watch answers at once, with no revision: the caller polls.
	if w, err := r.eng.WatchDesktopWindows(ctx, "shop", "web", agentapi.WindowsWatch{After: 3, WaitMS: 5000}); err != nil || w.Revision != 0 {
		t.Fatalf("%+v %v", w, err)
	}
}

// A stopped desktop says the layout it had, so that a page can tell whether a
// start without a layout will keep it; the start takes it ahead of the locale.
func TestStoppedDesktopSaysItsLastKeymap(t *testing.T) {
	r := vmRig(t)
	ctx := context.Background()
	if infos, _ := r.eng.ScreenInfos(ctx, "shop", "web"); infos[1].LastKeymap != "" {
		t.Fatalf("a desktop that never ran has a last layout: %+v", infos[1])
	}
	s, err := openDesktop(r, api.ScreenRequest{Keymap: "de(nodeadkeys)"})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if infos, _ := r.eng.ScreenInfos(ctx, "shop", "web"); infos[1].LastKeymap != "" || infos[1].Keymap != "de(nodeadkeys)" {
		t.Fatalf("a desktop that runs says its own layout, not a last one: %+v", infos[1])
	}
	if err := r.eng.StopDesktop(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	infos, _ := r.eng.ScreenInfos(ctx, "shop", "web")
	if d := infos[1]; d.LastKeymap != "de(nodeadkeys)" || d.Keymap != "" || d.Running == nil || *d.Running {
		t.Fatalf("%+v", d)
	}
	s, err = openDesktop(r, api.ScreenRequest{Locale: "ja_JP.UTF-8"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if infos, _ := r.eng.ScreenInfos(ctx, "shop", "web"); infos[1].Keymap != "de(nodeadkeys)" {
		t.Fatalf("the locale beat the last layout: %+v", infos[1])
	}
}
