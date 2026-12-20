package provision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/kblayouts"
	"github.com/moriyoshi/wei/internal/mcpscreen"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/screenwatch"
)

// maxScreenMessage bounds one WebSocket message from a viewer. SPICE
// messages from a client are small (input, acks) and clipboard text is capped
// at 1 MiB by the protocol layer; this stops a client from making the daemon
// buffer more than that per message.
const maxScreenMessage = 2 << 20

var screenIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// TokenOwner names the login behind a session token, without being able to
// log in as it: a hash of the token. The web UI's sessions end by it
// (screensession.Manager.CloseOwner).
func TokenOwner(token string) string { return HashOwner(sha256.Sum256([]byte(token))) }

// HashOwner is TokenOwner for a token whose SHA-256 is known.
func HashOwner(h [sha256.Size]byte) string { return hex.EncodeToString(h[:16]) }

// ownerOf is the login a request comes from: its bearer token's owner on the
// web UI listener, "" elsewhere, where there are no logins.
func (h *Handler) ownerOf(r *http.Request) string {
	if h.d.Kind != Web {
		return ""
	}
	if tok, ok := BearerToken(r); ok {
		return TokenOwner(tok)
	}
	return ""
}

func (h *Handler) listScreens(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	list, err := h.d.Engine.ScreenInfos(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if list == nil {
		list = []api.ScreenInfo{}
	}
	response.Sync(w, api.ScreenList{Screens: list})
}

func (h *Handler) openScreen(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.ScreenRequest
	if !h.body(w, r, &req) {
		return
	}
	if req.Watch {
		h.watchScreen(w, r, p, req)
		return
	}
	// A screen that an AI client uses is not taken by accident: the person is
	// told who has it and asks again with take_over.
	if who, held := h.d.MCPScreens.Holder(p["env"], p["machine"], req.Kind); held {
		if !req.TakeOver {
			h.fail(w, r, engine.ConflictCode(api.CodeScreenInUse, "An AI client (%s) is using the %s of %q. Take it over to use it here; it is told that you did.", clientLabel(who), req.Kind, p["machine"]))
			return
		}
		h.d.MCPScreens.Release(p["env"], p["machine"], req.Kind, "a person took the "+string(req.Kind)+" over")
	}
	var scr engine.Screen
	var err error
	if req.Kind == api.ScreenConsole {
		// A console is the daemon's one SPICE client of the machine, shared with the USB redirections (and an AI client's screen). A
		// second viewer is refused as Incus would, or takes the first one's place with take_over.
		scr, err = h.d.Consoles.Viewer(r.Context(), p["env"], p["machine"], req.TakeOver, func(ctx context.Context) (engine.Screen, error) {
			return h.d.Engine.OpenScreen(ctx, p["env"], p["machine"], req)
		})
	} else {
		scr, err = h.d.Engine.OpenScreen(r.Context(), p["env"], p["machine"], req)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	sess, err := h.d.Screens.Open(h.ownerOf(r), p["env"], p["machine"], scr) // closes scr on failure
	switch {
	case errors.Is(err, screensession.ErrTooManySessions):
		response.Conflict(w, "too many screens are open; close one first", "")
		return
	case err != nil:
		response.Error(w, http.StatusServiceUnavailable, "the daemon is shutting down", nil)
		return
	}
	// A logout that came in while the engine was opening the screen has
	// already run CloseOwner, which didn't see this session. Looking at the
	// login again now, after the session is registered, closes the gap: if
	// it ended before this point we see that here, and if it ends later its
	// CloseOwner finds the session.
	if !h.loginAlive(r) {
		h.d.Screens.Delete(sess.ID, p["env"], p["machine"], h.ownerOf(r))
		w.Header().Set("WWW-Authenticate", `Bearer realm="wei"`)
		response.Error(w, http.StatusUnauthorized, "the session ended while the screen was opening", nil)
		return
	}
	response.Created(w, sess)
}

// watchScreen opens a read-only view of the screen an AI client holds. The
// session is made from the client's own viewer in the daemon: nothing is
// opened in the machine and the client is not told.
func (h *Handler) watchScreen(w http.ResponseWriter, r *http.Request, p params, req api.ScreenRequest) {
	for _, f := range []struct {
		name string
		set  bool
	}{{"take_over", req.TakeOver}, {"width", req.Width != 0}, {"height", req.Height != 0}, {"keymap", req.Keymap != ""}, {"locale", req.Locale != ""}} {
		if f.set {
			response.InvalidField(w, "/"+f.name, "not with watch: a watch only looks at what a client already holds")
			return
		}
	}
	scr, client, err := h.d.MCPScreens.OpenWatch(p["env"], p["machine"], req.Kind)
	switch {
	case errors.Is(err, mcpscreen.ErrNotHeld):
		h.fail(w, r, engine.ConflictCode(api.CodeScreenNotHeld, "No AI client holds the %s of %q: there is nothing to watch.", req.Kind, p["machine"]))
		return
	case errors.Is(err, screenwatch.ErrFull):
		h.fail(w, r, engine.ConflictCode(api.CodeScreenWatchersFull, "The %s of %q already has the most watchers it allows (%d).", req.Kind, p["machine"], api.ScreenMaxWatchersPerScreen))
		return
	case err != nil:
		h.fail(w, r, err)
		return
	}
	sess, err := h.d.Screens.OpenWatch(h.ownerOf(r), p["env"], p["machine"], scr) // closes scr on failure
	switch {
	case errors.Is(err, screensession.ErrTooManyWatches):
		h.fail(w, r, engine.ConflictCode(api.CodeScreenWatchersFull, "The daemon already holds the most watches it allows (%d).", api.ScreenMaxWatches))
		return
	case err != nil:
		response.Error(w, http.StatusServiceUnavailable, "the daemon is shutting down", nil)
		return
	}
	if !h.loginAlive(r) { // as for any screen: it never outlives the login that made it
		h.d.Screens.Delete(sess.ID, p["env"], p["machine"], h.ownerOf(r))
		w.Header().Set("WWW-Authenticate", `Bearer realm="wei"`)
		response.Error(w, http.StatusUnauthorized, "the session ended while the screen was opening", nil)
		return
	}
	sess.Client = clientLabel(client)
	response.Created(w, sess)
}

// clientLabel is an AI client's name, made safe to show in a sentence.
func clientLabel(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		out = append(out, r)
		if len(out) == 64 {
			break
		}
	}
	if len(out) == 0 {
		return "unnamed"
	}
	return string(out)
}

var mcpScreenRe = regexp.MustCompile(`^scr_[0-9a-f]{16}$`)

func (h *Handler) listMCPScreens(w http.ResponseWriter, r *http.Request, _ params) {
	response.Sync(w, api.MCPScreenList{Screens: h.d.MCPScreens.ListAll()})
}

func (h *Handler) closeMCPScreen(w http.ResponseWriter, r *http.Request, p params) {
	if !mcpScreenRe.MatchString(p["id"]) || h.d.MCPScreens.CloseAny(p["id"]) != nil {
		response.NotFound(w, "no such screen")
		return
	}
	response.Empty(w)
}

// loginAlive says whether the login behind r still exists. Requests without a
// login (the socket) and authorities that can't say are always alive.
func (h *Handler) loginAlive(r *http.Request) bool {
	if h.d.Kind != Web {
		return true
	}
	c, ok := h.d.Auth.(interface {
		ValidSession(token, origin string) bool
	})
	if !ok {
		return true
	}
	tok, has := BearerToken(r)
	return has && c.ValidSession(tok, OriginFrom(r.Context()))
}

func (h *Handler) closeScreen(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	if !screenIDRe.MatchString(p["id"]) || !h.d.Screens.Delete(p["id"], p["env"], p["machine"], h.ownerOf(r)) {
		response.NotFound(w, "no such screen session")
		return
	}
	response.Empty(w)
}

// screenStats answers with what the daemon saw of the session's display channel (api.ScreenRelayStats).
// Asking is what starts the recording, so the first answer is empty. Only the login that opened the
// session may ask on the web UI listener.
func (h *Handler) screenStats(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var sess *screensession.Session
	if screenIDRe.MatchString(p["id"]) {
		sess, _ = h.d.Screens.Get(p["id"], p["env"], p["machine"])
	}
	if sess == nil || (h.d.Kind == Web && sess.Owner() != h.ownerOf(r)) {
		response.NotFound(w, "no such screen session")
		return
	}
	reset := r.URL.Query().Get("reset") == "true"
	response.Sync(w, sess.RelayStats(reset))
}

// openScreenChannel upgrades to a WebSocket that carries one SPICE channel.
// Everything that can be refused as plain HTTP is refused before the upgrade.
func (h *Handler) openScreenChannel(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var sess *screensession.Session
	if screenIDRe.MatchString(p["id"]) {
		sess, _ = h.d.Screens.Get(p["id"], p["env"], p["machine"])
	}
	if sess == nil {
		response.NotFound(w, "no such screen session")
		return
	}
	if h.d.Kind == Web {
		// The ticket is the credential here. It is read from the query once,
		// compared in constant time, and never logged or passed on.
		q := r.URL.Query()
		ticket := q.Get("ticket")
		q.Del("ticket")
		r.URL.RawQuery = q.Encode()
		if r.Header.Get("Origin") == "" {
			response.Forbidden(w, "the screen requires an Origin header")
			return
		}
		if ticket == "" || !sess.CheckTicket(ticket) {
			response.Error(w, http.StatusUnauthorized, "missing or wrong ticket", nil)
			return
		}
	}
	ch, err := sess.Reserve()
	switch {
	case errors.Is(err, screensession.ErrTooManyChannels):
		response.Conflict(w, err.Error(), "")
		return
	case err != nil:
		response.NotFound(w, "no such screen session")
		return
	}
	conn, err := websocket.Accept(w, r, wsOptions(r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled}))
	if err != nil {
		ch.Release()
		return // Accept has written the error
	}
	conn.SetReadLimit(maxScreenMessage)
	ch.Serve(r.Context(), wsConn{conn})
}

