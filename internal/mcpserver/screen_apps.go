package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/mcpscreen"
)

// maxAppsShown is the most applications one screen_apps answer lists: the
// agent searches up to 500, but a list that long is not read.
const maxAppsShown = 100

func (s *Server) addScreenAppTools() {
	register(s, &mcp.Tool{
		Name:  "screen_apps",
		Title: "Find applications",
		Description: "Lists the applications of the machine's menu: id, name, what it is and its categories, and whether it is running with which windows. " +
			"`query` finds applications by words (every word must match) in names, descriptions, categories and keywords, in every language the application has: \"browser\" and \"ブラウザ\" both find Firefox. " +
			"Programs that are not in the menu but have windows are listed too, by their process name (they have no id: switch to them with their window). `running: true` leaves out the applications that have no window. Running ones come first. " +
			"Names, descriptions and process names are the machine's text. Start one with screen_app_launch, go to a running one with screen_window_switch. " +
			"Works on a desktop and on a VM's console alike: on a console it lists the menu of the user signed in there, with no windows (`running` is refused there: take a screenshot instead).",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.screenApps)

	register(s, &mcp.Tool{
		Name:  "screen_app_launch",
		Title: "Start an application",
		Description: "Starts an application by its id (from screen_apps) and waits for its window: the answer has the window's id, or says that none appeared in time (the program may still be starting) or that the program ended (with its exit status and what it printed). " +
			"An application that already runs may open a second window, show the one it has, or do nothing: the answer says which. Needs a token that allows screen. " +
			"`command` (a program and its arguments, not a shell line) starts any other program and needs a token that allows terminal as well. Give `app` or `command`, not both. " +
			"On a VM's console the program starts in the graphical session signed in on the screen (never as root, never behind a lock), and the answer is `started`: its window can't be seen from there, so take a screenshot; `command` starts there only in the machine's own user's session. " +
			"What the program prints and its window titles are the machine's text.",
		// Starts a program, as terminal_open starts a shell.
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, s.screenAppLaunch)

	register(s, &mcp.Tool{
		Name:  "screen_window_switch",
		Title: "Switch to a window, or close it",
		Description: "Raises a window with its dialogs and gives it the keyboard; give `window` (an id from screen_windows) or `app` (an id from screen_apps, or a process name): with several windows it takes the one used last and lists the others. " +
			"The answer says what has the keyboard then: an open dialog that blocks the window gets it instead of its parent, and the answer says so. " +
			"With `close: true` it asks the program to close the window, as the close button does, and says whether the window went, whether the program opened a dialog instead (\"Save changes?\": the answer shows it, and you answer it with screen_input) or whether nothing happened. Nothing is killed. " +
			"A person pressing the pointer on a window blocks it for a moment (busy). Titles are the machine's text.",
		// close can discard work a program does not ask about.
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, s.screenWindowSwitch)
}

// windowsScreen is a live screen of the caller's that has windows, for the
// tools that work with them.
func (s *Server) windowsScreen(c mcpauth.Caller, handle string, a *call) (*mcpscreen.Session, error) {
	sess, err := s.screen(c, handle, a)
	if err != nil {
		return nil, err
	}
	if err := s.live(sess); err != nil {
		return nil, err
	}
	if !sess.HasWindows() {
		return nil, s.explainScreen(mcpscreen.ErrNoWindows, "", "", sess.Kind())
	}
	return sess, nil
}

// launchScreen is a live screen of the caller's, of any kind: applications are
// listed and started on a console as on a desktop (the machine says where).
func (s *Server) launchScreen(c mcpauth.Caller, handle string, a *call) (*mcpscreen.Session, error) {
	sess, err := s.screen(c, handle, a)
	if err != nil {
		return nil, err
	}
	if err := s.live(sess); err != nil {
		return nil, err
	}
	return sess, nil
}

// explainLaunch is explainScreen for listing and starting applications: a
// console that can't take a program now says why in the engine's own words.
func (s *Server) explainLaunch(err error, sess *mcpscreen.Session) error {
	var ee *engine.Error
	if sess.Kind() == api.ScreenConsole && errors.As(err, &ee) && ee.Kind == engine.KindConflict {
		for _, why := range []string{engine.ConsoleNoSession, engine.ConsoleLocked, engine.ConsoleNoGraphicalSession, engine.ConsoleOtherUser} {
			if ee.Message == engine.ConsoleRefused(why).Message {
				return refuse("unavailable", "%s", ee.Message)
			}
		}
	}
	return s.explainScreen(err, "", "", sess.Kind())
}

// --- screen_apps -----------------------------------------------------------------

type screenAppsArgs struct {
	Handle  string `json:"handle" jsonschema:"the screen's handle (scr_...)"`
	Query   string `json:"query,omitempty" jsonschema:"words to find in names, descriptions, categories and keywords (every word must match); empty lists them all"`
	Running bool   `json:"running,omitempty" jsonschema:"only applications that have a window"`
	Limit   int    `json:"limit,omitempty" jsonschema:"the most to list (default 30, at most 100)"`
}

func (s *Server) screenApps(ctx context.Context, c mcpauth.Caller, in screenAppsArgs, a *call) (string, error) {
	sess, err := s.launchScreen(c, in.Handle, a)
	if err != nil {
		return "", err
	}
	if in.Running && sess.Kind() == api.ScreenConsole && !sess.HasWindows() {
		return "", refuse("not_supported", "Nothing was listed: this machine's console can't tell which applications have windows. Take a screenshot with screen_screenshot to see what is open; screen_apps without `running` lists the menu of the user signed in there.")
	}
	if in.Limit < 0 || in.Limit > maxAppsShown {
		return "", refuse("invalid", "limit must be from 1 to %d", maxAppsShown)
	}
	if len([]rune(in.Query)) > 200 {
		return "", refuse("invalid", "query is at most 200 characters")
	}
	res, err := sess.Apps(ctx, agentapi.DesktopAppsQuery{Query: in.Query, Running: in.Running, Limit: in.Limit})
	if err != nil {
		return "", s.explainLaunch(err, sess)
	}
	var r reply
	switch {
	case res.Searched && res.Total > len(res.Apps):
		r.line("applications: %d of %d match; the first %d are listed, running ones first (narrow the query, or raise limit)", res.Total, res.Total, len(res.Apps))
	case res.Searched:
		r.line("applications: %d (running ones first)", len(res.Apps))
	default:
		r.line("applications: %d", len(res.Apps))
	}
	if len(res.Apps) == 0 {
		switch {
		case in.Running:
			r.line("No application has a window. screen_app_launch starts one; screen_apps without `running` lists the menu.")
		case in.Query != "":
			r.line("Nothing matches those words. Try fewer or other words (every word must match).")
		default:
			r.line("The machine's menu has no applications.")
		}
		return r.String(), nil
	}
	var b strings.Builder
	for _, ap := range res.Apps {
		b.WriteString(appLine(ap))
	}
	r.guest("guest application list", b.String())
	return r.String(), nil
}

// appLine is one application of the list, on one line.
func appLine(ap agentapi.DesktopApp) string {
	var b strings.Builder
	if ap.Unlisted {
		fmt.Fprintf(&b, "process=%q (not in the menu)", oneLine(ap.Process, 80))
	} else {
		fmt.Fprintf(&b, "id=%q name=%q", oneLine(ap.ID, 120), oneLine(ap.Name, 80))
	}
	if ap.Running {
		fmt.Fprintf(&b, " running windows=%s", idList(ap.Windows))
	}
	if ap.GenericName != "" && ap.GenericName != ap.Name {
		fmt.Fprintf(&b, " kind=%q", oneLine(ap.GenericName, 60))
	}
	if len(ap.Categories) > 0 {
		fmt.Fprintf(&b, " categories=%q", oneLine(strings.Join(ap.Categories, ","), 100))
	}
	if ap.Comment != "" {
		fmt.Fprintf(&b, " description=%q", oneLine(ap.Comment, 160))
	}
	b.WriteByte('\n')
	return b.String()
}

func idList(ids []uint32) string {
	if len(ids) == 0 {
		return "none"
	}
	p := make([]string, len(ids))
	for i, id := range ids {
		p[i] = fmt.Sprint(id)
	}
	return strings.Join(p, ",")
}

// --- screen_app_launch -----------------------------------------------------------

type screenAppLaunchArgs struct {
	Handle  string   `json:"handle" jsonschema:"the screen's handle (scr_...)"`
	App     string   `json:"app,omitempty" jsonschema:"an application id from screen_apps"`
	Command []string `json:"command,omitempty" jsonschema:"a program and its arguments, instead of app; needs a token that allows terminal too"`
	WaitS   *int     `json:"wait_s,omitempty" jsonschema:"how long to wait for a window (default 10, at most 30)"`
}

func (s *Server) screenAppLaunch(ctx context.Context, c mcpauth.Caller, in screenAppLaunchArgs, a *call) (string, error) {
	sess, err := s.launchScreen(c, in.Handle, a)
	if err != nil {
		return "", err
	}
	switch {
	case in.App == "" && len(in.Command) == 0:
		return "", refuse("invalid", "Nothing was started. Give `app` (an id from screen_apps) or `command`.")
	case in.App != "" && len(in.Command) > 0:
		return "", refuse("invalid", "Nothing was started. Give `app` or `command`, not both.")
	}
	if len(in.Command) > 0 {
		// Any program is what a shell would run: the permission is the shell's.
		env, _ := sess.Machine()
		if err := c.Check(api.AllowTerminal, env); err != nil {
			return "", refuse("refused", "Starting a command needs a token that allows terminal as well as screen (%v). An application from screen_apps needs screen only.", err)
		}
	}
	wait := 0
	if in.WaitS != nil {
		if *in.WaitS < 0 || *in.WaitS > agentapi.MaxOpenWaitMS/1000 {
			return "", refuse("invalid", "wait_s must be from 0 to %d", agentapi.MaxOpenWaitMS/1000)
		}
		wait = *in.WaitS * 1000
	}
	a.inBytes = len(in.App)
	for _, w := range in.Command {
		a.inBytes += len(w)
	}
	res, err := sess.OpenApp(ctx, agentapi.DesktopOpen{App: in.App, Command: in.Command, WaitMS: wait})
	var ee *engine.Error
	if errors.As(err, &ee) && ee.Kind == engine.KindNotFound && !strings.HasPrefix(ee.Message, "no such window") {
		return "", refuse("not_found", "The machine has no application %q in its menu. screen_apps finds the ids. What the machine said:\n%s", oneLine(in.App, 80), strings.TrimRight(fence("engine message", oneLine(ee.Message, 200)), "\n"))
	}
	if err != nil {
		return "", s.explainLaunch(err, sess)
	}
	return s.openedReply(ctx, sess, res, in.App != "", wait), nil
}

// openedReply says what came of a start, in words that do not need the
// outcome's name.
func (s *Server) openedReply(ctx context.Context, sess *mcpscreen.Session, res *agentapi.DesktopOpened, byApp bool, waitMS int) string {
	var r reply
	r.line("outcome: %s", res.Outcome)
	waited := waitMS / 1000
	if waited == 0 {
		waited = agentapi.DefaultOpenWaitMS / 1000
	}
	showWindows := func(ws []agentapi.DesktopWindow) {
		var b strings.Builder
		for _, w := range ws {
			b.WriteString(describeWindow(w, nil))
		}
		r.guest("guest window list", b.String())
	}
	switch res.Outcome {
	case agentapi.OpenWindow:
		if res.Window != nil {
			r.line("A window appeared: %d (found %s).", res.Window.ID, viaWords(res.Via))
		}
		if len(res.Windows) > 1 {
			r.line("The start opened %d windows:", len(res.Windows))
		}
		ws := res.Windows
		if len(ws) == 0 && res.Window != nil {
			ws = []agentapi.DesktopWindow{*res.Window}
		}
		showWindows(ws)
	case agentapi.OpenExisting:
		r.line("No new window opened: the application was already running, and its window %d was shown and raised instead (it did not open a second window).", windowID(res.Window))
		if res.Window != nil {
			showWindows([]agentapi.DesktopWindow{*res.Window})
		}
	case agentapi.OpenStarted:
		r.line("The program was started in the session of %s on the machine's screen and is running. This machine's console can't tell whether it has a window, or which one: take a screenshot with screen_screenshot to see it (a program that is slow to start needs a few seconds: screen_screenshot waits until the picture is still, and `settle_ms` makes it wait longer).", oneLine(res.User, 40))
	case agentapi.OpenExited:
		how := fmt.Sprintf("with exit status %d", res.ExitCode)
		if res.Signal != "" {
			how = "killed by signal " + oneLine(res.Signal, 20)
		}
		if sess.Kind() == api.ScreenConsole && res.User != "" {
			r.line("The program ended %s within the first seconds (in the session of %s).", how, oneLine(res.User, 40))
			if res.ExitCode == 0 && res.Signal == "" {
				r.line("A program that ends at once without an error has often handed its work to a copy that was already running, or to a service: take a screenshot with screen_screenshot to see whether a window came up.")
			}
		} else {
			r.line("The program ended %s before any window appeared.", how)
		}
		if res.Output != "" {
			r.guest("guest program output", strings.TrimRight(res.Output, "\n")+"\n")
		} else {
			r.line("It printed nothing.")
		}
	default: // nothing
		if res.Running {
			r.line("No window appeared in %d seconds, and the program is still running: it may still be starting, it may have no window, or a dialog may be waiting. screen_windows lists the windows; a screenshot shows the screen.", waited)
		} else {
			r.line("No window appeared in %d seconds.", waited)
		}
	}
	if res.Outcome == agentapi.OpenWindow || res.Outcome == agentapi.OpenExisting || res.Outcome == agentapi.OpenStarted {
		still, frame, since := sess.WaitStill(ctx, 300*time.Millisecond, 3*time.Second)
		r.line("%s", strings.Replace(frameLine(still, frame, since, frame), "the picture shows the settled screen", "the screen has settled", 1))
	}
	_ = byApp
	return r.String()
}

func windowID(w *agentapi.DesktopWindow) uint32 {
	if w == nil {
		return 0
	}
	return w.ID
}

func viaWords(via string) string {
	switch via {
	case agentapi.ViaToken:
		return "by the activation token the program was given: it is this start's window"
	case agentapi.ViaProcess:
		return "by its process: the program, or one it started, owns it"
	case agentapi.ViaApp:
		return "by its application id: it is probably this start's window, but another start of the same application could have made it"
	}
	return "by the machine's guess"
}

// --- screen_window_switch --------------------------------------------------------

type screenWindowSwitchArgs struct {
	Handle string `json:"handle" jsonschema:"the screen's handle (scr_...)"`
	Window uint32 `json:"window,omitempty" jsonschema:"a window id from screen_windows"`
	App    string `json:"app,omitempty" jsonschema:"instead of window: an application id from screen_apps (or a process name); with several windows the one used last"`
	Close  bool   `json:"close,omitempty" jsonschema:"ask the program to close the window, as its close button does, instead of switching to it"`
	WaitS  *int   `json:"wait_s,omitempty" jsonschema:"with close: how long to wait for the window to go or a dialog to appear (default 3, at most 15)"`
}

func (s *Server) screenWindowSwitch(ctx context.Context, c mcpauth.Caller, in screenWindowSwitchArgs, a *call) (string, error) {
	sess, err := s.windowsScreen(c, in.Handle, a)
	if err != nil {
		return "", err
	}
	switch {
	case in.Window == 0 && in.App == "":
		return "", refuse("invalid", "Nothing was done. Give `window` (an id from screen_windows) or `app`.")
	case in.Window != 0 && in.App != "":
		return "", refuse("invalid", "Nothing was done. Give `window` or `app`, not both.")
	}
	wait := 0
	if in.WaitS != nil {
		if !in.Close || *in.WaitS < 0 || *in.WaitS > agentapi.MaxCloseWaitMS/1000 {
			return "", refuse("invalid", "wait_s is for close, and from 0 to %d", agentapi.MaxCloseWaitMS/1000)
		}
		wait = *in.WaitS
	}
	id := in.Window
	var others []agentapi.DesktopWindow
	if in.App != "" {
		if id, others, err = s.windowOfApp(ctx, sess, in.App); err != nil {
			return "", err
		}
	}
	if in.Close {
		res, err := sess.CloseWindow(ctx, id, time.Duration(wait)*time.Second)
		if err != nil {
			return "", s.explainScreen(err, "", "", sess.Kind())
		}
		return s.closedReply(ctx, sess, id, res), nil
	}
	res, err := sess.SwitchWindow(ctx, id)
	if err != nil {
		return "", s.explainScreen(err, "", "", sess.Kind())
	}
	text := s.switchedReply(ctx, sess, res)
	if len(others) > 0 {
		var b strings.Builder
		for _, w := range others {
			b.WriteString(describeWindow(w, nil))
		}
		text += fmt.Sprintf("\n%q has %d other window(s); this one was used last. To go to another, pass its id as `window`:\n%s", oneLine(in.App, 80), len(others), strings.TrimRight(fence("guest window list", b.String()), "\n"))
	}
	return text, nil
}

// windowOfApp is the window of an application that was used last, and the
// application's other windows (in the order of last use) for the reply to say.
// An application with no window is refused, with what to do.
func (s *Server) windowOfApp(ctx context.Context, sess *mcpscreen.Session, app string) (uint32, []agentapi.DesktopWindow, error) {
	ws, err := sess.Windows(ctx)
	if err != nil {
		return 0, nil, s.explainScreen(err, "", "", sess.Kind())
	}
	var mine []agentapi.DesktopWindow
	for _, w := range ws.Windows {
		if w.ParentID == 0 && (w.App == app || w.AppID == app || (w.App == "" && w.Process == app)) {
			mine = append(mine, w)
		}
	}
	if len(mine) == 0 {
		return 0, nil, refuse("not_found", "No window belongs to %q: it is not running or has no window. screen_apps (with running: true) shows what runs; screen_app_launch starts an application.", oneLine(app, 80))
	}
	// The most recently used first; windows never used keep the desktop's
	// order, the top one first.
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].LastUse > mine[j].LastUse })
	return mine[0].ID, mine[1:], nil
}