// wsConn is a WebSocket as a screensession.Conn.
type wsConn struct{ c *websocket.Conn }

func (w wsConn) Read(ctx context.Context) ([]byte, error) {
	typ, b, err := w.c.Read(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageBinary {
		return nil, screensession.ErrText
	}
	return b, nil
}

func (w wsConn) Write(ctx context.Context, b []byte) error {
	return w.c.Write(ctx, websocket.MessageBinary, b)
}

// Close sends the close frame and waits briefly for the peer's; a viewer
// that doesn't answer is dropped.
func (w wsConn) Close(code int, reason string) {
	if len(reason) > 120 {
		reason = reason[:120]
	}
	done := make(chan struct{})
	go func() {
		_ = w.c.Close(websocket.StatusCode(code), reason)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = w.c.CloseNow()
		<-done
	}
}

func (h *Handler) listDesktopApps(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	q := agentapi.DesktopAppsQuery{Query: r.URL.Query().Get("q")}
	if len([]rune(q.Query)) > 200 {
		response.Invalid(w, api.FieldErrors{{Pointer: "/q", Reason: "at most 200 characters"}})
		return
	}
	if v := r.URL.Query().Get("running"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			response.Invalid(w, api.FieldErrors{{Pointer: "/running", Reason: "must be true or false"}})
			return
		}
		q.Running = b
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > agentapi.MaxAppsLimit {
			response.Invalid(w, api.FieldErrors{{Pointer: "/limit", Reason: fmt.Sprintf("must be a number from 1 to %d", agentapi.MaxAppsLimit)}})
			return
		}
		q.Limit = n
	}
	res, err := h.d.Engine.FindDesktopApps(r.Context(), p["env"], p["machine"], q)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := api.DesktopApps{Apps: make([]api.DesktopApp, 0, len(res.Apps))}
	for _, a := range res.Apps {
		out.Apps = append(out.Apps, api.DesktopApp{ID: a.ID, Name: a.Name, Comment: a.Comment, GenericName: a.GenericName,
			Categories: a.Categories, Keywords: a.Keywords, Running: a.Running, Windows: a.Windows, Unlisted: a.Unlisted, Process: a.Process})
	}
	if res.Searched {
		out.Total = res.Total
	}
	response.Sync(w, out)
}