func (s *Server) switchedReply(ctx context.Context, sess *mcpscreen.Session, res *agentapi.DesktopSwitched) string {
	var r reply
	r.line("switched to window: %d", res.Window.ID)
	switch {
	case res.Focus.ID == res.Window.ID:
		r.line("keyboard: window %d has it", res.Focus.ID)
	case res.Focus.ParentID != 0:
		r.line("keyboard: window %d, a dialog of window %d that blocks it, has it and not window %d itself. Answer or close the dialog first.", res.Focus.ID, res.Focus.ParentID, res.Window.ID)
	default:
		r.line("keyboard: window %d has it, not window %d", res.Focus.ID, res.Window.ID)
	}
	if len(res.Raised) > 0 {
		r.line("raised: %s (the lowest first)", idList(res.Raised))
	}
	if res.Popups > 0 {
		r.line("%d open menu(s) were closed: they held the keyboard.", res.Popups)
	}
	var b strings.Builder
	b.WriteString(describeWindow(res.Window, nil))
	if res.Focus.ID != res.Window.ID {
		b.WriteString(describeWindow(res.Focus, nil))
	}
	for _, w := range res.Children {
		if w.ID != res.Focus.ID {
			b.WriteString(describeWindow(w, nil))
		}
	}
	r.guest("guest window list", b.String())
	still, frame, since := sess.WaitStill(ctx, 300*time.Millisecond, 3*time.Second)
	r.line("%s", strings.Replace(frameLine(still, frame, since, frame), "the picture shows the settled screen", "the screen has settled", 1))
	return r.String()
}

func (s *Server) closedReply(ctx context.Context, sess *mcpscreen.Session, id uint32, res *agentapi.DesktopClosed) string {
	var r reply
	r.line("outcome: %s", res.Outcome)
	switch res.Outcome {
	case agentapi.CloseClosed:
		r.line("Window %d is gone.", id)
	case agentapi.CloseDialog:
		r.line("Window %d is still open: its program opened a window instead, usually a question such as \"Save changes?\". Read it with screen_screenshot and answer it with screen_input. Nothing was closed or killed.", id)
		var b strings.Builder
		for _, w := range res.Dialogs {
			b.WriteString(describeWindow(w, nil))
		}
		r.guest("guest window list", b.String())
	default:
		r.line("Window %d is still open and no new window appeared: its program ignored the request, is busy, or asks inside the window itself (GNOME Text Editor does: \"Save changes?\" is part of its window). Take a screenshot of the window to see. Nothing was killed.", id)
		if res.Window != nil {
			r.guest("guest window list", describeWindow(*res.Window, nil))
		}
	}
	still, frame, since := sess.WaitStill(ctx, 300*time.Millisecond, 3*time.Second)
	r.line("%s", strings.Replace(frameLine(still, frame, since, frame), "the picture shows the settled screen", "the screen has settled", 1))
	return r.String()
}