// windowOf turns what the guest reported about a window into the API's.
func windowOf(w agentapi.DesktopWindow) api.DesktopWindow {
	return api.DesktopWindow{ID: w.ID, ParentID: w.ParentID, Modal: w.Modal, Title: w.Title, AppID: w.AppID, X: w.X, Y: w.Y, Width: w.Width, Height: w.Height,
		Focused: w.Focused, Maximized: w.Maximized, Fullscreen: w.Fullscreen, LastUse: w.LastUse, Process: w.Process, PID: w.PID,
		App: w.App, AppMatch: w.AppMatch, AppAlso: w.AppAlso, Pending: w.Pending}
}

func windowsOf(ws []agentapi.DesktopWindow) []api.DesktopWindow {
	if len(ws) == 0 {
		return nil
	}
	out := make([]api.DesktopWindow, 0, len(ws))
	for _, w := range ws {
		out = append(out, windowOf(w))
	}
	return out
}

func windowPtr(w *agentapi.DesktopWindow) *api.DesktopWindow {
	if w == nil {
		return nil
	}
	x := windowOf(*w)
	return &x
}

func (h *Handler) listDesktopWindows(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var watch agentapi.WindowsWatch
	var err error
	if v := r.URL.Query().Get("after"); v != "" {
		if watch.After, err = strconv.ParseUint(v, 10, 64); err != nil || watch.After == 0 {
			response.Invalid(w, api.FieldErrors{{Pointer: "/after", Reason: "must be the revision of the list you have (a number above 0)"}})
			return
		}
	}
	if v := r.URL.Query().Get("wait_ms"); v != "" {
		if watch.WaitMS, err = strconv.Atoi(v); err != nil {
			response.Invalid(w, api.FieldErrors{{Pointer: "/wait_ms", Reason: "must be a number"}})
			return
		}
	}
	if err := watch.Validate(); err != nil {
		ptr := "/wait_ms"
		response.Invalid(w, api.FieldErrors{{Pointer: ptr, Reason: err.Error()}})
		return
	}
	var res *agentapi.DesktopWindows
	if watch.After != 0 && watch.WaitMS > 0 {
		// Waiting for a change: one watch per machine serves every viewer.
		res, err = h.windows.wait(r.Context(), p["env"], p["machine"], watch.After, time.Duration(watch.WaitMS)*time.Millisecond)
	} else {
		res, err = h.d.Engine.WatchDesktopWindows(r.Context(), p["env"], p["machine"], agentapi.WindowsWatch{})
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := api.DesktopWindows{Width: res.Width, Height: res.Height, Revision: res.Revision, Windows: []api.DesktopWindow{}, Truncated: res.Truncated}
	out.Windows = append(out.Windows, windowsOf(res.Windows)...)
	response.Sync(w, out)
}

func (h *Handler) launchDesktopApp(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.DesktopLaunch
	if !h.body(w, r, &req) {
		return
	}
	// The 60-second rule keeps an AI client from a person's desktop; a person
	// using the web UI is who it protects, so nothing here asks about it.
	res, err := h.d.Engine.OpenDesktopApp(r.Context(), p["env"], p["machine"], agentapi.DesktopOpen{App: req.App, Command: req.Command, WaitMS: req.WaitMS})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, api.DesktopOpened{Outcome: res.Outcome, Window: windowPtr(res.Window), Windows: windowsOf(res.Windows), Via: res.Via,
		PID: res.PID, Running: res.Running, Exited: res.Exited, ExitCode: res.ExitCode, Signal: res.Signal, Output: res.Output})
}