// describeWindow is one window of a list, as screen_windows writes it. order, when
// given, adds how recently the window was used (1 is the last used).
func describeWindow(w agentapi.DesktopWindow, order map[uint32]int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "id=%d x=%d y=%d width=%d height=%d", w.ID, w.X, w.Y, w.Width, w.Height)
	if w.Focused {
		b.WriteString(" focused")
	}
	if w.Maximized {
		b.WriteString(" maximized")
	}
	if w.Fullscreen {
		b.WriteString(" fullscreen")
	}
	if w.ParentID != 0 {
		fmt.Fprintf(&b, " dialog-of=%d", w.ParentID)
		if w.Modal {
			b.WriteString(" modal")
		}
	}
	if n := order[w.ID]; n > 0 {
		fmt.Fprintf(&b, " used=%d", n)
	}
	// title and app are last in this order for scenarios that read the line;
	// what follows them is only text of the machine as well.
	fmt.Fprintf(&b, " title=%q app=%q", oneLine(w.Title, 120), oneLine(w.AppID, 80))
	if w.App != "" {
		fmt.Fprintf(&b, " menu=%q", oneLine(w.App, 120))
		if w.AppMatch != "" && w.AppMatch != agentapi.MatchID {
			fmt.Fprintf(&b, " menu_match=%s", oneLine(w.AppMatch, 20))
		}
	}
	if w.Process != "" {
		fmt.Fprintf(&b, " process=%q", oneLine(w.Process, 80))
	}
	b.WriteByte('\n')
	return b.String()
}