func (h *Handler) switchDesktopWindow(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.DesktopSwitch
	if !h.body(w, r, &req) {
		return
	}
	res, err := h.d.Engine.SwitchDesktopWindow(r.Context(), p["env"], p["machine"], agentapi.WindowSwitch{ID: uint32(req.Window)})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, api.DesktopSwitched{Window: windowOf(res.Window), Focus: windowOf(res.Focus), Raised: res.Raised, Children: windowsOf(res.Children), Popups: res.Popups})
}

func (h *Handler) closeDesktopWindow(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.DesktopClose
	if !h.body(w, r, &req) {
		return
	}
	res, err := h.d.Engine.CloseDesktopWindow(r.Context(), p["env"], p["machine"], agentapi.WindowClose{ID: uint32(req.Window), WaitMS: req.WaitMS})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, api.DesktopClosed{Outcome: res.Outcome, Window: windowPtr(res.Window), Dialogs: windowsOf(res.Dialogs)})
}

func (h *Handler) stopDesktop(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	if err := h.d.Engine.StopDesktop(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return
	}
	// The engine ends the desktop's screens through their Done; this covers
	// sessions whose screen hasn't noticed yet.
	h.d.Screens.CloseKind(p["env"], p["machine"], api.ScreenDesktop, "the desktop was stopped")
	response.Empty(w)
}

// installDesktopDeps installs what the desktop is missing, when a person
// asks. It is an operation: a package manager can take a while.
func (h *Handler) installDesktopDeps(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	op, err := h.d.Engine.InstallDesktopDeps(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

// setDesktopKeymap changes the keyboard layout of the desktop that runs.
func (h *Handler) setDesktopKeymap(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.DesktopKeymapRequest
	if !h.body(w, r, &req) {
		return
	}
	info, err := h.d.Engine.SetDesktopKeymap(r.Context(), p["env"], p["machine"], req.Keymap)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, info)
}

// listKeyboardLayouts is the list of the layouts a desktop can have.
func (h *Handler) listKeyboardLayouts(w http.ResponseWriter, r *http.Request, p params) {
	all := kblayouts.All()
	out := api.KeyboardLayoutList{Layouts: make([]api.KeyboardLayout, len(all))}
	for i, l := range all {
		out.Layouts[i] = api.KeyboardLayout{ID: l.ID, Description: l.Description, Indicator: l.Indicator,
			Languages: orEmpty(l.LanguageList()), Countries: orEmpty(l.CountryList()), Extra: l.Extra}
	}
	response.Sync(w, out)
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
